package main

// GitHub 連携のうち、DB を使わない部分（署名の検証と、通知の読み取り）のテスト。
// 実行するには、このフォルダで `go test ./...` と打つ（-v を付けると、1つずつ結果が出る）。
// GitHub からはローカルの PC に通知が届かないので、ここで本物と同じ形の中身を作って確かめる

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// sign は、GitHub と同じ方法で署名を作る（テストの中で「本物の通知」を作るため）
func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyGitHubSignature(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"zen":"Keep it logically awesome."}`)
	good := sign(secret, body)

	// 表（テーブル）の形で、条件と期待する結果を並べる（Go のテストでよく使う書き方）
	tests := []struct {
		name   string
		secret string
		body   []byte
		header string
		want   bool
	}{
		{"正しい署名", secret, body, good, true},
		{"合言葉が違う", "other-secret", body, good, false},
		{"中身が書き換えられている", secret, []byte(`{"zen":"changed"}`), good, false},
		{"署名がない", secret, body, "", false},
		{"sha256= が付いていない", secret, body, strings.TrimPrefix(good, "sha256="), false},
		{"16進数でない", secret, body, "sha256=zzzz", false},
		{"合言葉が空（未連携）", "", body, sign("", body), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := verifyGitHubSignature(tt.secret, tt.body, tt.header); got != tt.want {
				t.Errorf("verifyGitHubSignature() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPayloadJSON(t *testing.T) {
	jsonBody := []byte(`{"a":1}`)

	got, err := payloadJSON("application/json", jsonBody)
	if err != nil || string(got) != `{"a":1}` {
		t.Errorf("JSON のとき: got %q, err %v", got, err)
	}

	// Content type を form のままにしたとき：payload=<JSON> の形で届く
	form := []byte("payload=" + url.QueryEscape(`{"a":1}`))
	got, err = payloadJSON("application/x-www-form-urlencoded", form)
	if err != nil || string(got) != `{"a":1}` {
		t.Errorf("form のとき: got %q, err %v", got, err)
	}

	if _, err := payloadJSON("application/x-www-form-urlencoded", []byte("other=1")); err == nil {
		t.Error("payload がない form は、エラーになるはず")
	}
}

func TestParsePush(t *testing.T) {
	payload := []byte(`{
		"ref": "refs/heads/main",
		"deleted": false,
		"compare": "https://github.com/o/r/compare/a...b",
		"commits": [{"message": "一つ目"}, {"message": "ログイン画面を直す\n\n詳しい説明"}],
		"head_commit": {"message": "ログイン画面を直す\n\n詳しい説明"},
		"repository": {"full_name": "o/r"},
		"sender": {"login": "tsutsu"}
	}`)
	ev, notice, err := parseGitHubEvent("push", payload)
	if err != nil || ev == nil {
		t.Fatalf("ev = %v, err = %v", ev, err)
	}
	if ev.Kind != "push" || ev.Branch != "main" || ev.Count != 2 || ev.Title != "ログイン画面を直す" || ev.Repo != "o/r" || ev.Actor != "tsutsu" {
		t.Errorf("読み取りが違う: %+v", ev)
	}
	if notice != "" {
		t.Errorf("push はチャットに流さないはず: %q", notice)
	}
}

// readDetail は、保存用の JSON の文字列を GitHubDetail に戻す（テスト用）
func readDetail(t *testing.T, s string) GitHubDetail {
	t.Helper()
	var d GitHubDetail
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatalf("詳しい内容を読めない: %v（%q）", err, s)
	}
	return d
}

func TestPushDetail(t *testing.T) {
	payload := []byte(`{
		"ref": "refs/heads/main",
		"commits": [{
			"id": "0123456789abcdef", "message": "ログイン画面を直す\n\n詳しい説明", "url": "https://github.com/o/r/commit/0123456",
			"author": {"name": "Tsutsu", "username": "tsutsu"},
			"added": ["a.go"], "modified": ["b.go", "c.go"], "removed": ["d.go"]
		}],
		"head_commit": {"message": "ログイン画面を直す"},
		"repository": {"full_name": "o/r"}, "sender": {"login": "tsutsu"}
	}`)
	ev, _, err := parseGitHubEvent("push", payload)
	if err != nil || ev == nil {
		t.Fatalf("ev = %v, err = %v", ev, err)
	}
	d := readDetail(t, ev.Detail)
	if len(d.Commits) != 1 {
		t.Fatalf("コミットの数 = %d, want 1", len(d.Commits))
	}
	c := d.Commits[0]
	if c.SHA != "0123456" || c.Author != "tsutsu" || c.Message != "ログイン画面を直す\n\n詳しい説明" {
		t.Errorf("コミットの読み取りが違う: %+v", c)
	}
	// 追加、変更、削除の順に並ぶ
	want := []FileChange{{"a.go", "added"}, {"b.go", "modified"}, {"c.go", "modified"}, {"d.go", "removed"}}
	if len(c.Files) != len(want) {
		t.Fatalf("ファイル = %+v", c.Files)
	}
	for i := range want {
		if c.Files[i] != want[i] {
			t.Errorf("ファイル[%d] = %+v, want %+v", i, c.Files[i], want[i])
		}
	}
}

func TestPushDetailLimits(t *testing.T) {
	// ファイルが上限より多いコミットと、上限より多いコミットの数
	var files []string
	for i := 0; i < maxDetailFiles+5; i++ {
		files = append(files, fmt.Sprintf("f%d.go", i))
	}
	filesJSON, _ := json.Marshal(files)
	var commits []string
	for i := 0; i < maxDetailCommits+3; i++ {
		commits = append(commits, `{"id":"abc","message":"m","added":`+string(filesJSON)+`}`)
	}
	payload := []byte(`{"ref":"refs/heads/main","commits":[` + strings.Join(commits, ",") + `],"repository":{"full_name":"o/r"}}`)

	ev, _, err := parseGitHubEvent("push", payload)
	if err != nil || ev == nil {
		t.Fatalf("ev = %v, err = %v", ev, err)
	}
	d := readDetail(t, ev.Detail)
	if len(d.Commits) != maxDetailCommits || d.MoreCommits != 3 {
		t.Errorf("コミット %d 件、省いた %d 件（want %d 件と 3 件）", len(d.Commits), d.MoreCommits, maxDetailCommits)
	}
	if len(d.Commits[0].Files) != maxDetailFiles || d.Commits[0].MoreFiles != 5 {
		t.Errorf("ファイル %d 件、省いた %d 件（want %d 件と 5 件）", len(d.Commits[0].Files), d.Commits[0].MoreFiles, maxDetailFiles)
	}
	if ev.Count != maxDetailCommits+3 {
		t.Errorf("一覧のコミット数は省く前の数のはず: %d", ev.Count)
	}
}

func TestPullRequestAndCIDetail(t *testing.T) {
	pr := []byte(`{"action":"opened","pull_request":{"number":3,"title":"t","body":"説明です","merged":false,
		"head":{"ref":"feature"},"base":{"ref":"main"},"additions":120,"deletions":45,"changed_files":6,"commits":4},
		"repository":{"full_name":"o/r"},"sender":{"login":"tsutsu"}}`)
	ev, _, err := parseGitHubEvent("pull_request", pr)
	if err != nil || ev == nil {
		t.Fatalf("ev = %v, err = %v", ev, err)
	}
	d := readDetail(t, ev.Detail)
	if d.Body != "説明です" || d.Base != "main" || d.Additions != 120 || d.Deletions != 45 || d.ChangedFiles != 6 || d.CommitCount != 4 {
		t.Errorf("PR の詳しい内容が違う: %+v", d)
	}

	ci := []byte(`{"action":"completed","workflow_run":{"name":"Build","conclusion":"success","head_branch":"main",
		"head_sha":"fedcba9876543210","run_number":42,"event":"push",
		"run_started_at":"2026-12-11T05:00:00Z","updated_at":"2026-12-11T05:02:30Z",
		"head_commit":{"message":"直した\n\n詳しく"}},"repository":{"full_name":"o/r"}}`)
	ev, _, err = parseGitHubEvent("workflow_run", ci)
	if err != nil || ev == nil {
		t.Fatalf("ev = %v, err = %v", ev, err)
	}
	d = readDetail(t, ev.Detail)
	if d.RunNumber != 42 || d.Event != "push" || d.DurationSec != 150 || d.HeadCommit != "直した" || d.HeadSHA != "fedcba9" {
		t.Errorf("CI の詳しい内容が違う: %+v", d)
	}
}

func TestParsePushIgnored(t *testing.T) {
	tests := map[string]string{
		"タグ":           `{"ref":"refs/tags/v1","commits":[{"message":"x"}]}`,
		"ブランチの削除":      `{"ref":"refs/heads/old","deleted":true,"commits":[]}`,
		"コミットのない push": `{"ref":"refs/heads/new","commits":[]}`,
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			ev, notice, err := parseGitHubEvent("push", []byte(payload))
			if err != nil || ev != nil || notice != "" {
				t.Errorf("出さないはず: ev = %v, notice = %q, err = %v", ev, notice, err)
			}
		})
	}
}

func TestParsePullRequest(t *testing.T) {
	pr := func(action string, merged bool) []byte {
		m := "false"
		if merged {
			m = "true"
		}
		return []byte(`{"action":"` + action + `","pull_request":{"number":12,"title":"招待リンク","html_url":"https://github.com/o/r/pull/12","merged":` + m + `,"head":{"ref":"feature"}},"repository":{"full_name":"o/r"},"sender":{"login":"tsutsu"}}`)
	}

	tests := []struct {
		name       string
		payload    []byte
		wantState  string // 空なら「出さない」
		wantNotice bool
	}{
		{"作成", pr("opened", false), "opened", true},
		{"マージ", pr("closed", true), "merged", true},
		{"マージせずに閉じた", pr("closed", false), "closed", false},
		{"開き直した", pr("reopened", false), "reopened", false},
		{"更新（push）は出さない", pr("synchronize", false), "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev, notice, err := parseGitHubEvent("pull_request", tt.payload)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantState == "" {
				if ev != nil {
					t.Errorf("出さないはず: %+v", ev)
				}
				return
			}
			if ev == nil || ev.State != tt.wantState || ev.Number != 12 || ev.Kind != "pr" {
				t.Fatalf("読み取りが違う: %+v", ev)
			}
			if (notice != "") != tt.wantNotice {
				t.Errorf("お知らせ = %q, 流すはず = %v", notice, tt.wantNotice)
			}
		})
	}
}

func TestParseWorkflowRun(t *testing.T) {
	run := func(action, conclusion string) []byte {
		return []byte(`{"action":"` + action + `","workflow_run":{"name":"Build","conclusion":"` + conclusion + `","html_url":"https://github.com/o/r/actions/runs/1","head_branch":"main","actor":{"login":"tsutsu"}},"repository":{"full_name":"o/r"}}`)
	}

	ev, notice, err := parseGitHubEvent("workflow_run", run("completed", "failure"))
	if err != nil || ev == nil || ev.Kind != "ci" || ev.State != "failure" || !strings.Contains(notice, "失敗") {
		t.Errorf("失敗: ev = %+v, notice = %q, err = %v", ev, notice, err)
	}

	ev, notice, err = parseGitHubEvent("workflow_run", run("completed", "success"))
	if err != nil || ev == nil || ev.State != "success" || notice != "" {
		t.Errorf("成功は一覧だけで、チャットに流さないはず: ev = %+v, notice = %q, err = %v", ev, notice, err)
	}

	ev, notice, err = parseGitHubEvent("workflow_run", run("in_progress", ""))
	if err != nil || ev != nil || notice != "" {
		t.Errorf("終わる前は出さないはず: ev = %+v, notice = %q, err = %v", ev, notice, err)
	}
}

func TestParsePing(t *testing.T) {
	ev, notice, err := parseGitHubEvent("ping", []byte(`{"zen":"x","repository":{"full_name":"o/r"}}`))
	if err != nil || ev != nil || !strings.Contains(notice, "o/r と連携しました") {
		t.Errorf("ev = %v, notice = %q, err = %v", ev, notice, err)
	}
}

func TestFirstLineTruncates(t *testing.T) {
	long := strings.Repeat("あ", maxGitHubTitleLen+10)
	got := firstLine(long + "\n二行目")
	if n := len([]rune(got)); n != maxGitHubTitleLen {
		t.Errorf("文字数 = %d, want %d", n, maxGitHubTitleLen)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("切ったときは … で終わるはず: %q", got)
	}
}
