package main

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

const (
	// pongWait: この時間だけ相手からの応答(pong)が無ければ「接続が死んでいる」とみなす
	pongWait = 60 * time.Second
	// pingPeriod: pongWaitより少し短い間隔でこちらからping送信する
	pingPeriod = (pongWait * 9) / 10
	// writeWait: 書き込み1回あたりのタイムアウト
	writeWait = 10 * time.Second
	// chatMinInterval: 1接続からのチャット送信を受け付ける最短間隔（連投・スパム対策）
	chatMinInterval = 500 * time.Millisecond
	// maxMessageLen: 1メッセージの最大文字数（chat.html の MAX_MESSAGE_LEN と同じ値にする）
	maxMessageLen = 2000
	// maxFrameBytes: 1回に受け取るデータの最大サイズ。これを超えるとライブラリが接続を切る。
	// 2000文字（日本語は1文字最大4バイト）と JSON の改行のエスケープなどを考えても十分な大きさにしている。
	// 上限がないと、巨大なデータを送りつけてサーバーのメモリを使い切らせる攻撃ができてしまう
	maxFrameBytes = 32 * 1024
	// historyPageSize: 履歴を1回に送る件数（入室したとき、上にスクロールしたとき）
	historyPageSize = 50
	// maxStatusTextLen: 状況の「いまやっていること」の最大文字数（chat.html の maxlength と同じ値にする）
	maxStatusTextLen = 50
	// statusMinInterval: 1接続から状況の変更を受け付ける最短間隔（連打で DB への書き込みと全員への配信が続かないように）
	statusMinInterval = 1 * time.Second
	// typingMinInterval: 1接続からの「入力中」を中継する最短間隔。
	// 制限がないと、大量に送られたときに全員へ中継し続け、受け取りの遅い人の送信キューがあふれて切断されてしまう
	// （ブラウザは約1.5秒に1回しか送らないので、普通に使っていて捨てられることはない）
	typingMinInterval = 1 * time.Second
	// staleStatusAfter: 不在だった人が戻ってきたとき、状況を設定してからこれ以上たっていれば「未設定」に戻す。
	// 何日も前の「作業中」がそのまま出ないように。スリープや Wi-Fi の切り替えで少し切れただけなら残る長さにしている
	staleStatusAfter = 12 * time.Hour
)

// statusLabels は、状況ステータスとして受け付ける値（画面に出す名前は chat.html の STATUS_LABELS）。
// ここにない値は受け付けない。空文字は「状況なし」に戻すとき
var statusLabels = map[string]bool{
	"working": true, // 作業中
	"stuck":   true, // 詰まり中
	"break":   true, // 休憩
	"sleep":   true, // 仮眠中
}

// Hub は「1つのチャットルーム」を表す。
// このHubの中身（clientsマップ）はrun()を動かしているgoroutine以外は
// 直接触らない。他のgoroutineはすべてチャンネル経由でHubに話しかける。
// → mapを直接ロックする必要がなくなる（Goの「メモリ共有より通信」の考え方）
type Hub struct {
	id uint

	clients map[*Client]bool

	register    chan *Client
	unregister  chan *Client
	broadcast   chan BroadcastMsg
	deleteReq   chan DeleteReq
	editReq     chan EditReq
	reactReq    chan ReactReq
	typingReq   chan TypingReq
	countReq    chan chan int
	roomDeleted chan struct{}
	direct      chan DirectMsg
	kickUser    chan KickReq
	statusReq   chan StatusReq
	idleReq     chan IdleReq
	publish     chan []byte

	// statuses: ユーザー ID → 状況ステータス。在室一覧に状況を付けて送るために、DB の内容を覚えておく。
	// 入室したときに DB から読み、変えるときは DB とここを両方書き換える（Hub の goroutine だけが読み書きする）
	statuses map[uint]UserStatus

	// presenceChanged: 在室者が変わった目印。run() が1つのイベントを処理し終えたら、
	// これが立っていれば在室一覧を全員に送る（Hub の goroutine だけが読み書きする）
	presenceChanged bool

	// deleted: 部屋が削除された目印（Hub の goroutine だけが読み書きする）。
	// 立ったあとは、新しい接続を受け付けず、届いたチャットや状況も DB に保存しない
	deleted bool
}

// KickReq は「このユーザーの接続を部屋から外して」という依頼（メンバーから外した・自分で抜けたとき）。
// 同じ人がタブを複数開いていることもあるので、接続ではなくユーザー ID で指定する
type KickReq struct {
	UserID uint
	Reason string // ブラウザに出す理由（例：「この部屋のメンバーから外されました」）
}

// UserStatus は1人分の状況ステータス（DB では room_members の status、status_text、status_at）
type UserStatus struct {
	Status string    // working / stuck / break / sleep。空なら未設定
	Text   string    // いまやっていることの一行
	At     time.Time // 今の状況になった時刻
}

// StatusReq は「状況をこう変えたい」という依頼（readPump で中身を確かめてから Hub に渡す）
type StatusReq struct {
	UserID uint
	Status string
	Text   string
	OnlyIf string // 空でなければ、今の状況がこれと同じときだけ変える（Hub.SetStatus を参照）
}

// IdleReq は「この接続（タブ）の人が、PC を操作していない／また操作し始めた」という知らせ。
// ブラウザの Idle Detection API（使う人が許可したときだけ動く）が気づいて送ってくる
type IdleReq struct {
	Client *Client
	Idle   bool
}

// DirectMsg は、部屋の全員ではなく特定の1接続だけに送るメッセージ（エラーの通知など）。
// readPump から c.send に直接書き込むと、Hub が c.send を close した直後に書き込んで
// panic することがあるので、他のイベントと同じく Hub の goroutine を通して送る
type DirectMsg struct {
	Client *Client
	Msg    []byte
}

// EditReq は「このメッセージの本文をこう直したい」という依頼（readPump で中身を確かめてから Hub に渡す）
type EditReq struct {
	MsgID   uint
	UserID  uint
	Content string
}

// DeleteReq はメッセージ削除リクエストをHubに伝えるためのデータ
type DeleteReq struct {
	MsgID  uint
	UserID uint
}

// TypingReq はタイピング状態の変化をHubに伝えるためのデータ
type TypingReq struct {
	Kind     string // "typing" または "stopTyping"
	UserID   uint
	Username string
}

// Client は「1つのWebSocket接続（＝1人のユーザーの1つのタブ）」を表す。
type Client struct {
	hub      *Hub
	conn     *websocket.Conn
	send     chan []byte // このクライアントへ送るべきメッセージのキュー
	userID   uint
	username string

	// afterID: 再接続のとき、ブラウザがすでに表示しているメッセージの一番新しい ID（初めての接続なら 0）。
	// Hub は登録のとき、これより新しいメッセージだけを送る
	afterID uint

	// idle: この接続の人が PC を操作していない（離席中）か。Hub の goroutine だけが読み書きする。
	// DB には保存しない（今そこにいるかどうかの一時的な情報なので、接続が切れたら消えてよい）
	idle bool
	// lastIdleSent: readPump が最後に Hub へ伝えた離席の状態（同じ知らせが続いたら Hub に渡さない）。readPump だけが触る
	lastIdleSent bool

	// lastStatusAt: 直近で状況を変えた時刻（レート制限用。lastChatAt と同じく readPump だけが触る）
	lastStatusAt time.Time

	// lastTypingAt: 直近で「入力中」を中継した時刻（レート制限用。readPump だけが触る）
	lastTypingAt time.Time
	// lastReactAt: 直近でリアクションを付けたか外した時刻（レート制限用。readPump だけが触る）
	lastReactAt time.Time
	// typingShown: 「入力中」を中継して、まだ stopTyping で消していないか（readPump だけが触る）
	typingShown bool

	// lastChatAt: 直近でチャットを送信した時刻（レート制限用）。
	// readPumpのgoroutineだけが読み書きするので、他のフィールドと同様に
	// mutexなどの同期は不要（1接続につきreadPumpは1つしか動かないため）
	lastChatAt time.Time
}

// hubs は roomID → Hub の対応表（部屋のレジストリ）。
// hubsMu は「同時に2つのリクエストが同じ部屋のHubを新規作成しようとする」
// ようなケースからこのマップ自体を守るための唯一のミューテックス。
// （Hub内部のclientsマップとは保護対象が別なので、ここでしかロックを使わない）
var hubs = make(map[uint]*Hub)
var hubsMu sync.Mutex

// newHub はHubを作るだけで、run()はまだ動かさない
func newHub(roomID uint) *Hub {
	return &Hub{
		id:          roomID,
		clients:     make(map[*Client]bool),
		register:    make(chan *Client),
		unregister:  make(chan *Client),
		broadcast:   make(chan BroadcastMsg),
		deleteReq:   make(chan DeleteReq),
		editReq:     make(chan EditReq),
		reactReq:    make(chan ReactReq),
		typingReq:   make(chan TypingReq),
		countReq:    make(chan chan int),
		roomDeleted: make(chan struct{}),
		direct:      make(chan DirectMsg),
		kickUser:    make(chan KickReq),
		statusReq:   make(chan StatusReq),
		idleReq:     make(chan IdleReq),
		publish:     make(chan []byte),
		statuses:    make(map[uint]UserStatus),
	}
}

// KickUser は、そのユーザーがこの部屋に開いている接続をすべて切る。
// clients マップは Hub の goroutine しか触らないので、ここでもチャネルで依頼する（NotifyRoomDeleted と同じ考え方）
func (h *Hub) KickUser(userID uint, reason string) {
	h.kickUser <- KickReq{UserID: userID, Reason: reason}
}

// Publish は、HTTP のハンドラなど Hub の外から、部屋の全員にメッセージを送る（詰まりボードの更新など）。
// clients マップは Hub の goroutine しか触らないので、ここでもチャネルで依頼する
func (h *Hub) Publish(msg []byte) {
	h.publish <- msg
}

// SetStatus は、Hub の外から誰かの状況を変える（詰まりボードと状況の連動で使う）。
// onlyIf が空でなければ、今の状況がそれと同じときだけ変える（「詰まり中」のときだけ「作業中」に戻す、など）
func (h *Hub) SetStatus(userID uint, status, text, onlyIf string) {
	h.statusReq <- StatusReq{UserID: userID, Status: status, Text: text, OnlyIf: onlyIf}
}

// SendSystem は、詰まりの登録などのお知らせをチャットに流す。普通のメッセージと同じく
// Hub の goroutine で DB に保存してから配信するので、入室時の履歴との間で取りこぼしも二重も起きない
func (h *Hub) SendSystem(userID uint, username, text string) {
	h.broadcast <- BroadcastMsg{Content: text, UserID: userID, Username: username, Kind: "system"}
}

// OnlineCount は現在の在室人数を安全に取得する。
// h.clientsはh.run()のgoroutineしか直接触らない、というルールを守るため、
// 「問い合わせ用のチャンネル」を送り、run()側に返信してもらう形にしている。
// （ここでmutexを使ってh.clientsを直接読むと、h.run()のgoroutineとの間で
//
//	同期されていない並行アクセスになり、更新が反映されずに古い値を読み続ける
//	ことがあるGoのメモリモデル上の問題を引き起こす）
func (h *Hub) OnlineCount() int {
	reply := make(chan int)
	h.countReq <- reply
	return <-reply
}

// NotifyRoomDeleted はこの部屋がDB上で削除されたことを、接続中の全クライアントに知らせて、接続を切る。
// h.clientsをHTTPハンドラ側から直接触らないように、こちらもchannel経由でHubの
// goroutineに処理してもらう（OnlineCountと同じ考え方）
func (h *Hub) NotifyRoomDeleted() {
	h.roomDeleted <- struct{}{}
}

// getOrCreateHub は指定した部屋のHubを返す。まだ存在しなければ作って
// 専用のgoroutine（h.run()）を起動する。
// 一度作られたHubはプロセスが動いている間ずっと生き続ける
// （空室になっても破棄しない。誰もいなくてもselectで待つだけなのでコストはほぼゼロ。
//
//	最後の1人の退室と次の人の入室が同時に起きた場合の競合を避けられる、
//	という理由でこの単純な方針を選んでいる）
func getOrCreateHub(roomID uint) *Hub {
	hubsMu.Lock()
	defer hubsMu.Unlock()

	if h, ok := hubs[roomID]; ok {
		return h
	}

	h := newHub(roomID)
	hubs[roomID] = h
	go h.run()
	return h
}

// run はこの部屋専用のイベントループ。1本のgoroutineで動き続け、
// register/unregister/broadcast/deleteReq/typingReq を順番に1つずつ処理する。
// これにより「DBへの保存」と「全員への配信」の間で競合が起きない。
func (h *Hub) run() {
	for {
		select {
		case c := <-h.register:
			// 削除された部屋には入れない。削除の直前に WebSocket の確認を通った接続が、
			// 削除のあとに登録しに来ることがあるので、ここでも断る（c.send を閉じると writePump が接続を閉じる）
			if h.deleted {
				close(c.send)
				break // select を抜ける（for は続く）
			}
			// 部屋に加える前に、最新の履歴を送る。
			// メッセージの DB 保存（handleChat）もこの goroutine で1つずつ行っているので、
			// ここで読んだ履歴には「今までに保存されたメッセージ」がすべて入っていて、
			// これから届くメッセージは、部屋に加えたあとの配信で届く。
			// そのため、取りこぼしも二重に届くことも起きない
			// （c.send はまだ空なので、詰まって送れないことはない）
			// 再接続のとき（afterID がある）は、切れていた間のメッセージだけを送る
			var first []byte
			if c.afterID > 0 {
				first = missedMessage(h.id, c.afterID)
			} else {
				first = historyMessage("history", h.id, 0)
			}
			select {
			case c.send <- first:
			default:
			}
			// 詰まりボードの今の一覧も送る。ボードの変更（Publish）もこの goroutine を通るので、
			// 履歴と同じく、ここで読んだ一覧のあとの変更は必ず届く
			select {
			case c.send <- blockersMessage(h.id):
			default:
			}
			// 締切も同じ考え方で送る（締切の変更の Publish もこの goroutine を通る）
			select {
			case c.send <- deadlineMessage(h.id):
			default:
			}
			// GitHub の通知の一覧も同じ考え方で送る（新しい通知の Publish もこの goroutine を通る）
			select {
			case c.send <- githubEventsMessage(h.id):
			default:
			}
			// 在室一覧に状況を付けるため、まだ覚えていなければ DB から読む
			if _, ok := h.statuses[c.userID]; !ok {
				h.statuses[c.userID] = loadStatus(h.id, c.userID)
			}
			// 不在だった人が戻ってきた（ほかのタブでもまだ部屋にいなかった）なら、古い状況を消す
			if !h.userPresent(c.userID) {
				h.clearStaleStatus(c.userID)
			}
			h.clients[c] = true
			h.presenceChanged = true

		case c := <-h.unregister:
			if _, ok := h.clients[c]; ok {
				delete(h.clients, c)
				close(c.send)
				h.presenceChanged = true
			}

		case bm := <-h.broadcast:
			// 削除のあと、接続が閉じきるまでの間に届いたチャットは、削除された部屋に保存しない
			if !h.deleted {
				h.handleChat(bm)
			} else if bm.Image != nil {
				// 削除と入れ違いに保存された画像のファイルは、どのメッセージからも使われないので消す
				removeImageFile(h.id, bm.Image.Key)
			}

		case req := <-h.deleteReq:
			h.handleDelete(req)

		case req := <-h.editReq:
			// 削除された部屋のメッセージは書き換えない
			if !h.deleted {
				h.handleEdit(req)
			}

		case req := <-h.reactReq:
			if !h.deleted {
				h.handleReact(req)
			}

		case req := <-h.typingReq:
			h.handleTyping(req)

		case reply := <-h.countReq:
			// 在室人数は、接続（タブ）の数ではなく、いるユーザーの人数
			reply <- len(h.presentUsers())

		case <-h.roomDeleted:
			// 全員に「削除された」と知らせてから、全員の接続を切る。
			// 知らせるだけで切らないと、開発者ツールなどで接続を残したまま、削除された部屋に書き込めてしまう。
			// 知らせを送ってから c.send を閉じるので、writePump は知らせを送り終えてから接続を閉じる（kickUser と同じ）
			h.deleted = true
			msg, _ := json.Marshal(WSMessage{Type: "roomDeleted"})
			for c := range h.clients {
				select {
				case c.send <- msg:
				default:
				}
				close(c.send)
				delete(h.clients, c)
			}
			// この goroutine（run）は終わらせない。切った接続の readPump が、このあと unregister に
			// 「抜けます」と送ってくるので、受け取る側がいないとその goroutine が止まったままになるため。
			// 誰もいない Hub が待っているだけなら、ほとんど資源を使わない

		case req := <-h.statusReq:
			// 削除された部屋のメンバーの行に、状況を書かない
			if !h.deleted {
				h.handleStatus(req)
			}

		case msg := <-h.publish:
			h.send(msg)

		case req := <-h.idleReq:
			// まだ部屋にいる接続で、状態が変わったときだけ在室一覧を送り直す
			if _, ok := h.clients[req.Client]; ok && req.Client.idle != req.Idle {
				req.Client.idle = req.Idle
				h.presenceChanged = true
			}

		case req := <-h.kickUser:
			// メンバーから外れて DB の行（状況も）が消えたので、覚えている状況も忘れる。
			// もう一度招待されたら、入室したときに新しい行から読み直す
			delete(h.statuses, req.UserID)
			msg, _ := json.Marshal(WSMessage{Type: "removed", Content: req.Reason})
			for c := range h.clients {
				if c.userID != req.UserID {
					continue
				}
				// 理由を送ってから c.send を閉じる。チャネルは閉じたあとも、中に残っている分は
				// 先に受け取れるので、writePump は理由を送り終えてから接続を閉じる
				select {
				case c.send <- msg:
				default:
				}
				close(c.send)
				delete(h.clients, c)
				h.presenceChanged = true
			}

		case dm := <-h.direct:
			// まだ部屋にいる（c.send が close されていない）ときだけ送る。
			// 送信キューが詰まっていたら、通知は諦めて捨てる（エラーの通知のために全体を止めない）
			if _, ok := h.clients[dm.Client]; ok {
				select {
				case dm.Client.send <- dm.Msg:
				default:
				}
			}
		}

		// 1つのイベントを処理し終えたら、在室者が変わっていれば全員に知らせる。
		// 在室の知らせを送る途中で遅い接続を切ると、また在室者が変わるので、変わらなくなるまでくり返す
		for h.presenceChanged {
			h.presenceChanged = false
			h.broadcastPresence()
		}
	}
}

// send はこのHubに参加している全クライアントへメッセージを送る。
// 送信先クライアントのsendチャンネルが詰まっている（bufferが満杯）場合は
// そのクライアントを切断扱いにする（遅いクライアントのために全体を止めない）
func (h *Hub) send(msg []byte) {
	for c := range h.clients {
		select {
		case c.send <- msg:
		default:
			close(c.send)
			delete(h.clients, c)
			h.presenceChanged = true // 切った人の分、在室者が変わった
		}
	}
}

// PresenceUser は在室一覧の1人分（type:"presence" の users に入る）
type PresenceUser struct {
	ID       uint   `json:"id"`
	Username string `json:"username"`

	// 状況ステータス（未設定なら空なので、JSON には入らない）
	Status     string `json:"status,omitempty"`
	StatusText string `json:"statusText,omitempty"`
	StatusAt   string `json:"statusAt,omitempty"` // 今の状況になった時刻（RFC 3339 の UTC）

	// 離席中か（PC をしばらく操作していない）。同じ人がタブを複数開いているときは、全部のタブが離席中のときだけ true
	Idle bool `json:"idle,omitempty"`
}

// presentUsers は、今この部屋にいるユーザーの一覧を返す。
// 同じ人がタブを2つ開いていると接続は2つあるが、一覧には1人として入れる（map のキーをユーザー ID にして重複を消す）。
// 並びは名前順にして、人が出入りしても並びがころころ変わらないようにする
func (h *Hub) presentUsers() []PresenceUser {
	names := make(map[uint]string)
	// active: その人の接続のうち、1つでも離席中でないものがあるか（1つでも使っていれば、その人は席にいる）
	active := make(map[uint]bool)
	for c := range h.clients {
		names[c.userID] = c.username
		if !c.idle {
			active[c.userID] = true
		}
	}
	users := make([]PresenceUser, 0, len(names))
	for id, name := range names {
		u := PresenceUser{ID: id, Username: name, Idle: !active[id]}
		if st := h.statuses[id]; st.Status != "" {
			u.Status = st.Status
			u.StatusText = st.Text
			u.StatusAt = formatWireTime(st.At)
		}
		users = append(users, u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].Username < users[j].Username })
	return users
}

// broadcastPresence は、在室一覧と人数を全員に送る
func (h *Hub) broadcastPresence() {
	users := h.presentUsers()
	msg, _ := json.Marshal(WSMessage{Type: "presence", Users: users, Count: len(users)})
	h.send(msg)
}

// loadStatus は、DB からその人のこの部屋での状況を読む
func loadStatus(roomID, userID uint) UserStatus {
	var m RoomMember
	if err := db.Where("room_id = ? AND user_id = ?", roomID, userID).First(&m).Error; err != nil {
		return UserStatus{}
	}
	st := UserStatus{Status: m.Status, Text: m.StatusText}
	if m.StatusAt != nil {
		st.At = *m.StatusAt
	}
	return st
}

// handleStatus は状況を DB に保存し、在室一覧を送り直す（届いた状況は在室一覧の中で全員に届く）。
// メッセージの保存（handleChat）と同じく Hub の goroutine で行うので、
// 同じ人が2つのタブからほぼ同時に変えても、DB と statuses の中身が食い違わない
// userPresent は、その人がこの部屋に1つでも接続（タブ）を開いているか（Hub の goroutine だけが呼ぶ）
func (h *Hub) userPresent(userID uint) bool {
	for c := range h.clients {
		if c.userID == userID {
			return true
		}
	}
	return false
}

// clearStaleStatus は、状況を設定してから staleStatusAfter 以上たっていれば「未設定」に戻す（Hub の goroutine だけが呼ぶ）。
// ただし、未解決の詰まりがある人の「詰まり中」は消さない（詰まりボードと状況がずれないように。
// 詰まりが解決すれば、詰まりボードの連動で「作業中」に戻る）
func (h *Hub) clearStaleStatus(userID uint) {
	st := h.statuses[userID]
	if st.Status == "" || time.Since(st.At) < staleStatusAfter {
		return
	}
	if st.Status == "stuck" && hasOpenBlocker(h.id, userID) {
		return
	}
	res := db.Model(&RoomMember{}).
		Where("room_id = ? AND user_id = ?", h.id, userID).
		Updates(map[string]interface{}{"status": "", "status_text": "", "status_at": nil})
	if res.Error != nil {
		log.Printf("古い状況を消せませんでした: %v", res.Error)
		return
	}
	h.statuses[userID] = UserStatus{}
}

func (h *Hub) handleStatus(req StatusReq) {
	// 部屋を開いていない人の状況は覚えていないことがあるので、そのときは DB から読む
	if _, ok := h.statuses[req.UserID]; !ok {
		h.statuses[req.UserID] = loadStatus(h.id, req.UserID)
	}
	if req.OnlyIf != "" && h.statuses[req.UserID].Status != req.OnlyIf {
		return // 本人がその間に自分で状況を変えていたら、そちらを優先する
	}
	now := time.Now()
	at := now
	// 状況の種類が同じまま一行だけ書き直したときは、始まった時刻を引き継ぐ
	// （「詰まり中」のまま内容を書き足しても、詰まっている時間が0分に戻らないように）
	if prev := h.statuses[req.UserID]; prev.Status != "" && prev.Status == req.Status {
		at = prev.At
	}

	var atCol *time.Time
	if req.Status != "" {
		atCol = &at
	}
	res := db.Model(&RoomMember{}).
		Where("room_id = ? AND user_id = ?", h.id, req.UserID).
		Updates(map[string]interface{}{"status": req.Status, "status_text": req.Text, "status_at": atCol})
	if res.Error != nil {
		log.Printf("状況を保存できませんでした: %v", res.Error)
		return
	}
	if res.RowsAffected == 0 {
		return // もうメンバーではない（外された直後など）
	}

	if req.Status == "" {
		h.statuses[req.UserID] = UserStatus{}
	} else {
		h.statuses[req.UserID] = UserStatus{Status: req.Status, Text: req.Text, At: at}
	}
	h.presenceChanged = true
}

// formatWireTime はブラウザに送る時刻を、タイムゾーン付きの形式（RFC 3339。例：2026-11-24T16:03:42Z）にする。
// 表示用の文字（"2006/01/02 15:04:05" など）にここで変換すると、サーバーのタイムゾーン
// （本番のコンテナは UTC）のまま表示されてしまう。表示はブラウザ側（chat.html の formatTime）で、
// 見ている人の PC のタイムゾーンに合わせて行う
func formatWireTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// loadHistory は、部屋のメッセージを新しいほうから historyPageSize 件読み、古い順に並べて返す。
// beforeID が 0 なら最新から、0 以外ならその ID より古いものを読む（上にスクロールしたとき）。
// hasMore は、それよりさらに古いメッセージが残っているか
func loadHistory(roomID, beforeID uint) (msgs []WSMessage, hasMore bool) {
	query := db.Where("room_id = ?", roomID)
	if beforeID > 0 {
		query = query.Where("id < ?", beforeID)
	}

	// 1件多く読んで、読めたら「まだ古いものがある」とわかる（件数を数える問い合わせを別にしなくて済む）。
	// 並べ替えは created_at ではなく id で行う。id は保存した順に増えるので順番は同じで、
	// 「この ID より古いもの」という続きの読み方と、models.go の索引（room_id, id）をそのまま使える
	var rows []ChatMessage
	if err := query.Order("id desc").Limit(historyPageSize + 1).Find(&rows).Error; err != nil {
		log.Printf("履歴を読めませんでした: %v", err)
		return []WSMessage{}, false
	}

	if len(rows) > historyPageSize {
		hasMore = true
		rows = rows[:historyPageSize]
	}

	// 新しい順に読んだので、後ろから詰めて古い順にする（画面では上が古い）
	msgs = make([]WSMessage, len(rows))
	for i, m := range rows {
		msgs[len(rows)-1-i] = chatWireMessage(m)
	}
	attachReactions(msgs)
	return msgs, hasMore
}

// chatWireMessage は、DB のメッセージ1件をブラウザに送る形にする
func chatWireMessage(m ChatMessage) WSMessage {
	w := WSMessage{
		Type:      "chat",
		ID:        m.ID,
		Content:   m.Content,
		UserID:    m.UserID,
		Username:  m.Username,
		Kind:      m.Kind,
		CreatedAt: formatWireTime(m.CreatedAt),
	}
	if m.EditedAt != nil {
		w.EditedAt = formatWireTime(*m.EditedAt)
	}
	if m.Kind == "image" {
		w.Image = &ImageView{URL: imageURL(m.RoomID, m.ImageKey), Width: m.ImageWidth, Height: m.ImageHeight}
	}
	return w
}

// historyMessage は、履歴をまとめて1つのメッセージにする（1件ずつ送ると、ブラウザが1件ごとに描画して重くなる）。
// msgType は、入室したときが "history"、上にスクロールして古いものを読んだときが "olderHistory"
func historyMessage(msgType string, roomID, beforeID uint) []byte {
	msgs, hasMore := loadHistory(roomID, beforeID)
	b, _ := json.Marshal(WSMessage{Type: msgType, Messages: msgs, HasMore: hasMore})
	return b
}

// missedMessage は、再接続したブラウザに、切れていた間のメッセージ（afterID より新しいもの）を送るためのメッセージを作る。
// 古い順に historyPageSize 件まで読み、それで全部なら type:"missed" で送る（ブラウザは下に足す）。
// それより多いときは、全部を送ると重いので、最新の履歴を reset 付きで送る（ブラウザは表示を作り直す）
func missedMessage(roomID, afterID uint) []byte {
	var rows []ChatMessage
	if err := db.Where("room_id = ? AND id > ?", roomID, afterID).
		Order("id asc").Limit(historyPageSize + 1).Find(&rows).Error; err != nil {
		log.Printf("切れていた間のメッセージを読めませんでした: %v", err)
	}

	if len(rows) > historyPageSize {
		msgs, hasMore := loadHistory(roomID, 0)
		b, _ := json.Marshal(WSMessage{Type: "history", Messages: msgs, HasMore: hasMore, Reset: true})
		return b
	}

	msgs := make([]WSMessage, len(rows))
	for i, m := range rows {
		msgs[i] = chatWireMessage(m)
	}
	attachReactions(msgs)
	b, _ := json.Marshal(WSMessage{Type: "missed", Messages: msgs})
	return b
}

// handleChat はチャットメッセージをDBに保存し、全員に配信する
// （旧 handleMessage 相当の処理をルーム単位に持ち込んだもの）
func (h *Hub) handleChat(bm BroadcastMsg) {
	chatMsg := ChatMessage{Content: bm.Content, UserID: bm.UserID, Username: bm.Username, RoomID: h.id, Kind: bm.Kind}
	if bm.Image != nil {
		chatMsg.ImageKey = bm.Image.Key
		chatMsg.ImageType = bm.Image.Type
		chatMsg.ImageWidth = bm.Image.Width
		chatMsg.ImageHeight = bm.Image.Height
		chatMsg.ImageSize = bm.Image.Size
	}
	if err := db.Create(&chatMsg).Error; err != nil {
		log.Printf("メッセージを保存できませんでした: %v", err)
		if bm.Image != nil {
			removeImageFile(h.id, bm.Image.Key) // どのメッセージからも使われないファイルを残さない
		}
		return
	}

	// 送る形は、履歴と同じ関数で作る（画像の URL の作り方などを1か所にまとめるため）
	msg, _ := json.Marshal(chatWireMessage(chatMsg))
	h.send(msg)
}

// handleDelete はメッセージの所有者確認・DB削除・全員への削除通知を行う
func (h *Hub) handleDelete(req DeleteReq) {
	var chatMsg ChatMessage
	db.First(&chatMsg, req.MsgID)

	// お知らせ（Kind が "system"）は、出来事の記録なので消せない。消せるのは普通のメッセージと画像だけ
	if chatMsg.ID == 0 || chatMsg.UserID != req.UserID || chatMsg.RoomID != h.id ||
		(chatMsg.Kind != "" && chatMsg.Kind != "image") {
		return
	}

	db.Delete(&chatMsg)
	db.Where("message_id = ?", chatMsg.ID).Delete(&MessageReaction{}) // もう見えないので、リアクションも消す
	// 画像なら、ファイルも消す（行は論理削除で残るが、画像はディスクを使うので残さない）
	if chatMsg.Kind == "image" {
		removeImageFile(h.id, chatMsg.ImageKey)
	}

	msg, _ := json.Marshal(WSMessage{Type: "delete", ID: req.MsgID})
	h.send(msg)
}

// handleEdit はメッセージの本文を書き換えて、全員に知らせる。
// 保存と配信をこの goroutine で順番に行うので、削除や入室時の履歴と入れ違いになることがない
func (h *Hub) handleEdit(req EditReq) {
	// 条件をすべて UPDATE の WHERE に書く：送った本人で、この部屋の、普通のメッセージ（お知らせと画像は Kind が空でない）だけ。
	// 削除したメッセージは GORM が自動で除く。画面では自分のメッセージにしかボタンを出さないが、
	// 開発者ツールからは他の人のメッセージの ID でも送れるので、必ずここで確かめる
	now := time.Now()
	res := db.Model(&ChatMessage{}).
		Where("id = ? AND user_id = ? AND room_id = ? AND kind = ''", req.MsgID, req.UserID, h.id).
		Updates(map[string]any{"content": req.Content, "edited_at": now})
	if res.Error != nil {
		log.Printf("メッセージを編集できませんでした: %v", res.Error)
		return
	}
	if res.RowsAffected == 0 {
		return // 条件に合うメッセージがなかった
	}

	msg, _ := json.Marshal(WSMessage{Type: "edit", ID: req.MsgID, Content: req.Content, EditedAt: formatWireTime(now)})
	h.send(msg)
}

// handleTyping はタイピング状態を全員に中継する（状態は保存しない）
func (h *Hub) handleTyping(req TypingReq) {
	msg, _ := json.Marshal(WSMessage{Type: req.Kind, UserID: req.UserID, Username: req.Username})
	h.send(msg)
}

// readPump はこの接続からの読み取りだけを行う専用goroutine。
// 読んだイベントはHubのチャンネルに渡すだけで、自分ではclientsマップに触らない。
//
// ブラウザがページ遷移やタブ閉じでWebSocketを綺麗に閉じてくれれば
// ReadMessageはすぐエラーを返すが、スリープやネットワーク切断などで
// 「相手が応答しなくなった」だけの場合は何もしなければ永遠にブロックし続けてしまう。
// それを防ぐため、一定時間(pongWait)応答が無ければ強制的にタイムアウトさせる。
func (c *Client) readPump() {
	defer func() {
		c.hub.unregister <- c
		c.conn.Close()
	}()

	c.conn.SetReadLimit(maxFrameBytes)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, rawMsg, err := c.conn.ReadMessage()
		if err != nil {
			break
		}

		var incoming WSMessage
		if err := json.Unmarshal(rawMsg, &incoming); err != nil {
			continue
		}

		switch incoming.Type {
		case "chat", "edit":
			// edit は送ったメッセージの編集。本文の確認と連投の制限は、新しく送るときと同じ
			// ブラウザ側でも同じ確認をしているが、ブラウザの確認は開発者ツールで簡単に外せるので、
			// サーバーでも必ず確認する。受け付けないときは、DBへの保存も全員への配信もしない

			// 空白や改行だけのメッセージは、何も言わずに無視する
			if strings.TrimSpace(incoming.Content) == "" {
				continue
			}
			// 文字数は utf8.RuneCountInString で数える（len だと日本語1文字を3と数えてしまう）
			if utf8.RuneCountInString(incoming.Content) > maxMessageLen {
				c.notify(fmt.Sprintf("メッセージは%d文字以内にしてください", maxMessageLen))
				continue
			}
			// 連投スパム対策: 前回の送信からchatMinIntervalが経っていなければ受け付けない
			if time.Since(c.lastChatAt) < chatMinInterval {
				c.notify("送信が速すぎます。少し待ってから送ってください")
				continue
			}
			c.lastChatAt = time.Now()
			if incoming.Type == "edit" {
				c.hub.editReq <- EditReq{MsgID: incoming.ID, UserID: c.userID, Content: incoming.Content}
				continue
			}
			c.hub.broadcast <- BroadcastMsg{Content: incoming.Content, UserID: c.userID, Username: c.username}
		case "delete":
			c.hub.deleteReq <- DeleteReq{MsgID: incoming.ID, UserID: c.userID}
		case "react":
			// リアクションを付ける、または外す。決まった絵文字以外は黙って無視する（普通の画面からは送られてこない）
			if !validReaction(incoming.Emoji) {
				continue
			}
			if time.Since(c.lastReactAt) < reactionMinInterval {
				c.notify("リアクションが速すぎます。少し待ってから押してください")
				continue
			}
			c.lastReactAt = time.Now()
			c.hub.reactReq <- ReactReq{MsgID: incoming.ID, UserID: c.userID, Emoji: incoming.Emoji}
		case "typing":
			// 「入力中」は typingMinInterval に1回まで中継する。超えた分は黙って捨てる
			// （表示は stopTyping が届くまで残るので、間引いても見た目は変わらない）
			if time.Since(c.lastTypingAt) < typingMinInterval {
				continue
			}
			c.lastTypingAt = time.Now()
			c.typingShown = true
			c.hub.typingReq <- TypingReq{Kind: incoming.Type, UserID: c.userID, Username: c.username}
		case "stopTyping":
			// 表示を消すための知らせ。「入力中」を中継して、まだ消していないときだけ中継する。
			// こうすると stopTyping も typing と同じ回数までしか中継されない
			// （時間で制限すると、最後の stopTyping を捨てて「入力中」が出たままになることがある）
			if !c.typingShown {
				continue
			}
			c.typingShown = false
			c.hub.typingReq <- TypingReq{Kind: incoming.Type, UserID: c.userID, Username: c.username}
		case "loadOlder":
			// 上にスクロールしたときの「もっと古い履歴をください」。
			// 古いメッセージは配信と重ならないので、Hub の goroutine ではなくここで DB から読み、
			// 部屋全体を待たせないようにする。送るのは notify と同じく Hub に任せる
			if incoming.Before == 0 {
				continue
			}
			msg := historyMessage("olderHistory", c.hub.id, incoming.Before)
			c.hub.direct <- DirectMsg{Client: c, Msg: msg}
		case "idle", "active":
			// 離席した／戻った。同じ知らせが続いたときは Hub に渡さない（部屋全体を待たせないため）
			idle := incoming.Type == "idle"
			if idle == c.lastIdleSent {
				continue
			}
			c.lastIdleSent = idle
			c.hub.idleReq <- IdleReq{Client: c, Idle: idle}
		case "setStatus":
			// 状況の変更。チャットと同じく、ブラウザの確認は外せるので、サーバーでも中身を確かめる
			if incoming.Status != "" && !statusLabels[incoming.Status] {
				continue // 知らない値は黙って無視する（普通の画面からは送られてこない）
			}
			// 一行なので、改行は空白にしてから前後の空白を取る
			text := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(incoming.Content))
			if utf8.RuneCountInString(text) > maxStatusTextLen {
				c.notify(fmt.Sprintf("いまやっていることは%d文字以内にしてください", maxStatusTextLen))
				continue
			}
			if incoming.Status == "" {
				text = "" // 「状況なし」に戻すときは、一行も消す
			}
			if time.Since(c.lastStatusAt) < statusMinInterval {
				c.notify("状況の変更が速すぎます。少し待ってから変えてください")
				continue
			}
			c.lastStatusAt = time.Now()
			c.hub.statusReq <- StatusReq{UserID: c.userID, Status: incoming.Status, Text: text}
		}
	}
}

// notify は、この接続の本人にだけエラーなどの通知を送る（type: "error"）。
// 送るのは Hub の goroutine に任せる（DirectMsg の説明を参照）
func (c *Client) notify(text string) {
	msg, _ := json.Marshal(WSMessage{Type: "error", Content: text})
	c.hub.direct <- DirectMsg{Client: c, Msg: msg}
}

// writePump はこの接続への書き込みだけを行う専用goroutine。
// gorilla/websocketは同じコネクションへの同時書き込みを許さないため、
// 「書き込みを行うのは必ずこのgoroutineだけ」というルールにして競合を防ぐ。
//
// 定期的にping（pingPeriodおき）を送ることで、readPump側のReadDeadlineを
// 相手が生きている限り延長し続けてもらう。相手が応答しなくなればpongが
// 返らなくなり、readPump側がpongWait経過後にタイムアウトしてunregisterされる。
func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()

	for {
		select {
		case msg, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				// c.sendがcloseされた（Hubがunregister処理した）
				// クライアントに正常クローズを伝えて終了する
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				log.Printf("write error: %v", err)
				return
			}

		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
