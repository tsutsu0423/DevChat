package main

// GitHub 連携。
// 部屋ごとに Webhook の URL と合言葉（シークレット）を作り、作成者がそれを GitHub のリポジトリの設定に貼る。
// すると GitHub が、push、プルリクエスト、CI（GitHub Actions）の結果が出るたびに、その URL へ通知を POST してくる。
//
// 届いたときの流れ（webhookHandler → githubWorker）
//   1. URL の token で部屋を探し、X-Hub-Signature-256 の署名を確かめる（偽の通知を弾く）
//   2. 中身を待ち行列（githubQueue）に入れて、すぐ 202 を返す
//      （GitHub は10秒ほどしか待たない。DB の保存などを待たせると、失敗扱いになることがある）
//   3. 裏の goroutine（githubWorker）が1件ずつ取り出し、中身を読んで DB に保存し、部屋の Hub に Publish する
//      （DB の保存は Hub の goroutine の外で行うので、通知が続いてもチャットが遅くならない）

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm/clause"
)

const (
	// maxWebhookBody: 受け取る通知の最大サイズ。push の通知はコミットが多いと大きくなるが、ふつうは数十 KB
	maxWebhookBody = 5 << 20 // 5MB
	// githubQueueSize: 待ち行列に溜められる件数。いっぱいなら 503 を返す（GitHub の画面から送り直せる）
	githubQueueSize = 100
	// githubEventsShown: 入室したときに送る件数（新しい順）
	githubEventsShown = 30
	// maxGitHubTitleLen: 一覧に出す題名（コミットの一行目など）の最大文字数
	maxGitHubTitleLen = 100
	// githubNoticeName: チャットのお知らせの送り主の名前（お知らせは名前を出さないが、DB には残る）
	githubNoticeName = "GitHub"

	// 詳しい内容（GitHubDetail）が大きくなりすぎないようにする上限
	maxDetailCommits    = 20   // push の中のコミットの数
	maxDetailFiles      = 30   // 1コミットあたりのファイルの数
	maxDetailMessageLen = 1000 // コミットのメッセージの文字数
	maxDetailBodyLen    = 3000 // PR の説明文の文字数
)

// GitHubDetail は、行を開いたときに出す詳しい内容。種類ごとに使う欄が違う（使わない欄は JSON に出さない）
type GitHubDetail struct {
	// push
	Commits     []CommitDetail `json:"commits,omitempty"`
	MoreCommits int            `json:"moreCommits,omitempty"` // 上限を超えて省いたコミットの数

	// プルリクエスト
	Body         string `json:"body,omitempty"` // 説明文（Markdown は整形せず、そのまま出す）
	Base         string `json:"base,omitempty"` // マージ先のブランチ
	Additions    int    `json:"additions,omitempty"`
	Deletions    int    `json:"deletions,omitempty"`
	ChangedFiles int    `json:"changedFiles,omitempty"`
	CommitCount  int    `json:"commitCount,omitempty"`

	// CI
	RunNumber   int    `json:"runNumber,omitempty"`
	Event       string `json:"event,omitempty"`       // 実行のきっかけ（"push"、"pull_request" など）
	DurationSec int    `json:"durationSec,omitempty"` // かかった時間（秒）
	HeadCommit  string `json:"headCommit,omitempty"`  // 対象のコミットのメッセージ（一行目）
	HeadSHA     string `json:"headSha,omitempty"`     // 対象のコミットの短い ID
}

// CommitDetail は、push の中のコミット1件
type CommitDetail struct {
	SHA       string       `json:"sha"` // 短い ID（7文字）
	Message   string       `json:"message"`
	Author    string       `json:"author"`
	URL       string       `json:"url"`
	Files     []FileChange `json:"files,omitempty"`
	MoreFiles int          `json:"moreFiles,omitempty"` // 上限を超えて省いたファイルの数
}

// FileChange は、コミットで変わったファイル1つ
type FileChange struct {
	Path   string `json:"path"`
	Status string `json:"status"` // "added"（追加）、"modified"（変更）、"removed"（削除）
}

// truncateRunes は、s を max 文字までにする（超えたら最後を「…」にする）
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}

// shortSHA は、コミットの ID を、GitHub の画面と同じ7文字にする
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// detailJSON は、詳しい内容を DB に保存する JSON の文字列にする
func detailJSON(d GitHubDetail) string {
	b, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(b)
}

// githubJob は、待ち行列で運ぶ「届いた通知1件」
type githubJob struct {
	RoomID     uint
	EventType  string // X-GitHub-Event（"push"、"pull_request"、"workflow_run"、"ping" など）
	DeliveryID string // X-GitHub-Delivery
	Payload    []byte // 通知の中身（JSON）
}

// githubQueue は、webhookHandler（受け取る側）と githubWorker（処理する側）をつなぐ待ち行列。
// バッファ付きのチャネルなので、処理が追いつかない間も githubQueueSize 件までは受け取って溜めておける
var githubQueue = make(chan githubJob, githubQueueSize)

// GitHubEventView は、ブラウザに送る通知1件の形
type GitHubEventView struct {
	ID        uint   `json:"id"`
	Kind      string `json:"kind"`
	State     string `json:"state,omitempty"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch,omitempty"`
	Actor     string `json:"actor,omitempty"`
	Title     string `json:"title"`
	Number    int    `json:"number,omitempty"`
	Count     int    `json:"count,omitempty"`
	URL       string `json:"url,omitempty"`
	CreatedAt string `json:"createdAt"`
}

func (e GitHubEvent) view() GitHubEventView {
	return GitHubEventView{
		ID: e.ID, Kind: e.Kind, State: e.State, Repo: e.Repo, Branch: e.Branch, Actor: e.Actor,
		Title: e.Title, Number: e.Number, Count: e.Count, URL: e.URL, CreatedAt: formatWireTime(e.CreatedAt),
	}
}

// ---- 署名の検証（DB を使わないので、github_test.go で確かめている） ----

// verifyGitHubSignature は、通知が本当に GitHub（合言葉を知っている相手）から来たかを確かめる。
// GitHub は、中身（body）を合言葉で HMAC-SHA256 にかけた値を "sha256=<16進数>" の形で
// X-Hub-Signature-256 に入れてくる。こちらでも同じ計算をして、一致すれば本物
func verifyGitHubSignature(secret string, body []byte, header string) bool {
	const prefix = "sha256="
	if secret == "" || !strings.HasPrefix(header, prefix) {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	// hmac.Equal は、比べるのにかかる時間が「どこまで一致していたか」で変わらない比べ方。
	// == で1文字ずつ比べると、返事の速さから正しい署名を少しずつ当てられてしまうおそれがある
	return hmac.Equal(got, mac.Sum(nil))
}

// payloadJSON は、通知の中身から JSON を取り出す。
// GitHub の Webhook は Content type を選べて、"application/json" なら中身がそのまま JSON、
// 初期値の "application/x-www-form-urlencoded" なら payload=<JSON> というフォームの形で届く。
// 設定で選び間違えても動くよう、どちらも受け付ける（署名は、どちらの形でも届いた中身全体にかかっている）
func payloadJSON(contentType string, body []byte) ([]byte, error) {
	if strings.HasPrefix(contentType, "application/x-www-form-urlencoded") {
		values, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		p := values.Get("payload")
		if p == "" {
			return nil, errors.New("payload がありません")
		}
		return []byte(p), nil
	}
	return body, nil
}

// ---- 通知の読み取り（DB を使わないので、github_test.go で確かめている） ----

type ghRepo struct {
	FullName string `json:"full_name"`
}

type ghUser struct {
	Login string `json:"login"`
}

type pushPayload struct {
	Ref     string `json:"ref"`
	Deleted bool   `json:"deleted"` // ブランチを消したときの push
	Compare string `json:"compare"` // 前後の違いを見るページの URL
	Commits []struct {
		ID       string   `json:"id"`
		Message  string   `json:"message"`
		URL      string   `json:"url"`
		Added    []string `json:"added"`
		Removed  []string `json:"removed"`
		Modified []string `json:"modified"`
		Author   struct {
			Name     string `json:"name"`
			Username string `json:"username"`
		} `json:"author"`
	} `json:"commits"`
	HeadCommit *struct {
		Message string `json:"message"`
	} `json:"head_commit"`
	Repository ghRepo `json:"repository"`
	Sender     ghUser `json:"sender"`
}

type pullRequestPayload struct {
	Action      string `json:"action"`
	PullRequest struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Merged  bool   `json:"merged"`
		Body    string `json:"body"`
		Head    struct {
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Additions    int `json:"additions"`
		Deletions    int `json:"deletions"`
		ChangedFiles int `json:"changed_files"`
		Commits      int `json:"commits"`
	} `json:"pull_request"`
	Repository ghRepo `json:"repository"`
	Sender     ghUser `json:"sender"`
}

type workflowRunPayload struct {
	Action      string `json:"action"`
	WorkflowRun struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"` // "success"、"failure"、"cancelled"、"timed_out" など
		HTMLURL    string `json:"html_url"`
		HeadBranch string `json:"head_branch"`
		HeadSHA    string `json:"head_sha"`
		Actor      ghUser `json:"actor"`
		RunNumber  int    `json:"run_number"`
		Event      string `json:"event"`
		StartedAt  string `json:"run_started_at"` // RFC 3339
		UpdatedAt  string `json:"updated_at"`     // 終わったときの通知では、終わった時刻
		HeadCommit *struct {
			Message string `json:"message"`
		} `json:"head_commit"`
	} `json:"workflow_run"`
	Repository ghRepo `json:"repository"`
}

type pingPayload struct {
	Repository *ghRepo `json:"repository"` // リポジトリの Webhook なら入っている
}

// firstLine は、コミットのメッセージなどの一行目を、maxGitHubTitleLen 文字までにして返す
func firstLine(s string) string {
	line := strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	return truncateRunes(line, maxGitHubTitleLen)
}

// pushDetail は、push の詳しい内容（コミットごとのメッセージと、変わったファイル）を作る
func pushDetail(p pushPayload) GitHubDetail {
	var d GitHubDetail
	for i, c := range p.Commits {
		if i >= maxDetailCommits {
			d.MoreCommits = len(p.Commits) - maxDetailCommits
			break
		}
		author := c.Author.Username // GitHub のユーザー名がわかればそれを、なければ Git に書いた名前を出す
		if author == "" {
			author = c.Author.Name
		}
		cd := CommitDetail{
			SHA: shortSHA(c.ID), Message: truncateRunes(strings.TrimSpace(c.Message), maxDetailMessageLen),
			Author: author, URL: c.URL,
		}
		// 追加、変更、削除の順に並べ、上限を超えた分は数だけ残す
		groups := []struct {
			status string
			paths  []string
		}{{"added", c.Added}, {"modified", c.Modified}, {"removed", c.Removed}}
		for _, g := range groups {
			for _, path := range g.paths {
				if len(cd.Files) >= maxDetailFiles {
					cd.MoreFiles++
					continue
				}
				cd.Files = append(cd.Files, FileChange{Path: path, Status: g.status})
			}
		}
		d.Commits = append(d.Commits, cd)
	}
	return d
}

// durationSeconds は、RFC 3339 の2つの時刻の差を秒で返す（読めなければ 0）
func durationSeconds(start, end string) int {
	s, err1 := time.Parse(time.RFC3339, start)
	e, err2 := time.Parse(time.RFC3339, end)
	if err1 != nil || err2 != nil || e.Before(s) {
		return 0
	}
	return int(e.Sub(s).Seconds())
}

// parseGitHubEvent は、通知の中身を読んで、一覧に出す1件（ev）と、チャットに流すお知らせ（notice）を作る。
// 一覧に出さない通知（PR の更新、CI の開始など）は ev が nil、お知らせを流さないものは notice が空
func parseGitHubEvent(eventType string, payload []byte) (ev *GitHubEvent, notice string, err error) {
	switch eventType {
	case "ping":
		// Webhook を作った直後に GitHub が送ってくる確認の通知。つながったことをチャットで知らせる
		var p pingPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, "", err
		}
		if p.Repository != nil && p.Repository.FullName != "" {
			return nil, fmt.Sprintf("GitHub：%s と連携しました", p.Repository.FullName), nil
		}
		return nil, "GitHub と連携しました", nil

	case "push":
		var p pushPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, "", err
		}
		// ブランチ以外（タグ）、ブランチの削除、コミットのない push（ブランチを作っただけ）は出さない
		if !strings.HasPrefix(p.Ref, "refs/heads/") || p.Deleted || len(p.Commits) == 0 {
			return nil, "", nil
		}
		title := ""
		if p.HeadCommit != nil {
			title = firstLine(p.HeadCommit.Message)
		}
		return &GitHubEvent{
			Kind: "push", Repo: p.Repository.FullName, Branch: strings.TrimPrefix(p.Ref, "refs/heads/"),
			Actor: p.Sender.Login, Title: title, Count: len(p.Commits), URL: p.Compare,
			Detail: detailJSON(pushDetail(p)),
		}, "", nil // push は数が多いので、チャットには流さない

	case "pull_request":
		var p pullRequestPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, "", err
		}
		state := ""
		switch p.Action {
		case "opened", "reopened":
			state = p.Action
		case "closed":
			state = "closed"
			if p.PullRequest.Merged {
				state = "merged"
			}
		default:
			return nil, "", nil // 更新（synchronize）、ラベル付けなどは出さない
		}
		pr := p.PullRequest
		ev := &GitHubEvent{
			Kind: "pr", State: state, Repo: p.Repository.FullName, Branch: pr.Head.Ref,
			Actor: p.Sender.Login, Title: firstLine(pr.Title), Number: pr.Number, URL: pr.HTMLURL,
			Detail: detailJSON(GitHubDetail{
				Body: truncateRunes(strings.TrimSpace(pr.Body), maxDetailBodyLen), Base: pr.Base.Ref,
				Additions: pr.Additions, Deletions: pr.Deletions, ChangedFiles: pr.ChangedFiles, CommitCount: pr.Commits,
			}),
		}
		switch state {
		case "opened":
			notice = fmt.Sprintf("GitHub：%s さんがプルリクエスト #%d「%s」を作成しました", p.Sender.Login, pr.Number, ev.Title)
		case "merged":
			notice = fmt.Sprintf("GitHub：プルリクエスト #%d「%s」がマージされました", pr.Number, ev.Title)
		}
		return ev, notice, nil

	case "workflow_run":
		var p workflowRunPayload
		if err := json.Unmarshal(payload, &p); err != nil {
			return nil, "", err
		}
		if p.Action != "completed" {
			return nil, "", nil // 始まった（requested）、動いている（in_progress）は出さない。終わったときだけ
		}
		run := p.WorkflowRun
		headCommit := ""
		if run.HeadCommit != nil {
			headCommit = firstLine(run.HeadCommit.Message)
		}
		ev := &GitHubEvent{
			Kind: "ci", State: run.Conclusion, Repo: p.Repository.FullName, Branch: run.HeadBranch,
			Actor: run.Actor.Login, Title: firstLine(run.Name), URL: run.HTMLURL,
			Detail: detailJSON(GitHubDetail{
				RunNumber: run.RunNumber, Event: run.Event, DurationSec: durationSeconds(run.StartedAt, run.UpdatedAt),
				HeadCommit: headCommit, HeadSHA: shortSHA(run.HeadSHA),
			}),
		}
		if run.Conclusion == "failure" || run.Conclusion == "timed_out" {
			notice = fmt.Sprintf("GitHub：CI「%s」が失敗しました（%s ブランチ）", ev.Title, run.HeadBranch)
		}
		return ev, notice, nil
	}
	return nil, "", nil // ほかの種類の通知は使わない
}

// ---- 裏で通知を処理する goroutine ----

// githubWorker は、待ち行列から通知を1件ずつ取り出して処理する（main で1つだけ動かす）。
// 1つにしているのは、同じ部屋の通知が届いた順に並ぶようにするため。数人のチームなら1つで十分に間に合う
func githubWorker() {
	for job := range githubQueue {
		handleGitHubJob(job)
	}
}

func handleGitHubJob(job githubJob) {
	ev, notice, err := parseGitHubEvent(job.EventType, job.Payload)
	if err != nil {
		log.Printf("GitHub の通知を読めませんでした（%s, %s）: %v", job.EventType, job.DeliveryID, err)
		return
	}
	if ev == nil && notice == "" {
		return
	}

	// 待ち行列にいる間に、部屋が削除されたかもしれない
	var room Room
	if err := db.Select("id").First(&room, job.RoomID).Error; err != nil {
		return
	}
	h := getOrCreateHub(room.ID)

	if ev != nil {
		ev.RoomID = room.ID
		ev.DeliveryID = job.DeliveryID
		// ON CONFLICT DO NOTHING：同じ DeliveryID がもう保存されていれば（GitHub の画面から送り直したとき）、何もしない
		res := db.Clauses(clause.OnConflict{DoNothing: true}).Create(ev)
		if res.Error != nil {
			log.Printf("GitHub の通知を保存できませんでした: %v", res.Error)
			return
		}
		if res.RowsAffected == 0 {
			return // 二重に届いた通知。お知らせも流さない
		}
		v := ev.view()
		msg, _ := json.Marshal(WSMessage{Type: "githubEvent", GitHubEvent: &v})
		h.Publish(msg)
	}
	if notice != "" {
		h.SendSystem(0, githubNoticeName, notice) // ユーザー ID 0：人ではなく GitHub からのお知らせ
	}
}

// githubEventsMessage は、部屋の新しい通知 githubEventsShown 件を送るメッセージを作る（入室したとき）
func githubEventsMessage(roomID uint) []byte {
	var rows []GitHubEvent
	if err := db.Where("room_id = ?", roomID).Order("id desc").Limit(githubEventsShown).Find(&rows).Error; err != nil {
		log.Printf("GitHub の通知を読めませんでした: %v", err)
	}
	views := make([]GitHubEventView, len(rows))
	for i, e := range rows {
		views[i] = e.view()
	}
	msg, _ := json.Marshal(WSMessage{Type: "githubEvents", GitHubEvents: views})
	return msg
}

// randomHex は、推測されない n バイトのランダムな値を16進数の文字列にする
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ---- HTTP ----

// registerGitHubWebhook は、GitHub から通知を受け取る URL を登録する。
// GitHub はログインしていないので、authRequired の外（r）に置く。本物かどうかは署名で確かめる
func registerGitHubWebhook(r *gin.Engine) {
	r.POST("/webhooks/github/:token", func(c *gin.Context) {
		var room Room
		if err := db.Where("webhook_token = ?", c.Param("token")).First(&room).Error; err != nil {
			c.String(http.StatusNotFound, "not found")
			return
		}

		// 大きすぎる通知で、メモリを使い切らされないようにする
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxWebhookBody))
		if err != nil {
			c.String(http.StatusRequestEntityTooLarge, "too large")
			return
		}
		if !verifyGitHubSignature(room.WebhookSecret, body, c.GetHeader("X-Hub-Signature-256")) {
			c.String(http.StatusUnauthorized, "invalid signature")
			return
		}
		deliveryID := c.GetHeader("X-GitHub-Delivery")
		if deliveryID == "" {
			c.String(http.StatusBadRequest, "missing delivery id")
			return
		}
		payload, err := payloadJSON(c.ContentType(), body)
		if err != nil {
			c.String(http.StatusBadRequest, "invalid payload")
			return
		}

		// 待ち行列に入れて、すぐ返事をする（処理は githubWorker が行う）。
		// select の default：待ち行列がいっぱいなら、待たずに 503 を返す。
		// GitHub は失敗した通知を自動では送り直さないが、Webhook の画面の Recent Deliveries から手で送り直せる
		select {
		case githubQueue <- githubJob{RoomID: room.ID, EventType: c.GetHeader("X-GitHub-Event"), DeliveryID: deliveryID, Payload: payload}:
			c.String(http.StatusAccepted, "accepted")
		default:
			log.Printf("GitHub の通知の待ち行列がいっぱいです（部屋 %d）", room.ID)
			c.String(http.StatusServiceUnavailable, "busy")
		}
	})
}

// githubSettings は、作成者に見せる連携の設定（URL の token と合言葉）
type githubSettings struct {
	Connected bool   `json:"connected"`
	Token     string `json:"token,omitempty"`
	Secret    string `json:"secret,omitempty"`
}

func settingsOf(room Room) githubSettings {
	if room.WebhookToken == nil {
		return githubSettings{}
	}
	return githubSettings{Connected: true, Token: *room.WebhookToken, Secret: room.WebhookSecret}
}

// registerGitHubRoutes は、連携の設定の API を登録する（作成者だけ。合言葉は作成者にしか見せない）
func registerGitHubRoutes(r *gin.RouterGroup) {
	// ownerRoom は、部屋のメンバーで、しかも作成者かを確かめる
	ownerRoom := func(c *gin.Context) (Room, bool) {
		room, userID, ok := roomForMember(c)
		if !ok {
			return room, false
		}
		if room.CreatedBy != userID {
			c.JSON(http.StatusForbidden, gin.H{"error": "GitHub 連携の設定は、部屋の作成者だけが見られます"})
			return room, false
		}
		return room, true
	}

	// 通知1件の詳しい内容を返す（メンバーなら誰でも。行を開いたときにブラウザが読む）。
	// 返事は {"detail": {...}}。詳しい内容がない通知（この機能より前に届いたもの）は {"detail": null}
	r.GET("/rooms/:id/github/events/:eid", func(c *gin.Context) {
		room, _, ok := roomForMember(c)
		if !ok {
			return
		}
		eid, err := strconv.ParseUint(c.Param("eid"), 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "不正な ID です"})
			return
		}
		var ev GitHubEvent
		// 別の部屋の通知を、この部屋の URL から読めないよう、部屋 ID も条件に入れる
		if err := db.Select("detail").Where("id = ? AND room_id = ?", eid, room.ID).First(&ev).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "この通知は見つかりません"})
			return
		}
		var detail json.RawMessage // 保存してある JSON を、作り直さずにそのまま返す
		if ev.Detail != "" {
			detail = json.RawMessage(ev.Detail)
		}
		c.JSON(http.StatusOK, gin.H{"detail": detail})
	})

	// 今の設定を返す
	r.GET("/rooms/:id/github", func(c *gin.Context) {
		room, ok := ownerRoom(c)
		if !ok {
			return
		}
		c.JSON(http.StatusOK, settingsOf(room))
	})

	// 連携する（URL の token と合言葉を作る）。もう連携していれば、今のものをそのまま返す
	r.POST("/rooms/:id/github", func(c *gin.Context) {
		room, ok := ownerRoom(c)
		if !ok {
			return
		}
		if room.WebhookToken == nil {
			token, err1 := randomHex(16)
			secret, err2 := randomHex(32)
			if err1 != nil || err2 != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "設定を作れませんでした"})
				return
			}
			if err := db.Model(&Room{}).Where("id = ?", room.ID).
				Updates(map[string]interface{}{"webhook_token": token, "webhook_secret": secret}).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "保存できませんでした"})
				return
			}
			room.WebhookToken = &token
			room.WebhookSecret = secret
		}
		c.JSON(http.StatusOK, settingsOf(room))
	})

	// 連携を解除する。URL と合言葉を消すので、GitHub から届いても 404 になる（これまでの一覧は残す）
	r.DELETE("/rooms/:id/github", func(c *gin.Context) {
		room, ok := ownerRoom(c)
		if !ok {
			return
		}
		if err := db.Model(&Room{}).Where("id = ?", room.ID).
			Updates(map[string]interface{}{"webhook_token": nil, "webhook_secret": ""}).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存できませんでした"})
			return
		}
		c.JSON(http.StatusOK, githubSettings{})
	})
}
