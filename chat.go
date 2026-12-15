package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"gorm.io/gorm"
)

// maxRoomNameLen は、プロジェクト名の最大文字数（home.html の入力欄の maxlength と同じ値にする）。
// 長すぎる名前は一覧や見出しで「…」で切れて、どのプロジェクトか見分けられなくなるため
const maxRoomNameLen = 50

// BroadcastMsg はHubのbroadcastチャンネルで運ぶデータ
// チャットの文字列だけでなく、誰が送ったか（UserID・Username）も一緒に持つ
type BroadcastMsg struct {
	Content  string
	UserID   uint
	Username string
	Kind     string // 空なら普通のメッセージ、"system" なら詰まりの登録などのお知らせ、"image" なら画像（ChatMessage.Kind）
	Image    *ImageMeta // 画像のとき、保存したファイルの情報（images.go）。ほかは nil
}

// WSMessage はWebSocketでやり取りするJSONメッセージの共通フォーマット
// typeフィールドで「chat / presence / delete / me」などを区別する（一覧は README の「WebSocket のメッセージ」）
type WSMessage struct {
	Type      string `json:"type"`
	ID        uint   `json:"id,omitempty"`        // メッセージID（削除時に使う）
	Content   string `json:"content,omitempty"`   // チャット本文
	UserID    uint   `json:"userID,omitempty"`    // 送信者のユーザーID
	Username  string `json:"username,omitempty"`  // 送信者のユーザー名（表示用）
	Count     int    `json:"count,omitempty"`     // 在室人数（ユーザーの人数。タブの数ではない）
	CreatedAt string `json:"createdAt,omitempty"` // 投稿時刻（RFC 3339 の UTC。表示の形にするのはブラウザ側）
	EditedAt  string `json:"editedAt,omitempty"`  // 最後に編集した時刻（形は CreatedAt と同じ）。編集していなければ空

	// 履歴（type が "history" か "olderHistory"）で使う
	Messages []WSMessage `json:"messages,omitempty"` // 古い順に並んだメッセージ
	HasMore  bool        `json:"hasMore,omitempty"`  // これより古いメッセージがまだあるか
	// 再接続したときに、切れていた間のメッセージが多すぎて取り直せなかった。
	// ブラウザは今の表示を消して、この履歴で作り直す
	Reset bool `json:"reset,omitempty"`

	// 在室一覧（type が "presence"）で使う。今この部屋にいるユーザー（タブが複数でも1人）
	Users []PresenceUser `json:"users,omitempty"`

	// ブラウザからの「古い履歴をください」（type が "loadOlder"）で使う。この ID より古いものを返す
	Before uint `json:"before,omitempty"`

	// ブラウザからの「状況を変えたい」（type が "setStatus"）で使う。いまやっていることの一行は Content に入れる
	Status string `json:"status,omitempty"`

	// メッセージの種類（type が "chat" のとき）。"system" なら詰まりの登録などのお知らせ、"image" なら画像
	Kind string `json:"kind,omitempty"`
	// 画像（kind が "image" のとき）。URL と、表示する幅と高さ
	Image *ImageView `json:"image,omitempty"`

	// リアクション（reactions.go）。Reactions は付いているものの一覧（なければ空）、
	// Emoji はブラウザからの「この絵文字を付けたい、外したい」（type が "react"）で使う
	Reactions []ReactionView `json:"reactions,omitempty"`
	Emoji     string         `json:"emoji,omitempty"`

	// 詰まりボードで使う。"blockers" は一覧をまとめて（入室したとき）、"blocker" は1件が増えたか変わったとき
	Blockers []BlockerView `json:"blockers,omitempty"`
	Blocker  *BlockerView  `json:"blocker,omitempty"`

	// 締切（type が "deadline"）で使う。RFC 3339 の UTC。空（JSON に出てこない）なら締切は未設定
	Deadline string `json:"deadline,omitempty"`

	// GitHub 連携で使う。"githubEvents" は新しい順の一覧（入室したとき）、"githubEvent" は1件届いたとき
	GitHubEvents []GitHubEventView `json:"githubEvents,omitempty"`
	GitHubEvent  *GitHubEventView  `json:"githubEvent,omitempty"`
}

// RoomView はホーム画面（/rooms）がJSONで返す部屋1件分の情報
type RoomView struct {
	ID          uint   `json:"id"`
	Name        string `json:"name"`
	OnlineCount int    `json:"onlineCount"`
	IsOwner     bool   `json:"isOwner"` // 自分が作成した部屋か（削除ボタンの表示判定に使う）
}

// MemberView はメンバー一覧（GET /rooms/:id/members）が返す1人分の情報
type MemberView struct {
	ID       uint   `json:"id"` // ユーザー ID（メンバーを外すときに、どの人かを指定するのに使う）
	Username string `json:"username"`
	IsOwner  bool   `json:"isOwner"` // 部屋の作成者か

	// 状況ステータス（在室していない人の分も見られるように、メンバー一覧にも入れる）
	Status     string `json:"status,omitempty"`
	StatusText string `json:"statusText,omitempty"`
	StatusAt   string `json:"statusAt,omitempty"`
}

// cookieSecure は、ログインの Cookie に Secure（https のときだけブラウザが送る印）を付けるか。
// 普段は付ける（盗み見られる http で Cookie が流れないように）。環境変数 COOKIE_SECURE が "false" のときだけ外す。
// 外すのは、スマホから同じ Wi-Fi の PC（http://192.168.x.x:4001）を開いて確かめるときなど、
// https ではない開発用の環境のため（Chrome や Edge は http://localhost だけは安全とみなすので、外さなくても動く）。
// 書き忘れても安全な側（付ける）になるよう、"false" と書いたときだけ外す
func cookieSecure() bool {
	return os.Getenv("COOKIE_SECURE") != "false"
}

// currentUserID は、ログイン中のユーザーの ID をセッションから取り出す
// （authRequired を通ったあとのハンドラでだけ使う。ログインしていることは確認済み）
func currentUserID(c *gin.Context) uint {
	return sessions.Default(c).Get("userID").(uint)
}

// kickFromRoom は、そのユーザーがこの部屋に開いている接続を切る（部屋の Hub があるときだけ。
// Hub がない＝誰もその部屋を開いたことがないので、切る接続もない）
func kickFromRoom(roomID, userID uint, reason string) {
	hubsMu.Lock()
	h, ok := hubs[roomID]
	hubsMu.Unlock()
	if ok {
		h.KickUser(userID, reason)
	}
}

// roomForMember は、URL の :id の部屋を読み、ログイン中のユーザーがメンバーかを確かめる。
// メンバーでなければ、部屋が存在していても「見つかりません」と返す
// （「403 権限がありません」と返すと、その ID の部屋があることが他人にわかってしまうため）。
// ok が false のときは、エラーの返事をもう書いてあるので、呼び出し側はそのまま return する
func roomForMember(c *gin.Context) (room Room, userID uint, ok bool) {
	roomID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.String(http.StatusBadRequest, "不正な部屋IDです")
		return room, 0, false
	}

	userID = currentUserID(c)
	db.First(&room, roomID)
	if room.ID == 0 || !isMember(room.ID, userID) {
		c.String(http.StatusNotFound, "部屋が見つかりません")
		return room, userID, false
	}
	return room, userID, true
}

func main() {
	// 最初に DB につなぐ（.env の読み込みもここで行うので、環境変数を読むより先に呼ぶ）
	initDB()
	// GitHub の通知を裏で1件ずつ処理する goroutine を動かす（github.go）
	go githubWorker()
	// 画像の保存先（images.go）。Docker では volume をつないだ場所を環境変数で渡す
	if dir := os.Getenv("UPLOAD_DIR"); dir != "" {
		uploadDir = dir
	}
	if err := os.MkdirAll(uploadDir, 0o750); err != nil {
		log.Printf("画像の保存先 %s を作れませんでした（画像は送れません）: %v", uploadDir, err)
	}

	r := gin.Default()
	r.LoadHTMLGlob("templates/*.html") // templates フォルダの HTML を、起動時にテンプレートとして読み込む

	// session_secret はログイン状態の Cookie に署名する鍵。空のまま起動すると、
	// 誰でも同じ「空の鍵」で Cookie を作れてしまい、他人になりすませる。
	// 設定忘れに気づけるよう、空なら起動しない
	sessionSecret := os.Getenv("session_secret")
	if sessionSecret == "" {
		log.Fatal("環境変数 session_secret が設定されていません。.env を確認してください")
	}
	if len(sessionSecret) < 32 {
		log.Println("警告: session_secret が短すぎます。32文字以上のランダムな文字列にしてください")
	}

	if !cookieSecure() {
		log.Println("警告: COOKIE_SECURE=false のため、ログインの Cookie を http でも送ります。本番では使わないでください")
	}

	store := cookie.NewStore([]byte(sessionSecret))
	r.Use(sessions.Sessions("session", store))

	store.Options(sessions.Options{
		Path:     "/",
		MaxAge:   86400 * 30, // 30日
		Secure:   cookieSecure(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	// CSS などの静的ファイル。ブラウザが古い CSS を覚えたまま使い続けないよう、
	// 毎回「新しくなっていないか」をサーバーに確認させる（no-cache）。
	// 変わっていなければ 304（中身なし）が返るだけなので、通信量はほとんど増えない
	static := r.Group("/static", func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
	})
	static.Static("/", "./static")

	r.Any("/register", registerHandler)
	r.Any("/login", loginHandler)
	r.POST("/logout", logoutHandler) // ログアウトは POST のみ（理由は auth.go の logoutHandler を参照）

	wsupgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
	}

	// GitHub からの通知を受け取る URL（ログインは要らない。本物かどうかは署名で確かめる）
	registerGitHubWebhook(r)

	authorized := r.Group("/")
	authorized.Use(authRequired)
	{
		// ホーム画面：部屋一覧ページ
		authorized.GET("/", func(c *gin.Context) {
			http.ServeFile(c.Writer, c.Request, "templates/home.html")
		})

		// 部屋一覧をJSONで返す（home.htmlのJSがfetchする）。
		// 自分がメンバーの部屋（自分で作った部屋と、招待された部屋）だけを返す
		authorized.GET("/rooms", func(c *gin.Context) {
			currentUserID := currentUserID(c)

			// JOIN：rooms の各行に、room_members の「同じ部屋の行」をつなげる。
			// そのうち user_id が自分の行だけを残すと、自分がメンバーの部屋だけになる
			var rooms []Room
			db.Joins("JOIN room_members ON room_members.room_id = rooms.id").
				Where("room_members.user_id = ?", currentUserID).
				Order("rooms.created_at asc").
				Find(&rooms)

			views := make([]RoomView, 0, len(rooms))
			for _, room := range rooms {
				hubsMu.Lock()
				h, ok := hubs[room.ID]
				hubsMu.Unlock()

				onlineCount := 0
				if ok {
					// h.clientsはHubのgoroutineしか直接触らないので、
					// ここではチャンネル経由(OnlineCount)で安全に問い合わせる
					onlineCount = h.OnlineCount()
				}

				views = append(views, RoomView{
					ID:          room.ID,
					Name:        room.Name,
					OnlineCount: onlineCount,
					IsOwner:     room.CreatedBy == currentUserID,
				})
			}

			c.JSON(http.StatusOK, views)
		})

		// 部屋を新規作成する
		// 返事は JSON（成功：{"id": 部屋のID}、失敗：{"error": "理由"}）。
		// home.html の JavaScript が受け取り、失敗したらフォームの上に理由を出す
		authorized.POST("/rooms", func(c *gin.Context) {
			name := strings.TrimSpace(c.PostForm("name")) // 前後の空白を取る（空白だけの名前を防ぐ）
			if name == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "プロジェクト名を入力してください"})
				return
			}
			// 文字数は utf8.RuneCountInString で数える（len だと日本語1文字を3と数えてしまう）
			if utf8.RuneCountInString(name) > maxRoomNameLen {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("プロジェクト名は%d文字以内にしてください", maxRoomNameLen)})
				return
			}

			currentUserID := currentUserID(c)

			// 部屋の作成と、作成者をメンバーに入れるのを「両方成功するか、両方なかったことにするか」にする
			// （トランザクション）。部屋だけできて作成者がメンバーにいないと、誰も入れない部屋が残るため
			room := Room{Name: name, CreatedBy: currentUserID}
			err := db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Create(&room).Error; err != nil {
					return err
				}
				return tx.Create(&RoomMember{RoomID: room.ID, UserID: currentUserID}).Error
			})
			if err != nil {
				// 部屋名の重複は許しているので、ここに来るのは DB の不調などのとき
				log.Printf("部屋を作成できませんでした: %v", err)
				c.JSON(http.StatusInternalServerError, gin.H{"error": "プロジェクトを作成できませんでした。もう一度お試しください"})
				return
			}

			c.JSON(http.StatusCreated, gin.H{"id": room.ID})
		})

		// 部屋を削除する（作成者本人のみ）
		authorized.DELETE("/rooms/:id", func(c *gin.Context) {
			room, currentUserID, ok := roomForMember(c)
			if !ok {
				return
			}
			if room.CreatedBy != currentUserID {
				c.String(http.StatusForbidden, "この部屋を削除できるのは作成者だけです")
				return
			}

			// 先に DB から消す。こうすると、このあと画面や WebSocket を開こうとした人は
			// roomForMember で「見つかりません」になり、削除された部屋に入れない
			db.Where("room_id = ?", room.ID).Delete(&ChatMessage{})
			db.Where("room_id = ?", room.ID).Delete(&RoomMember{})
			db.Where("room_id = ?", room.ID).Delete(&Blocker{})
			db.Where("room_id = ?", room.ID).Delete(&GitHubEvent{})
			db.Where("room_id = ?", room.ID).Delete(&MessageReaction{})
			db.Delete(&room)
			// 画像のファイルも部屋のフォルダごと消す（メッセージは論理削除で行が残るが、画像はディスクを使うので消す）
			if err := os.RemoveAll(roomImageDir(room.ID)); err != nil {
				log.Printf("部屋の画像を消せませんでした: %v", err)
			}

			// 部屋の Hub を一覧（hubs）から外し、接続中の人に知らせて切る
			// （知らせを受けたブラウザはホームへ戻る）。
			// 一覧から外すのは、プロジェクト一覧の人数の問い合わせなどで、削除された部屋の Hub を探さないようにするため
			// （Hub の goroutine 自体は残る。理由は hub.go の roomDeleted の説明を参照）
			hubsMu.Lock()
			h, ok := hubs[room.ID]
			delete(hubs, room.ID)
			hubsMu.Unlock()
			if ok {
				h.NotifyRoomDeleted()
			}

			c.Status(http.StatusNoContent)
		})

		// 部屋のメンバー一覧（メンバーなら誰でも見られる）。作成者を先頭に、入った順に並べる
		authorized.GET("/rooms/:id/members", func(c *gin.Context) {
			room, _, ok := roomForMember(c)
			if !ok {
				return
			}

			var rows []struct {
				UserID     uint
				Username   string
				Status     string
				StatusText string
				StatusAt   *time.Time
			}
			db.Table("room_members").
				Select("users.id AS user_id, users.username, room_members.status, room_members.status_text, room_members.status_at").
				Joins("JOIN users ON users.id = room_members.user_id").
				Where("room_members.room_id = ?", room.ID).
				Order("room_members.created_at asc").
				Scan(&rows)

			members := make([]MemberView, 0, len(rows))
			for _, r := range rows {
				m := MemberView{ID: r.UserID, Username: r.Username, IsOwner: r.UserID == room.CreatedBy,
					Status: r.Status, StatusText: r.StatusText}
				if r.StatusAt != nil && r.Status != "" {
					m.StatusAt = formatWireTime(*r.StatusAt)
				}
				members = append(members, m)
			}
			c.JSON(http.StatusOK, members)
		})

		// メンバーを招待する（作成者本人のみ）。ユーザー名で相手を指定する。
		// 招待された人は、次にプロジェクト一覧を読み込んだときにこの部屋が出て、入室できるようになる。
		// 返事は JSON（成功：{"username": ...}、失敗：{"error": "理由"}）
		authorized.POST("/rooms/:id/members", func(c *gin.Context) {
			room, currentUserID, ok := roomForMember(c)
			if !ok {
				return
			}
			if room.CreatedBy != currentUserID {
				c.JSON(http.StatusForbidden, gin.H{"error": "招待できるのは部屋の作成者だけです"})
				return
			}

			username := strings.TrimSpace(c.PostForm("username"))
			if username == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "ユーザー名を入力してください"})
				return
			}

			var user User
			db.Where("username = ?", username).First(&user)
			if user.ID == 0 {
				c.JSON(http.StatusNotFound, gin.H{"error": "「" + username + "」というユーザーはいません"})
				return
			}
			if isMember(room.ID, user.ID) {
				c.JSON(http.StatusConflict, gin.H{"error": user.Username + " さんはもうメンバーです"})
				return
			}

			if err := db.Create(&RoomMember{RoomID: room.ID, UserID: user.ID}).Error; err != nil {
				// 同時に2回招待したときなど。一意の制約に当たって失敗する
				c.JSON(http.StatusConflict, gin.H{"error": "招待できませんでした。もう一度お試しください"})
				return
			}
			c.JSON(http.StatusCreated, gin.H{"username": user.Username})
		})

		// メンバーを外す（作成者本人のみ。作成者自身は外せない）。:userID は外す人のユーザー ID
		authorized.DELETE("/rooms/:id/members/:userID", func(c *gin.Context) {
			room, currentUserID, ok := roomForMember(c)
			if !ok {
				return
			}
			if room.CreatedBy != currentUserID {
				c.JSON(http.StatusForbidden, gin.H{"error": "メンバーを外せるのは部屋の作成者だけです"})
				return
			}

			targetID, err := strconv.ParseUint(c.Param("userID"), 10, 64)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "不正なユーザーIDです"})
				return
			}
			if uint(targetID) == room.CreatedBy {
				c.JSON(http.StatusBadRequest, gin.H{"error": "作成者は外せません"})
				return
			}

			// RowsAffected：実際に消えた行の数。0 なら、もともとメンバーではなかった
			result := db.Where("room_id = ? AND user_id = ?", room.ID, targetID).Delete(&RoomMember{})
			if result.RowsAffected == 0 {
				c.JSON(http.StatusNotFound, gin.H{"error": "そのユーザーはメンバーではありません"})
				return
			}

			// DB から消したあとで、今開いている接続も切る（順番が逆だと、切った直後に入り直せてしまう）
			kickFromRoom(room.ID, uint(targetID), "この部屋のメンバーから外されました")
			c.Status(http.StatusNoContent)
		})

		// 自分から部屋を抜ける（作成者は抜けられない。部屋をなくすときは削除する）
		authorized.POST("/rooms/:id/leave", func(c *gin.Context) {
			room, currentUserID, ok := roomForMember(c)
			if !ok {
				return
			}
			if room.CreatedBy == currentUserID {
				c.JSON(http.StatusBadRequest, gin.H{"error": "作成者は部屋を抜けられません。不要になったら部屋を削除してください"})
				return
			}

			db.Where("room_id = ? AND user_id = ?", room.ID, currentUserID).Delete(&RoomMember{})
			// 自分がほかのタブでもこの部屋を開いていたら、そちらも閉じる
			kickFromRoom(room.ID, currentUserID, "この部屋を抜けました")
			c.Status(http.StatusNoContent)
		})

		// 詰まりボード（blockers.go）
		registerBlockerRoutes(authorized)
		registerDeadlineRoutes(authorized)
		registerGitHubRoutes(authorized)
		registerImageRoutes(authorized)

		// 部屋ごとのチャット画面（メンバーだけ）
		authorized.GET("/rooms/:id", func(c *gin.Context) {
			room, currentUserID, ok := roomForMember(c)
			if !ok {
				return
			}

			c.HTML(http.StatusOK, "chat.html", gin.H{
				"RoomName": room.Name,
				"IsOwner":  room.CreatedBy == currentUserID, // 作成者にだけ招待の入力欄を出す
			})
		})

		// 部屋ごとのWebSocket接続（メンバーだけ）。
		// 画面（/rooms/:id）で確かめていても、WebSocket の URL は直接たたけるので、ここでも必ず確かめる
		authorized.GET("/rooms/:id/ws", func(c *gin.Context) {
			room, currentUserID, ok := roomForMember(c)
			if !ok {
				return
			}

			conn, err := wsupgrader.Upgrade(c.Writer, c.Request, nil)
			if err != nil {
				log.Printf("Failed to set websocket upgrade: %+v\n", err)
				return
			}

			// DBからユーザー名を取得（メッセージに添えて表示するため）
			var currentUser User
			db.First(&currentUser, currentUserID)

			// ?after=123：再接続のとき、ブラウザが「ID 123 までは表示済み」と教えてくれる。
			// あれば、Hub はそれより新しいメッセージだけを送る。なければ（初めての接続）0 にして最新の履歴を送る
			afterID, _ := strconv.ParseUint(c.Query("after"), 10, 64)

			hub := getOrCreateHub(room.ID)
			client := &Client{
				hub:      hub,
				conn:     conn,
				send:     make(chan []byte, 256),
				userID:   currentUserID,
				username: currentUser.Username,
				afterID:  uint(afterID),
			}

			// ① 自分のユーザーIDをブラウザに教える（削除ボタンの表示判定に使う）
			// この時点ではwritePumpがまだ動いていないので、直接書き込んでも安全
			meMsg, _ := json.Marshal(WSMessage{Type: "me", UserID: currentUserID})
			conn.WriteMessage(websocket.TextMessage, meMsg)

			// ② 書き込み・読み取り専用のgoroutineを起動してからHubに登録する。
			// 過去の履歴は、ここではなく Hub が登録のときに送る（hub.go の run の register を参照）。
			// ここで履歴を送ってから登録すると、その間に他の人が送ったメッセージを取りこぼすため
			go client.writePump()
			go client.readPump()
			hub.register <- client
		})
	}

	fmt.Println("DevChat 起動: http://localhost:4001/")
	r.Run(":4001")
}
