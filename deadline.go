package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// 締切カウントダウン。
// 「期間限定の作業部屋」というコンセプトを画面で見せる機能。部屋に締切の日時を1つ持たせ、
// ブラウザが残り時間を数える（数えるのはブラウザなので、サーバーは日時を保存して配るだけ）

// maxDeadlineAhead は、締切に設定できる一番先の日時（今からの長さ）。
// 打ち間違い（年を 2062 にするなど）で、意味のない締切になるのを防ぐ
const maxDeadlineAhead = 365 * 24 * time.Hour

// noticeZone は、チャットのお知らせに締切の日時を書くときのタイムゾーン（日本時間）。
// お知らせはただの文字なので、ブラウザで見ている人のタイムゾーンに直せない。利用者は日本の人を想定している。
// time.LoadLocation("Asia/Tokyo") は、本番のコンテナ（distroless）にタイムゾーンの情報がないと失敗するので、
// 「UTC から9時間進んだ時刻」として作る（日本には夏時間がないので、これで常に正しい）
var noticeZone = time.FixedZone("JST", 9*60*60)

// deadlineMessage は、部屋の今の締切を送るメッセージを作る（入室したときと、変わったとき）
func deadlineMessage(roomID uint) []byte {
	var room Room
	db.Select("deadline").First(&room, roomID)
	msg := WSMessage{Type: "deadline"}
	if room.Deadline != nil {
		msg.Deadline = formatWireTime(*room.Deadline)
	}
	b, _ := json.Marshal(msg)
	return b
}

// formatNoticeTime は、お知らせ用に「12/12(土) 18:00」の形にする
func formatNoticeTime(t time.Time) string {
	weekdays := []string{"日", "月", "火", "水", "木", "金", "土"}
	t = t.In(noticeZone)
	return fmt.Sprintf("%d/%d(%s) %02d:%02d", t.Month(), t.Day(), weekdays[t.Weekday()], t.Hour(), t.Minute())
}

func registerDeadlineRoutes(r *gin.RouterGroup) {
	// 締切を設定する、または消す（作成者だけ）。
	// フォームの deadline に RFC 3339 の日時（例：2026-12-12T09:00:00Z）を入れる。空なら締切を消す。
	// ブラウザの日時の入力欄はタイムゾーンを持たないので、ブラウザ側で UTC に直してから送ってもらう
	r.POST("/rooms/:id/deadline", func(c *gin.Context) {
		room, userID, ok := roomForMember(c)
		if !ok {
			return
		}
		if room.CreatedBy != userID {
			c.JSON(http.StatusForbidden, gin.H{"error": "締切を変えられるのは部屋の作成者だけです"})
			return
		}

		var deadline *time.Time // nil のままなら「締切を消す」
		if value := strings.TrimSpace(c.PostForm("deadline")); value != "" {
			t, err := time.Parse(time.RFC3339, value)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "日時の形が正しくありません"})
				return
			}
			now := time.Now()
			if !t.After(now) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "締切は今より後の日時にしてください"})
				return
			}
			if t.After(now.Add(maxDeadlineAhead)) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "締切は1年以内にしてください"})
				return
			}
			t = t.UTC().Truncate(time.Minute) // 秒以下は使わないので切り捨てる（表示は分まで）
			deadline = &t
		}

		// Update で1列だけ書き換える。nil を渡すと DB の値が NULL（未設定）になる
		if err := db.Model(&Room{}).Where("id = ?", room.ID).Update("deadline", deadline).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存できませんでした"})
			return
		}

		// 開いている全員の画面を変え、チャットにもお知らせを流す（見ていなかった人も、あとで履歴でわかるように）
		h := getOrCreateHub(room.ID)
		name := usernameOf(userID)
		if deadline != nil {
			h.SendSystem(userID, name, fmt.Sprintf("%s さんが締切を %s に設定しました", name, formatNoticeTime(*deadline)))
		} else {
			h.SendSystem(userID, name, fmt.Sprintf("%s さんが締切を消しました", name))
		}
		h.Publish(deadlineMessage(room.ID))
		c.Status(http.StatusNoContent)
	})
}
