package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

// 詰まり（ブロッカー）ボード。
//
// 登録や解決は普通の HTTP（POST など）で受け、DB に保存してから、部屋の Hub を通して全員に知らせる。
// WebSocket で受けないのは、「保存できたか、できなかったらなぜか」をその場で返事したいから
// （HTTP なら返事が1対1で返ってくるので、ブラウザでエラーを出しやすい）。
//
// 部屋を開いたときの一覧は、Hub が入室（register）の処理の中で送る（hub.go）。
// 変更の知らせも同じ Hub の goroutine を通るので、一覧を読んだあとの変更は必ず届く。

const (
	// maxBlockerTitleLen: 詰まりの一行の最大文字数（chat.html の maxlength と同じ値にする）
	maxBlockerTitleLen = 100
	// resolvedBlockersShown: 解決済みとして見せる件数（新しいほうから）
	resolvedBlockersShown = 10
)

// BlockerView は、詰まり1件をブラウザに送る形（名前も一緒に送る）
type BlockerView struct {
	ID         uint   `json:"id"`
	Title      string `json:"title"`
	UserID     uint   `json:"userID"`
	Username   string `json:"username"`
	HelperID   uint   `json:"helperID,omitempty"` // 「見ます」と手を挙げた人（いなければ 0 なので JSON に入らない）
	HelperName string `json:"helperName,omitempty"`
	CreatedAt  string `json:"createdAt"`
	ResolvedAt string `json:"resolvedAt,omitempty"` // 未解決なら空
}

// blockerRow は、詰まりと名前を DB から一緒に読むための形（users 表を2回つなげて、詰まった人と手を挙げた人の名前を読む）
type blockerRow struct {
	Blocker
	Username   string
	HelperName *string
}

func (r blockerRow) view() BlockerView {
	v := BlockerView{
		ID:        r.ID,
		Title:     r.Title,
		UserID:    r.UserID,
		Username:  r.Username,
		CreatedAt: formatWireTime(r.CreatedAt),
	}
	if r.HelperID != nil {
		v.HelperID = *r.HelperID
	}
	if r.HelperName != nil {
		v.HelperName = *r.HelperName
	}
	if r.ResolvedAt != nil {
		v.ResolvedAt = formatWireTime(*r.ResolvedAt)
	}
	return v
}

// loadBlockers は、条件に合う詰まりを名前つきで読む。limit が 0 なら全部読む
func loadBlockers(where string, args []interface{}, order string, limit int) []BlockerView {
	var rows []blockerRow
	q := db.Table("blockers").
		Select("blockers.*, u.username AS username, h.username AS helper_name").
		Joins("JOIN users u ON u.id = blockers.user_id").
		Joins("LEFT JOIN users h ON h.id = blockers.helper_id"). // LEFT JOIN：手を挙げた人がいなくても行を残す
		Where(where, args...).
		Order(order)
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Scan(&rows).Error; err != nil {
		log.Printf("詰まりを読めませんでした: %v", err)
		return []BlockerView{}
	}
	views := make([]BlockerView, len(rows))
	for i, r := range rows {
		views[i] = r.view()
	}
	return views
}

// blockersMessage は、部屋の詰まりの一覧（未解決すべてと、新しい解決済み10件）を送るメッセージを作る
func blockersMessage(roomID uint) []byte {
	open := loadBlockers("blockers.room_id = ? AND blockers.resolved_at IS NULL", []interface{}{roomID}, "blockers.id asc", 0)
	resolved := loadBlockers("blockers.room_id = ? AND blockers.resolved_at IS NOT NULL", []interface{}{roomID}, "blockers.resolved_at desc", resolvedBlockersShown)
	all := append(open, resolved...)
	msg, _ := json.Marshal(WSMessage{Type: "blockers", Blockers: all})
	return msg
}

// loadBlockerView は1件を名前つきで読む（変更したあと、全員に送るため）
func loadBlockerView(id uint) (BlockerView, bool) {
	views := loadBlockers("blockers.id = ?", []interface{}{id}, "blockers.id", 1)
	if len(views) == 0 {
		return BlockerView{}, false
	}
	return views[0], true
}

// publishBlocker は、変わった1件を部屋の全員に送る
func publishBlocker(h *Hub, id uint) {
	if v, ok := loadBlockerView(id); ok {
		msg, _ := json.Marshal(WSMessage{Type: "blocker", Blocker: &v})
		h.Publish(msg)
	}
}

// statusTextFromTitle は、詰まりの一行を状況の一行（50文字まで）に収める
func statusTextFromTitle(title string) string {
	if utf8.RuneCountInString(title) <= maxStatusTextLen {
		return title
	}
	return string([]rune(title)[:maxStatusTextLen-1]) + "…"
}

// hasOpenBlocker は、その人がこの部屋にまだ未解決の詰まりを持っているか
func hasOpenBlocker(roomID, userID uint) bool {
	var count int64
	db.Model(&Blocker{}).Where("room_id = ? AND user_id = ? AND resolved_at IS NULL", roomID, userID).Count(&count)
	return count > 0
}

// syncStuckStatus は、詰まりを1件解決または削除したあと、その人の状況を残りの詰まりに合わせる。
//   - 未解決の詰まりがなくなったら、「詰まり中」から「作業中」に戻す
//   - まだ残っていれば、「詰まり中」のまま、一行を残っている詰まり（一番新しいもの）の題名にする
//     （詰まりを2件登録して後のほうを解決したとき、解決済みの題名で「詰まり中」と出続けないように）
// どちらも onlyIf を "stuck" にするので、その間に本人が自分で状況を変えていたら、何もしない。
// 「詰まり中」のまま一行だけ変えるときは、handleStatus が始まった時刻を引き継ぐので、詰まっている時間は0分に戻らない
func syncStuckStatus(h *Hub, roomID, userID uint) {
	var latest Blocker
	err := db.Where("room_id = ? AND user_id = ? AND resolved_at IS NULL", roomID, userID).
		Order("id desc").First(&latest).Error
	if err != nil {
		// 見つからない＝未解決の詰まりがもうない
		h.SetStatus(userID, "working", "", "stuck")
		return
	}
	h.SetStatus(userID, "stuck", statusTextFromTitle(latest.Title), "stuck")
}

// formatDuration は「45分」「2時間5分」のような長さの文字にする（解決までにかかった時間のお知らせ用）
func formatDuration(d time.Duration) string {
	minutes := int(d.Minutes())
	if minutes < 1 {
		return "1分未満"
	}
	if minutes < 60 {
		return fmt.Sprintf("%d分", minutes)
	}
	if minutes%60 == 0 {
		return fmt.Sprintf("%d時間", minutes/60)
	}
	return fmt.Sprintf("%d時間%d分", minutes/60, minutes%60)
}

// usernameOf はユーザー名を読む（お知らせの文に使う）
func usernameOf(userID uint) string {
	var u User
	db.First(&u, userID)
	return u.Username
}

// blockerForMember は、URL の部屋と詰まりを読み、ログイン中のユーザーがメンバーかを確かめる。
// ok が false のときは、エラーの返事をもう書いてある
func blockerForMember(c *gin.Context) (room Room, blocker Blocker, userID uint, ok bool) {
	room, userID, ok = roomForMember(c)
	if !ok {
		return
	}
	bid, err := strconv.ParseUint(c.Param("bid"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "不正な ID です"})
		return room, blocker, userID, false
	}
	// 別の部屋の詰まりを、この部屋の URL から操作できないよう、部屋 ID も条件に入れる
	if err := db.Where("id = ? AND room_id = ?", bid, room.ID).First(&blocker).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "この詰まりは見つかりません（削除されたかもしれません）"})
		return room, blocker, userID, false
	}
	return room, blocker, userID, true
}

func registerBlockerRoutes(r *gin.RouterGroup) {
	// 詰まりを登録する（メンバーなら誰でも）。登録した人の状況を「詰まり中」にし、チャットにもお知らせを流す
	r.POST("/rooms/:id/blockers", func(c *gin.Context) {
		room, userID, ok := roomForMember(c)
		if !ok {
			return
		}
		// 一行なので、改行は空白にしてから前後の空白を取る
		title := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(c.PostForm("title")))
		if title == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "何に詰まっているかを書いてください"})
			return
		}
		if utf8.RuneCountInString(title) > maxBlockerTitleLen {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("%d文字以内にしてください", maxBlockerTitleLen)})
			return
		}

		blocker := Blocker{RoomID: room.ID, UserID: userID, Title: title}
		if err := db.Create(&blocker).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "登録できませんでした"})
			return
		}

		h := getOrCreateHub(room.ID)
		name := usernameOf(userID)
		h.SendSystem(userID, name, fmt.Sprintf("%s さんが詰まりを登録しました：%s", name, title))
		publishBlocker(h, blocker.ID)
		h.SetStatus(userID, "stuck", statusTextFromTitle(title), "")
		c.Status(http.StatusNoContent)
	})

	// 「見ます」（自分が見ると手を挙げる）。もう一度押すと取り下げる。登録した本人は押せない
	r.POST("/rooms/:id/blockers/:bid/claim", func(c *gin.Context) {
		room, blocker, userID, ok := blockerForMember(c)
		if !ok {
			return
		}
		if blocker.UserID == userID {
			c.JSON(http.StatusBadRequest, gin.H{"error": "自分の詰まりには「見ます」を押せません"})
			return
		}
		if blocker.ResolvedAt != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "この詰まりはもう解決しています"})
			return
		}

		h := getOrCreateHub(room.ID)
		if blocker.HelperID != nil && *blocker.HelperID == userID {
			// 自分が手を挙げていたので、取り下げる（お知らせは流さない）
			db.Model(&Blocker{}).Where("id = ? AND helper_id = ?", blocker.ID, userID).Update("helper_id", nil)
			publishBlocker(h, blocker.ID)
			c.Status(http.StatusNoContent)
			return
		}

		// 「まだ誰も手を挙げていなければ」という条件つきで書き換える。
		// 2人がほぼ同時に押しても、DB が1行ずつ順番に書き換えるので、先に書き換えた1人だけが成功する
		// （先に読んでから確かめて書く、という2段階にすると、その間にもう1人が書き換えてしまうことがある）
		res := db.Model(&Blocker{}).
			Where("id = ? AND helper_id IS NULL AND resolved_at IS NULL", blocker.ID).
			Update("helper_id", userID)
		if res.Error != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存できませんでした"})
			return
		}
		if res.RowsAffected == 0 {
			publishBlocker(h, blocker.ID) // 画面が古いかもしれないので、今の状態を送り直す
			c.JSON(http.StatusConflict, gin.H{"error": "ほかの人が先に「見ます」を押しました"})
			return
		}

		name := usernameOf(userID)
		h.SendSystem(userID, name, fmt.Sprintf("%s さんが「%s」を見ます", name, blocker.Title))
		publishBlocker(h, blocker.ID)
		c.Status(http.StatusNoContent)
	})

	// 解決にする（登録した本人だけ）。本人の未解決がなくなったら、状況を「作業中」に戻す
	r.POST("/rooms/:id/blockers/:bid/resolve", func(c *gin.Context) {
		room, blocker, userID, ok := blockerForMember(c)
		if !ok {
			return
		}
		if blocker.UserID != userID {
			c.JSON(http.StatusForbidden, gin.H{"error": "解決にできるのは、登録した本人だけです"})
			return
		}
		now := time.Now()
		res := db.Model(&Blocker{}).Where("id = ? AND resolved_at IS NULL", blocker.ID).Update("resolved_at", now)
		if res.Error != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存できませんでした"})
			return
		}
		h := getOrCreateHub(room.ID)
		if res.RowsAffected == 0 {
			publishBlocker(h, blocker.ID) // もう解決していた（別のタブで押した、など）
			c.Status(http.StatusNoContent)
			return
		}

		name := usernameOf(userID)
		h.SendSystem(userID, name, fmt.Sprintf("%s さんの詰まりが解決しました（%s）：%s",
			name, formatDuration(now.Sub(blocker.CreatedAt)), blocker.Title))
		publishBlocker(h, blocker.ID)
		syncStuckStatus(h, room.ID, userID)
		c.Status(http.StatusNoContent)
	})

	// 未解決に戻す（登録した本人だけ）。状況も「詰まり中」に戻す
	r.POST("/rooms/:id/blockers/:bid/reopen", func(c *gin.Context) {
		room, blocker, userID, ok := blockerForMember(c)
		if !ok {
			return
		}
		if blocker.UserID != userID {
			c.JSON(http.StatusForbidden, gin.H{"error": "未解決に戻せるのは、登録した本人だけです"})
			return
		}
		res := db.Model(&Blocker{}).Where("id = ? AND resolved_at IS NOT NULL", blocker.ID).Update("resolved_at", nil)
		if res.Error != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存できませんでした"})
			return
		}
		h := getOrCreateHub(room.ID)
		if res.RowsAffected > 0 {
			name := usernameOf(userID)
			h.SendSystem(userID, name, fmt.Sprintf("%s さんが「%s」を未解決に戻しました", name, blocker.Title))
			h.SetStatus(userID, "stuck", statusTextFromTitle(blocker.Title), "")
		}
		publishBlocker(h, blocker.ID)
		c.Status(http.StatusNoContent)
	})

	// 削除する（登録した本人と、部屋の作成者だけ）。間違えて登録したときなどに使う。お知らせは流さない
	r.DELETE("/rooms/:id/blockers/:bid", func(c *gin.Context) {
		room, blocker, userID, ok := blockerForMember(c)
		if !ok {
			return
		}
		if blocker.UserID != userID && room.CreatedBy != userID {
			c.JSON(http.StatusForbidden, gin.H{"error": "削除できるのは、登録した本人と部屋の作成者だけです"})
			return
		}
		db.Delete(&Blocker{}, blocker.ID)

		h := getOrCreateHub(room.ID)
		msg, _ := json.Marshal(WSMessage{Type: "blockerDeleted", ID: blocker.ID})
		h.Publish(msg)
		if blocker.ResolvedAt == nil {
			syncStuckStatus(h, room.ID, blocker.UserID)
		}
		c.Status(http.StatusNoContent)
	})
}
