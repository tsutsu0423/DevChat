package main

import (
	"log"
	"os"
	"time"

	"github.com/joho/godotenv"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

var db *gorm.DB

// Userはユーザー情報を保持するstructで、DBのテーブルに対応している
type User struct {
	gorm.Model            // ID, CreatedAt, UpdatedAt, DeletedAtを自動で追加
	Username string `gorm:"unique"` // unique制約でユーザー名の重複を防ぐ
	Password string
}

// Roomはチャットグループ（部屋）を保持するstruct
type Room struct {
	gorm.Model
	// 部屋名。招待制で他の人の部屋は見えないので、同じ名前の部屋があってもよい
	// （重複禁止にすると、見えない他人の部屋と同じ名前で作れず、困るうえに名前があることもわかってしまう）
	Name      string
	CreatedBy uint   // 作成したユーザーのID
	// 締切（ハッカソンの提出時刻など）。未設定なら nil（DB では NULL）。
	// ポインタにするのは「未設定」と「0001年1月1日」を区別するため（time.Time のゼロ値は日時として有効なので）
	Deadline *time.Time

	// GitHub 連携（github.go）。作成者が「連携する」を押したときに作る。空なら未連携。
	// WebhookToken：Webhook の URL（/webhooks/github/<token>）に入れる、推測されない文字列。どの部屋への通知かを表す。
	// WebhookSecret：GitHub と DevChat だけが知る合言葉。届いた通知の署名を確かめるのに使う
	// （署名を計算するには元の文字列が要るので、パスワードと違ってハッシュにはできない）
	WebhookToken  *string `gorm:"uniqueIndex"` // ポインタ：未連携の部屋は NULL にして、一意の制約に引っかからないようにする
	WebhookSecret string
}

// GitHubEvent は、GitHub から届いた通知（push、プルリクエスト、CI の結果）1件
type GitHubEvent struct {
	ID     uint   `gorm:"primaryKey"`
	RoomID uint   `gorm:"index;not null"`
	// DeliveryID：GitHub が通知ごとに付ける ID（X-GitHub-Delivery）。GitHub の画面から同じ通知を
	// 送り直したときに、二重に保存しないよう一意にする
	DeliveryID string `gorm:"uniqueIndex;not null"`
	Kind       string `gorm:"not null"` // "push"、"pr"、"ci"
	State      string // push は空。PR は "opened" / "merged" / "closed" / "reopened"。CI は "success" / "failure" など
	Repo       string // "owner/name"
	Branch     string
	Actor      string // 操作した人の GitHub のユーザー名
	Title      string // コミットの一行目、PR の題名、ワークフローの名前
	Number     int    // PR の番号（push と CI は 0）
	Count      int    // push のコミット数（ほかは 0）
	URL        string // GitHub の該当ページ
	// Detail：行を開いたときに出す詳しい内容（github.go の GitHubDetail を JSON にした文字列）。
	// push はコミットやファイルが多いと大きくなるので、一覧には含めず、開いたときにだけ読む
	Detail    string
	CreatedAt time.Time
}

// TableName は、表の名前を決める（GORM はこの関数があればその名前を使う）。
// 何もしないと、GORM は大文字の区切りごとに _ を入れて "git_hub_events" にしてしまうので、わかりやすい名前にする
func (GitHubEvent) TableName() string {
	return "github_events"
}

// RoomMember は「誰がどの部屋のメンバーか」を表す（1行 = 1人の1部屋分）。
// 部屋の一覧に出す、入室できる、の判定はこの表で行う。作成者も作成時にメンバーとして入る。
// 同じ人を同じ部屋に2回入れないよう、(room_id, user_id) の組み合わせを一意にする。
// gorm.Model を使わず DeletedAt を持たせないのは、外したメンバーを本当に消して、
// あとでもう一度招待したときに一意の制約にぶつからないようにするため
type RoomMember struct {
	ID        uint `gorm:"primaryKey"`
	RoomID    uint `gorm:"uniqueIndex:idx_room_members_room_user;not null"`
	UserID    uint `gorm:"uniqueIndex:idx_room_members_room_user;index;not null"` // index：「自分が入っている部屋」を探すときに使う
	CreatedAt time.Time

	// 状況ステータス。部屋ごとに持つ（同じ人でも、プロジェクトAでは作業中、Bでは休憩、ということがあるため）。
	// 部屋を閉じても残るので、不在の人の「仮眠中」なども他のメンバーから見える
	Status     string     `gorm:"not null;default:''"` // working / stuck / break / sleep。空なら未設定（hub.go の statusLabels）
	StatusText string     `gorm:"not null;default:''"` // いまやっていることの一行
	StatusAt   *time.Time // 今の状況になった時刻（「詰まり中 25分」のように、どのくらい続いているかを出すため）。未設定なら nil
}

// ChatMessageはチャットのメッセージを保持するstruct
type ChatMessage struct {
	gorm.Model
	Content  string
	UserID   uint   // 誰が送ったか（Userのidを保存する）
	Username string // 誰が送ったか（表示用のユーザー名）
	RoomID   uint   // どの部屋のメッセージか
	// メッセージの種類。空なら普通のメッセージ、"system" なら詰まりの登録や解決などのお知らせ
	// （送った人の名前は UserID と Username に入れるが、吹き出しではなくお知らせの見た目で出し、削除はできない）。
	// "image" なら画像（Content は空で、下の Image〜 に画像の情報が入る。images.go）
	Kind string `gorm:"not null;default:''"`
	// 最後に編集した時刻。編集していなければ nil（DB では NULL）。画面の「編集済み」に使う。
	// 前の文は残さず、Content を上書きする（間違えて貼ったパスワードなどを、編集で消せるように）
	EditedAt *time.Time

	// 画像（Kind が "image" のときだけ使う。ほかのメッセージでは空や 0）。
	// 今までの行にも列が足されるので、Kind と同じく既定値を入れて NULL にならないようにする
	ImageKey    string `gorm:"not null;default:'';index"` // ファイルの名前（uploads/<部屋ID>/<ImageKey>）。index：画像を読むときにこれで探すため
	ImageType   string `gorm:"not null;default:''"`       // "image/png" など
	ImageWidth  int    `gorm:"not null;default:0"`        // 表示したときの幅と高さ（ブラウザが読み込む前に場所を空けておくため）
	ImageHeight int    `gorm:"not null;default:0"`
	ImageSize   int64  `gorm:"not null;default:0"` // ファイルの大きさ（部屋ごとの合計の上限を確かめるため）
}

// Blocker は詰まりボードの1件（「〇〇で詰まっています」）。解決すると ResolvedAt に時刻が入り、ボードの「解決済み」に移る。
// gorm.Model を使わない（論理削除しない）のは、削除したら本当に消してよいものだから
type Blocker struct {
	ID         uint       `gorm:"primaryKey"`
	RoomID     uint       `gorm:"index;not null"` // index：部屋を開くたびに、その部屋の詰まりを読むため
	UserID     uint       `gorm:"not null"`       // 詰まっている人（登録した人）。解決できるのはこの人だけ
	Title      string     `gorm:"not null"`       // 何に詰まっているかの一行
	HelperID   *uint      // 「見ます」と手を挙げた人。まだ誰もいなければ nil
	ResolvedAt *time.Time // 解決した時刻。未解決なら nil
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// initDB は DB に接続して、表を作ったり直したりする（main の最初で呼ぶ）。
// 以前は init()（プログラムの開始時に必ず自動で動く関数）だったが、それだと go test でも DB につなごうとして、
// DB がない環境ではテストが動かない。署名の検証など DB の要らないテストのために、普通の関数にした
func initDB() {
	godotenv.Load() // .envファイルを読み込む

	dsn := os.Getenv("DSN") // .envに書いたDB接続情報を取得
	var err error
	db, err = gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	// structの定義に合わせてDBテーブルを自動作成・更新
	db.AutoMigrate(&User{}, &Room{}, &ChatMessage{}, &RoomMember{}, &Blocker{}, &GitHubEvent{}, &MessageReaction{})

	// 以前は部屋名を重複禁止にしていた。上の struct から unique を外しても、
	// AutoMigrate は DB に残っている制約を消すとは限らないので、ここで消す。
	// IF EXISTS なので、もう消えていれば何もしない
	if err := db.Exec("ALTER TABLE rooms DROP CONSTRAINT IF EXISTS uni_rooms_name").Error; err != nil {
		log.Printf("部屋名の重複禁止を外せませんでした: %v", err)
	}

	// 招待制にする前に作られた部屋は、メンバーの表に誰も入っていない。
	// そのままだと作成者も入れなくなるので、作成者をメンバーとして入れておく。
	// ON CONFLICT DO NOTHING：すでに入っていれば何もしない（2回目以降の起動では何も起きない）
	if err := db.Exec(`INSERT INTO room_members (room_id, user_id, created_at)
		SELECT id, created_by, NOW() FROM rooms WHERE deleted_at IS NULL
		ON CONFLICT DO NOTHING`).Error; err != nil {
		log.Printf("作成者をメンバーに入れられませんでした: %v", err)
	}

	// 履歴は「この部屋の、ID が○○より小さいメッセージを新しい順に50件」という形で読む（hub.go の loadHistory）。
	// その検索を速くするため、「部屋ID＋ID」の順に並べた索引（インデックス）を作る。
	// 索引がないと、メッセージが増えるほど表の全行を調べることになり遅くなる。
	// IF NOT EXISTS なので、2回目以降の起動では何もしない
	if err := db.Exec("CREATE INDEX IF NOT EXISTS idx_chat_messages_room_id_id ON chat_messages (room_id, id)").Error; err != nil {
		log.Printf("インデックスを作れませんでした: %v", err)
	}
}

// isMember は、そのユーザーがその部屋のメンバーかどうかを返す
func isMember(roomID, userID uint) bool {
	var count int64
	db.Model(&RoomMember{}).Where("room_id = ? AND user_id = ?", roomID, userID).Count(&count)
	return count > 0
}
