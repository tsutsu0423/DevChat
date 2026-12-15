# GoChat 開発メモ（Claude Code 向け）

このファイルは、別の PC の Claude Code に作業を引き継ぐためのメモです。返答は日本語で行います。

## プロジェクト概要

- Go 製のリアルタイムチャット。就職作品（ポートフォリオ）として改善中です
- 技術：Gin、gorilla/websocket、GORM、PostgreSQL、bcrypt と Cookie セッション（gin-contrib/sessions）
- 主なファイル
  - `chat.go`：main 関数とルーティング。ポートは 4001
  - `hub.go`：部屋ごとの Hub。clients マップは Hub の goroutine だけが触り、他はチャネルで依頼する設計
  - `auth.go`：登録、ログイン、ログアウト、認証ミドルウェア
  - `models.go`：DB モデル。`initDB()`（main の最初で呼ぶ）で DB に接続して AutoMigrate する。以前は init() だったが、go test が DB なしで動くよう変えた
  - `blockers.go`（詰まりボード）、`deadline.go`（締切）、`github.go`（GitHub 連携）、`github_test.go`（テスト。`go test ./...`）
  - `templates/`、`static/css/`、`static/js/`：画面
- 環境変数（`.env`。Git 管理外）：`DSN`、`session_secret`、`POSTGRES_USER`、`POSTGRES_PASSWORD`、`POSTGRES_DB`

## 決まった方向性

- **ターゲット**：ハッカソンや、仕事ではない友人とのチーム開発（短期・少人数のグループ開発）
- **コンセプト**：期間中は GoChat だけで完結する「期間限定の作業部屋」。Discord や Slack との差別化は、ハッカソン向けの機能を設定なしで一つの部屋にまとめていること
- **核の機能（4つ）**
  1. 状況ステータス（作業中、詰まり中、休憩、仮眠中と、いまやっていることの一行）
  2. 詰まり（ブロッカー）ボード（未解決一覧に残り、解決したら閉じる）
  3. 締切カウントダウン（フェーズ表示は、手で切り替えても更新されず古い表示が残るので、2026-12-10 にやめると本人が決めた）
  4. 戻ったら要約（不在中の会話を Amazon Bedrock で要約）
- **GitHub 連携は採用（2026-12-11 実装。「4. 核の機能」を参照）**：Webhook で push、PR、CI を部屋に流して一覧表示する
  - `X-Hub-Signature-256` で署名を検証する
  - GitHub は10秒ほどしか待たないので、すぐ 200 を返す
  - DB 保存は Hub の外で行う
  - GitHub は失敗した通知を自動で再送しないので、常時稼働の環境が前提
- **余力があれば**：運営・メンター用の全チーム一覧（作るときに、部屋一覧の WebSocket 化もまとめて行う）、終了後の振り返りレポート、招待リンクでの即参加
- **技術面のアピール**：並行処理の設計（Hub per room、mutex ではなくチャネル、ping/pong、遅いクライアントの切断、レート制限）を説明できること

## デプロイ方針（確定）

1. **常時稼働は友人のオンプレサーバー**で行う（2026-11-24 に公開済み）
   - 経路：Cloudflare → 友人の既存トンネル → 友人の Nginx Proxy Manager（WebSocket 有効）→ GoChat。cloudflared は GoChat の Compose に入れない
   - 配置は `/opt/apps/gochat`（友人のアプリは `/opt/apps/<名前>` に置く決まり）。GoChat 専用ユーザーで動かし、友人の環境と分けている
   - ポートはサーバー専用の `docker-compose.override.yml`（Git 管理外）で LAN 内のアドレスに限定している。リポジトリの `"4001:4001"` は変えなくてよい
   - SSH は友人の Tailscale 経由で、鍵認証のみ。接続先のアドレスはリポジトリに書かない（公開リポジトリのため）。必要なら本人に聞く
   - ドメイン、Cloudflare、サーバーの費用は友人持ちで、本人の負担はない
   - 監視は友人が Uptime Kuma で行っている。止めるときは友人から連絡が来る
   - バックアップ：`pg_dump` を毎日取り、デスクトップPCの D ドライブにも保存している（「0. DB の定期バックアップ」を参照）
   - 更新手順：バックアップ（`~/bin/gochat-backup.sh`）→ `cd /opt/apps/gochat` → `git pull` → `docker compose up -d --build`。`down -v` は使わない（DB が消える）。sudo は使えない
   - SSH が "Connection timed out" になったら、友人の Tailscale のサブネットルーター（`tailscale status` で "offers exit node" と出るノード）に `tailscale ping --c 3 <ノード名>` を打ってから再接続するとつながる
2. **AWS は後から経験用に検証する**：無料プランで Fargate、ALB、RDS を Terraform で構築し、apply と destroy を確認する
   - 無料プランは登録から6か月で終わるので、アカウント登録はアプリが固まってからにする
   - AWS Budgets を最初に設定する。NAT Gateway は使わない
   - コストの目安：常時稼働なら月約1万円、必要なときだけ動かせば月1,000円前後

本人はコストをとても気にしています。インフラを提案するときは、月額の目安を必ず示してください。

## 進捗（2026-12-08 時点）

- 本番はメッセージの編集、右クリックのメニュー、リアクション（2026-12-15）まで反映済み（履歴のページ分け、招待制、部屋名の重複許可、メンバーを外す・抜ける、自動再接続、在室一覧、状況ステータス、自動の離席中、名前の色、PC のレイアウト、詰まりボード、ダークモード、全画面の CSS の版の番号、3列のレイアウト、締切カウントダウン、Cookie の Secure の切り替え、削除した部屋の後始末、プロジェクト名の上限、状況を在室中だけに出す変更、時刻の表示と日付の区切り線、詰まりが複数あるときの状況の修正、部屋一覧の読み直しの改善、GitHub 連携、入力中の知らせの連投制限、画像の添付、コードと URL の表示、メッセージの編集、右クリックのメニュー、リアクションを含む）。`git log -1` で、本番の `/opt/apps/gochat` と手元が同じか確かめられる
- PC によっては SSH の別名 `gochat-server` がない。本番へは `ssh tsutsu@<Tailscale 経由のアドレス>` で直接つなぐ（アドレスは公開リポジトリに書かない）
- 本番の接続先 URL はまだ古い `https://github.com/tsutsu0423/GoChat`（転送で動いている）
- PC の再起動後などに Tailscale が "NoState" のままのときは、`tailscale-ipn.exe`（タスクバーのアプリ）を起動すると接続される

- Docker 化が完了し、ローカルで動作確認済み（`Dockerfile`、`docker-compose.yml`、`.dockerignore`）
  - `docker compose up --build` で起動し、http://localhost:4001/register で登録、ログイン、チャットができた
  - 再起動してもデータが残ること（volume `pgdata`）も確認済み
- 起動前に Docker Desktop を起動しておく必要がある。起動していないと pipe のエラーになる
- 新しい PC で clone したときは `.env` がない（Git 管理外）。ないと db コンテナが再起動をくり返すので、README の「環境変数」を見て作る
- 友人のサーバーで本番公開が完了した。2つのタブでのチャット、Cookie の属性を本番で確認済み
- README を更新した（構成図、バージョン、コンテナ構成、環境変数、WebSocket の仕様、並行処理の設計、本番環境、既知の課題）
- HTTPS 公開に向けた修正をした
  - WebSocket を、HTTPS のページでは `wss://` で接続するようにした（`templates/chat.html`）
  - セッション Cookie に `Secure`、`HttpOnly`、`SameSite=Lax` を付けた（`chat.go`、ログアウト時は `auth.go`）

## 次にやること

2026-11-24 に、最低限のチャットアプリから「DevChat」（チーム開発スペース）に変えるため、コード全体を見直して変更点を洗い出した。2026-12-01 と 2026-12-08 にコードを読み直して、課題を書き足した。

**残っている小さな課題（2026-12-14 時点：なし）**

- すべて片付いた。完了：Cookie の Secure、削除した部屋の後始末、プロジェクト名の上限、時刻の表示（2026-12-10）、`typing` の連投制限（2026-12-14）。見送り：部屋一覧の WebSocket 化（2026-12-11）、Origin の明示（2026-12-14）

### 0. DB の定期バックアップ（2026-11-25 完了）

- サーバー：`scripts/backup.sh` のコピーを `~/bin/gochat-backup.sh` に置き、tsutsu ユーザーの crontab で毎日 3:00 に実行。`~/backups/gochat_YYYYMMDD_HHMM.sql.gz` に保存し、14日分を残す。ログは `~/gochat-backup.log`
- デスクトップPC：`scripts/pull-backups.ps1` のコピー（BOM 付き UTF-8）を `D:\Backups\gochat\` に置き、タスクスケジューラ「GoChat DB Backup Pull」で毎日 12:00 とログオン時に実行。未取得のファイルだけを `D:\Backups\gochat\` にコピーし、全期間を残す。ログは `D:\Backups\gochat\pull.log`
  - 接続先は `~/.ssh/config` の別名 `gochat-server`（公開リポジトリにアドレスを書かないため）
- 復元：ローカルの Docker で復元し、本番と件数が一致することを確認済み。本番での手順は README の「DB の復元」にある（本番では未実行）
- スクリプトを直したら、サーバーと D ドライブのコピーも差し替える（サーバーへは改行コードを LF にして送る）。2026-12-14 に画像のバックアップ（`gochat_uploads_*.tar`）を足した

### 1. 見た目と言葉（レイアウト以外は 2026-11-25 完了）

- **名前（完了）**：画面に出る名前は「DevChat」に決定。GitHub のリポジトリ名は `DevChat` に変わった（https://github.com/tsutsu0423/DevChat.git。古い GoChat の URL は転送される）。サーバーのフォルダ `/opt/apps/gochat`、Compose のプロジェクト名 `gochat`、手元のフォルダ名は変えない。プロジェクト名を変えると volume 名（`gochat_pgdata`）も変わり、本番 DB が空の新しい volume で起動してしまう
  - 各 PC とサーバーの接続先は `git remote set-url origin https://github.com/tsutsu0423/DevChat.git` で新しい URL にそろえる
- **言葉（完了）**：一覧と作成は「プロジェクト」（プロジェクト一覧、新規プロジェクト名）、プロジェクトの作業部屋は「部屋」（入室、退室、部屋を削除）
- **チャット画面（完了）**：タイトルは「プロジェクト名 | DevChat」、見出しにプロジェクト名を表示し、長い名前は「…」で省略
- **ログイン、登録、ログアウト画面（完了）**：`base.css` と `auth.css` でデザインをそろえた。エラーはフォームの上に出し、入力内容を残す。ログイン失敗は「ユーザー名またはパスワードが違います」に統一。ユーザー名3〜20文字、パスワード8文字以上（72バイトまで）、確認欄あり。登録後は自動ログイン。ログアウトはヘッダーのボタンから POST（`logout.html` は削除）
- **入力欄（完了）**：`textarea` にして Enter で送信、Shift+Enter で改行（日本語変換中の Enter では送らない）。約10行（211px）まで伸び、それ以上は中でスクロール。`chat.html` の `COMPOSER_MAX_HEIGHT` と `chat.css` の `max-height` を同じ値にする
- **静的ファイルのキャッシュ**：`/static` に `Cache-Control: no-cache` を付けた。全画面の CSS と JS に `?v=` を付けている（2026-12-15 時点で `base.css?v=8`、`chat.css?v=23`、`home.css?v=5`、`auth.css?v=2`、`theme.js?v=1`、`message.js?v=1`）
  - **本番では Cloudflare が `/static` を約1日覚えている**（アプリの `no-cache` が `max-age=78966` に書き換えられ、`cf-cache-status: HIT` で古い版が返る）。CSS や JS を変えたら、そのファイルを読んでいる**全部の画面**で番号を上げる。上げ忘れると、その画面だけ古い見た目になる（2026-12-08、番号なしで読んでいたプロジェクト一覧とログイン画面がダークにならなかった）
  - 確かめ方：`curl -sI https://devchat.ch1w4.com/static/css/base.css?v=8` の `cf-cache-status` と、中身に新しい変更があるか
  - **新しい番号の URL は、本番への反映が終わってから開く**。反映前に開くと、Cloudflare が古い中身をその番号で覚えてしまい、また番号を上げることになる（2026-12-10、`home.css?v=3` で起きて `v=4` に上げた）
- **本番の更新を SSH で自動で行うとき**：手順をまとめて `ssh ... 'bash -s' <<EOF` のように標準入力で渡さない。途中の `gochat-backup.sh`（中で `docker compose exec` を使う）が残りの手順まで読み込んでしまい、`git pull` 以降が実行されない。`ssh ... 'cmd1 && cmd2'` のように引数で渡す。本番のコンテナは distroless なので `printenv` などはなく、環境変数は `docker inspect gochat-app-1` で見る
  - SSH が途中で切れたとき（`Connection reset by peer` など。Tailscale が中継 relay 経由だと、長い `docker compose up -d --build` の途中で起きることがある）：サーバー側の作業は続いていることが多い。つなぎ直して `git log -1`、`docker compose ps` のコンテナが作られた時刻、`docker images gochat-app` のイメージが作られた時刻、`docker inspect gochat-app-1` の Image が最新のイメージの ID と同じかを見れば、反映が終わったかわかる（2026-12-11 に起き、反映は終わっていた）
- **名前の色（2026-12-05 完了）**：ユーザー ID から6色（値は `base.css` の `--name-0`〜`--name-5`。`chat.html` の `nameColor` は `var(--name-N)` を返す。白い背景でコントラスト比 4.5 をぎりぎり満たす明るさ、赤と見分けにくい色は除外）の1つを付ける。チャット、在室の帯、メンバー一覧で同じ色。自分は「自分」と濃い文字。太字は小さい文字がつぶれるのでやめた。濃い色（コントラスト 5〜7.6）は濃すぎると言われて明るくした。CSS は `?v=10`
- **レイアウト（2026-12-05 実装、2026-12-10 に3列を追加）**：チャット画面は幅で3段階に切り替える
  - **1200px 以上は3列**：左に `#people-column`（幅 240px。自分の状況とメンバー）、真ん中にチャット、右に `.sidebar`（幅 300px。締切、タブ「詰まり」と「GitHub」）。チャット欄が横に広すぎ、右の情報が多すぎると本人が感じたため。左に置くのは「人」の情報、右は「プロジェクト」の情報という分け方
  - **900〜1199px は2列**（本人が残すと決めた）：チャットと右の `.sidebar`。自分の状況とメンバーは右の「チーム」タブの中
  - 自分の状況とメンバーの欄（`#my-status-section`、`#members-section`）は HTML に1つずつだけあり、`chat.html` の `placePeople` が幅（`matchMedia("(min-width: 1200px)")`）に合わせて左の列と「チーム」タブの間を移す。タブの名前も「詰まり」と「チーム」で入れ替える。1200 という値は `chat.css` の最後の `@media` と同じにする
  - 以下は2列のときの説明：部屋一覧の列は作らないと本人が決めた。サイドバーは上から締切、タブ「チーム」（自分の状況、詰まりボード、メンバーと状況）と「GitHub」（準備中。push、PR、CI の一覧を置く）。選んだタブは localStorage の `devchat-sidebar-tab`。招待、外す、抜けるはメンバーのダイアログで行う（サイドバーのボタンから開く）。PC では在室の帯とヘッダーの「メンバー」を隠し、吹き出しは 640px まで。900px 未満は今までの1列。プロジェクト一覧、ログイン、登録は460pxの箱のまま（プロジェクト一覧も `chat.css` の `.app` を使うので、PC で広げる設定は `.chat-app` だけに効かせる）。CSS は `?v=12`
- **ダークモード（2026-12-08 完了）**：ライトとダークの2種類（グレー基調の中間は作らないと本人が決めた）。色はすべて `base.css` の変数で、`:root` がライト、`:root[data-theme="dark"]` がダーク。`static/js/theme.js` を各画面の `<head>` で読み（描画前に決めて、白く光らないように）、`<html>` に `data-theme` を付ける。本人が選んだもの（localStorage の `devchat-theme`）を優先し、未選択なら OS の設定に合わせる（OS の変更、別のタブでの切り替えにも追従）。ボタン `.theme-toggle` は、プロジェクト一覧とチャット画面はヘッダーのログアウトの左、ログインと登録はカードの右上。ダークの背景は真っ黒でなく濃いグレー（`#15181d`、カード `#1e232a`）で、全部の組み合わせでコントラスト比 4.5 以上
  - 色を足すときは、CSS に直に書かず `base.css` に変数を作り、ライトとダークの両方に値を書く（片方だけだと、ダークで読めない色が残る）
  - 文字に使う青と赤（`--accent-text`、`--danger`）と、白い文字を乗せる背景の青と赤（`--accent`、`--danger-solid`）は分けてある。ダークでは読みやすい明るさが違うため
  - `<dialog>` は背景を指定しないとブラウザ標準の白になるので、`base.css` でカードの色にしている

### 2. 土台の修正（核機能はこの上に乗る）

- **履歴の読み込み（2026-11-25 実装）**
  - 入室時は Hub の goroutine が register のときに最新50件（`historyPageSize`）を `type:"history"` でまとめて送り、それから clients に加える。DB 保存（`handleChat`）も同じ goroutine なので、取りこぼしも二重もない（20回の競合テストで確認）。DB 保存を Hub の外に出すときは、この保証が崩れるので見直す（ブラウザ側は ID で二重表示を防いでいる）
  - 上にスクロールすると `{type:"loadOlder", before:<一番古いID>}` を送り、readPump が DB から読んで `type:"olderHistory"` を `hub.direct` で返す。ブラウザは上に足してスクロール位置を保つ
  - 並べ替えと続きの読み方は `id` で行う。インデックス `idx_chat_messages_room_id_id`（room_id, id）は `models.go` の init で作る
  - 残り：長時間開いていても重くならないよう、画面に出す件数の上限を検討する
- **時刻（2026-12-10 完了）**：サーバーは RFC 3339 の UTC（`formatWireTime`）で送り、ブラウザで閲覧者のタイムゾーンに直す。メッセージの横は「22:03」だけ（`formatTime`）、マウスを乗せると秒まで（`formatFullTime`）。日付が変わるところに区切り線（`.date-divider`。「今日」「昨日」「12月8日(月)」、去年以前は年も）。線は `updateDateDividers` が「全部消して、上から日付が変わるところに入れ直す」方式で引き直す（足す、上に読み足す、削除する、と変わり方が多いため）。呼ぶのは、届いたとき、入室時、古い履歴を読み足したとき（スクロール位置を戻す前）、削除したとき、1分ごと（日付をまたいだら「今日」を「昨日」に）。各メッセージの要素は `data-time` に時刻を持つ
- **再接続（2026-12-02 実装）**：`chat.html` の `connect` / `scheduleReconnect`。指数バックオフ（1秒から倍、上限30秒、0.5〜1倍のばらつき）。再接続は `?after=<newestID>` を付け、Hub の register で `missedMessage` が切れていた間の分を `type:"missed"` で返す（50件を超えたら `history` に `reset:true`）。つなげなかったときは部屋の画面を fetch して、404 ならホームへ、`/login` への転送ならログインへ。切れている間は「再接続中…」と出して送信ボタンを無効にする。サーバーの停止・再起動で、3件の取り直し、60件での作り直し、停止中に外された場合を確認済み
  - 残り：切れていた間の編集、削除、リアクションは画面に反映されない（読み込み直せば反映される）
- **在室（2026-12-05 実装）**：Hub の `presentUsers` が clients をユーザー ID でまとめ（タブが複数でも1人）、名前順で返す。在室者が変わると `presenceChanged` を立て、run() が1つのイベントを処理し終えたら `type:"presence"`（users と count）を全員に送る（遅い接続を切ったときも同じ）。`userCount` は廃止。プロジェクト一覧の人数もユーザーの人数。画面はヘッダーの下の帯（`#presence-bar`）と、メンバーのダイアログの在室の丸
- **部屋一覧の読み直し（2026-12-11 改善、WebSocket 化は見送り）**：`templates/home.html` で5秒ごとに `GET /rooms` を読み直す。タブが裏にある間（`document.hidden`）は読まず、表に戻ったら（`visibilitychange`）すぐ読み直す。WebSocket 化は、部屋の Hub から一覧を開いている人へ知らせる通り道（ユーザーごとの接続の管理）が要り、Hub どうしの送り合いでのデッドロックにも気をつける必要がある。一覧は入室前に一瞬見るだけの画面で、少人数なら問い合わせの負荷も小さいので、必要性は低いと判断した。運営・メンター用の全チーム一覧を作るときに、まとめて WebSocket にする
- **メッセージ（完了）**：空白だけのメッセージは弾き、2000文字（`maxMessageLen`）を超えたら送らない。1回の受信は 32KB まで（`SetReadLimit`）。連投制限や文字数オーバーは `type:"error"` で本人だけに知らせる（`hub.direct` チャネル経由。閉じた `send` に書いて panic しないように Hub の goroutine が送る）
  - `typing` の連投制限（2026-12-14 完了）：ブラウザは打ち始めに1回、打ち続けている間は1.5秒に1回（`TYPING_RESEND_MS`）だけ `typing` を送る（以前は1文字ごと）。サーバーの readPump は、1接続あたり1秒に1回（`typingMinInterval`）までしか中継せず、超えた分は捨てる。`stopTyping` は、`typing` を中継してまだ消していないとき（`Client.typingShown`）だけ中継する（時間で制限すると最後の stopTyping を捨てて「入力中」が残るため。これで typing と交互に送ってすり抜けることもできない）。制限がないと、大量に送られたときに全員への中継が続き、受け取りの遅い人の送信キューがあふれて切断されてしまう。送信後1秒以内に打ち始めると、「入力中」の表示が最大1.5秒ほど遅れる
- **設定**
  - `session_secret`（完了）：空なら起動しない。32文字未満なら警告を出す
  - Cookie の `Secure`（2026-12-10 完了）：`chat.go` の `cookieSecure()`。環境変数 `COOKIE_SECURE` が `false` のときだけ外す（書かなければ true。`docker-compose.yml` で `${COOKIE_SECURE:-true}`）。ログアウト（`auth.go`）も同じ値にする。`http://localhost` は Chrome などが安全とみなすので外さなくても動く。困るのはスマホから LAN の IP を http で開くときなど
  - WebSocket の Origin（2026-12-14 に明示は見送り）：今でも2重に守られているため
    - ① gorilla/websocket の標準の CheckOrigin が、`Origin` のドメインと接続先の `Host` が同じときだけ受け付ける（悪いサイトからの接続＝クロスサイト WebSocket ハイジャックを断る）
    - ② Cookie が `SameSite=Lax` なので、別のサイトから始まった WebSocket の接続には、ログインの Cookie が送られない
    - ①は `Host` と比べるので、Nginx Proxy Manager や Cloudflare が `Host` を書き換えるように設定が変わると働かなくなる（今は書き換えられておらず、本番で動いている）。そうなったら `ALLOWED_ORIGINS` のような環境変数で、許可するサイトを明示する

### 3. 部屋の仕組み

- **メンバーと招待（2026-12-02 実装）**：`RoomMember`（`room_members` 表、(room_id, user_id) が一意、論理削除なし）でメンバーを持つ。一覧（`GET /rooms`）はメンバーの部屋だけ。画面、WebSocket、メンバー API は `chat.go` の `roomForMember` で確かめ、メンバーでなければ 404。招待は作成者だけが、チャット画面の「メンバー」ダイアログからユーザー名で行う（`POST /rooms/:id/members`）。招待制より前の部屋は、起動時に作成者だけをメンバーに入れる（それ以外の人は招待し直す）
  - メンバーを外す（`DELETE /rooms/:id/members/:userID`、作成者のみ）と自分から抜ける（`POST /rooms/:id/leave`、作成者以外）も実装済み（2026-12-02）。DB から消したあと `kickFromRoom` → `Hub.KickUser` で、その人が開いている接続に `type:"removed"` を送ってから切る
  - 残り：招待リンク（余力があれば）、招待されたことを一覧で目立たせる
- **部屋名の重複（2026-12-02 完了）**：招待制にしたので、部屋名の重複を許した。`Name` の `unique` を外し、DB に残っていた制約 `uni_rooms_name` は `models.go` の init で `DROP CONSTRAINT IF EXISTS` している
- **削除した部屋の後始末（2026-12-10 完了）**：`DELETE /rooms/:id` は、先に DB から消し（以後の入室は roomForMember で 404）、`hubs` から外してから `NotifyRoomDeleted`。Hub は `deleted` を立て、全員に `roomDeleted` を送ってから `c.send` を閉じて切断する。以後は register を断り、届いたチャット（broadcast）と状況（statusReq）を保存しない。Hub の goroutine は終わらせない（切った接続の readPump が unregister に送ってくるので、受け手がいないとその goroutine が止まったままになる）
- **プロジェクト名の入力チェック（2026-12-10 完了）**：前後の空白を取り、50文字まで（`chat.go` の `maxRoomNameLen` と `home.html` の maxlength）。`POST /rooms` は JSON で返し（成功 201 `{"id"}`、失敗 `{"error"}`）、`home.html` は fetch で送って、失敗したらフォームの上に `.create-error` で出す（入力は残る）。一覧の長い名前は「…」で省略
- **部屋の設定**：説明、GitHub リポジトリを持たせる（GitHub 連携の土台）。締切は 2026-12-10 に実装済み
- **役割**：作成者を管理者にして、メンバーの追加や削除、設定の変更をできるようにする

### 4. 核の機能4つと GitHub 連携

- **状況ステータス（2026-12-05 実装）**：`room_members` の `status`、`status_text`、`status_at` に部屋ごとに保存する。ブラウザは `{type:"setStatus", status, content}` を送り、readPump が値と文字数（50文字）と間隔（1秒）を確かめ、Hub の goroutine が DB に保存して `statuses` マップを更新し、`presence` に載せて全員に送る。種類が同じまま一行だけ変えたときは `status_at` を引き継ぐ（詰まっている時間が0に戻らない）。画面は在室の帯の色の丸と「詰まり中 25分 · …」、自分の名前を押すと設定のダイアログ。状況を出すのは在室中の人だけ（2026-12-10。不在の人に何日も前の「作業中」が見えると誤解されるため。メンバー一覧とダイアログも同じ）
  - 古い状況を消す（2026-12-10）：不在だった人が戻ってきたとき（その人のタブが部屋に1つもなかったとき）、状況を設定してから `staleStatusAfter`（12時間）以上たっていれば、Hub の register で `clearStaleStatus` が「未設定」に戻して DB からも消す。12時間なのは、スリープや Wi-Fi の切り替えで少し切れただけなら残すため。未解決の詰まりがある人の「詰まり中」は消さない（詰まりボードとずれないように）
- **自動の離席中（2026-12-05 実装）**：ブラウザの Idle Detection API（PC 全体の操作を見る。許可が要り、Chrome と Edge のみ）で、10分操作がないか画面ロックで `{type:"idle"}`、戻ったら `{type:"active"}` を送る。許可がなければ何もしない（ページの上の操作で判断する方式は、VS Code で作業中の人が離席扱いになるので採らないと本人が決めた）。状況のダイアログのチェックで始め、外すと localStorage に `devchat-idle=off` を残す。サーバーは接続ごとの `Client.idle`（Hub だけが触る、DB には保存しない）を持ち、全部のタブが離席中のときだけ `presence` の `idle:true`。画面は名前を薄くして「離席中 · 詰まり中 …」。CSS は `?v=8`
- **詰まりボード（2026-12-06 実装）**：`blockers` 表（`models.go` の `Blocker`）。操作は `blockers.go` の HTTP（登録、`claim`、`resolve`、`reopen`、削除）で受け、DB に保存してから `Hub.Publish` で `type:"blocker"`（1件）や `blockerDeleted` を全員に送る。一覧は Hub の register で `type:"blockers"`（未解決すべてと解決済み10件）を送る（履歴と同じく取りこぼしなし）。本人が決めた仕様：状況と自動で連動（登録で「詰まり中」と一行、未解決がなくなったら `Hub.SetStatus` の `onlyIf:"stuck"` で「作業中」に戻す。その間に自分で変えていたら戻さない）、登録・「見ます」・解決・未解決に戻すはチャットにお知らせ（`chat_messages.kind = "system"`、Hub の `SendSystem` で保存と配信、削除不可）、解決と未解決に戻すは登録した本人だけ、削除は本人と作成者、「見ます」は本人以外で、`helper_id IS NULL` を条件にした UPDATE で同時に押しても1人だけ（409）。画面は PC のサイドバー（自分の状況とメンバーの間）と、狭い画面のヘッダーの「詰まり N」から開くダイアログ。CSS は `?v=13`
  - 詰まりが複数あるとき（2026-12-11 修正）：1件を解決または削除したら、`blockers.go` の `syncStuckStatus` が状況を残りに合わせる。未解決がなければ「作業中」、残っていれば「詰まり中」のまま一行を残っている詰まり（一番新しいもの）の題名にする（どちらも `onlyIf:"stuck"`、時間は引き継ぐ）。以前は一行が解決済みの題名のまま残り、解決しても変わらないように見えた
- **締切カウントダウン（2026-12-10 実装）**：「期間限定の作業部屋」を画面で見せる機能として、小さく作った（フェーズはなし）。`rooms.deadline`（NULL なら未設定）に保存する。設定と削除は `deadline.go` の `POST /rooms/:id/deadline`（作成者だけ、フォームの `deadline` に RFC 3339。空なら削除。過去と1年より先は 400）。保存したら `SendSystem` でチャットにお知らせ（日時は日本時間 `noticeZone`。distroless にはタイムゾーンの情報がないので `time.FixedZone` で作る）、`Hub.Publish(deadlineMessage)` で全員に `type:"deadline"`。入室時は Hub の register で詰まりボードと一緒に送る（取りこぼしなし）。残り時間はブラウザの時計で数え、1分ごとの描き直しで進める（`chat.html` の `renderDeadline`）。残り3時間未満はオレンジ（`--soon-text`）、1時間未満は赤（`--urgent-text`）。画面は右の列の一番上と、900px 未満ではチャットの上の帯 `#deadline-bar`（締切がなければ作成者にだけ「締切を設定」）。入力は `datetime-local` で、`toISOString()` で UTC に直して送る
  - 今後の発展の候補：締切を過ぎたら部屋を読むだけにする、終了後の振り返りレポート、締切が近いことのお知らせ
- **GitHub 連携（2026-12-11 実装）**：`github.go`。本人が決めた仕様：流すのは push、PR（作成、マージ、閉じた、再開）、CI（`workflow_run` の completed）。チャットのお知らせは PR の作成とマージ、CI の失敗、連携直後の ping だけ（push と CI 成功は多いのでタブの一覧だけ）。一覧は PC のサイドバーの「GitHub」タブだけで、狭い画面ではチャットのお知らせで見る。行を押すと `<details>` で開き、詳しい内容（push はコミットとファイル、PR は説明・ブランチ・変更量、CI は実行番号・きっかけ・時間）を出す
  - 本番（2026-12-14）：DevChat のリポジトリ（tsutsu0423/DevChat）の Webhook を本番の部屋につなぎ、ping のお知らせがチャットに届いた。友人の Cloudflare は GitHub からの通知を通す
  - 設定：作成者が「GitHub 連携の設定」から `POST /rooms/:id/github` で、部屋ごとの `webhook_token`（URL 用、16バイト）と `webhook_secret`（32バイト）を作る。GitHub のリポジトリの Settings → Webhooks に、URL（`/webhooks/github/<token>`）、Content type `application/json`、Secret、イベント（Pushes、Pull requests、Workflow runs）を設定する。複数のリポジトリに同じ URL を設定できる。解除は `DELETE`（token と secret を消す。一覧は残す）
  - 受け取り：`POST /webhooks/github/:token`（認証の外）。token で部屋を探し、本文は 5MB まで、`X-Hub-Signature-256` を `hmac.Equal` で確かめ、`githubQueue`（バッファ 100）に入れてすぐ 202。いっぱいなら 503。form 形式（payload=）でも受け付ける
  - 処理：`githubWorker`（main で1つ起動。届いた順を保つため1つ）が `parseGitHubEvent` で読み、`github_events` に `ON CONFLICT DO NOTHING`（`delivery_id` が一意。送り直しで二重にしない）で保存し、`Hub.Publish`（`githubEvent`）と `SendSystem`（ユーザー ID 0）。入室時は Hub の register で新しい30件（`githubEvents`）を送る
  - 詳しい内容は `github_events.detail`（JSON）に保存し、一覧には含めない。行を開いたときに `GET /rooms/:id/github/events/:eid` で読み、ブラウザで覚える。上限はコミット20、ファイル30（1コミット）、メッセージ1000文字、PR の説明3000文字。PR の説明の Markdown は整形しない
  - 表の名前は `TableName()` で `github_events` にしている（GORM の既定だと `git_hub_events` になる）
  - テスト：`github_test.go`（署名の検証、form 形式、push・PR・CI・ping の読み取り、詳しい内容と上限）。DB なしで動く
  - ローカルでの確かめ方：GitHub から localhost には届かないので、同じ形の JSON を作り、`openssl dgst -sha256 -hmac <secret>` で署名して curl で送る。Windows の Git Bash の curl に日本語を引数で渡すと文字コードが変わり署名が合わないので、本文はファイルにして `--data-binary @file` で送る
- **画像の添付（2026-12-14 実装）**：`images.go`。ハッカソンではエラーのスクリーンショットを貼る場面が多いため。保存先はサーバーのディスクと本人が決めた（月額0円。R2 や S3 は AWS 検証のときの候補）
  - 送り方：入力欄の左のボタン、入力欄への貼り付け、チャット欄へのドラッグ＆ドロップ。どれも確認のダイアログ（プレビュー）を出してから `POST /rooms/:id/images`（フォームの `image`）で送る。WebSocket は1回 32KB までなので HTTP にした。保存したら Hub の `broadcast`（`BroadcastMsg.Image`）で、普通のメッセージと同じく Hub の goroutine が DB に保存して配る
  - DB：`chat_messages` の `kind = "image"` と `image_key`、`image_type`、`image_width`、`image_height`、`image_size`。ファイルは `uploads/<部屋ID>/<image_key>`（32文字の16進数、拡張子なし）。Docker では volume `uploads`（本番は `gochat_uploads`）を `/app/uploads` につなぐ。Dockerfile で持ち主を nonroot（65532）にしたフォルダを作っておき、volume を初めてつなぐときにその持ち主が写る
  - 上限：1枚 5MB（`chat.html` の `MAX_IMAGE_BYTES` と同じ）、2500万画素、1人2秒に1枚（HTTP のハンドラは同時に動くので、ここだけ mutex の map）、1部屋の合計 300MB
  - 中身の確認：`image.DecodeConfig` で PNG、JPEG、GIF だけ（SVG は不可）。メタデータは作り直さず部品単位で抜く（PNG は必須と見た目に関わるチャンクだけ残す。JPEG は APP1 の EXIF、COM、APP3〜15 などを捨て、ICC と JFIF と Adobe は残す。向きだけの EXIF を作り直して入れ、向きが 5〜8 なら幅と高さを入れ替える）。GIF はそのまま
  - 返すとき：メンバーだけ。`Cache-Control: private`（Cloudflare は `.png` などを自動で覚えるため）、`nosniff`、`CSP: sandbox`
  - 削除：メッセージを消すとファイルも消す。部屋を消すとフォルダごと消す。部屋の削除と入れ違いに届いた画像は Hub が消す
  - バックアップ：`backup.sh` が `docker compose cp app:/app/uploads -` で tar にする（distroless でも使える）。PC では画像の tar を30日分だけ残す
  - 表示：長い辺 320px まで。読み込む前から `aspect-ratio` で場所を空け、スクロールがずれないようにしている。押すと別のタブで元の大きさ
- 戻ったら要約（「決まった方向性」を参照。Amazon Bedrock を使うので、作る前に月額の目安を見積もる）
- **コードと URL の表示（2026-12-15 実装）**：`static/js/message.js` の `renderMessageContent`。画面だけの処理で、DB には送られた文字のまま保存する（前のメッセージにも効く）
  - ` ``` ` で囲んだ部分をコードの枠（言語の名前と「コピー」ボタン）にする。閉じ忘れや中身が空のときは文字のまま。色分けは外部のライブラリが要るので入れていない
  - リンクにするのは `http://` と `https://` だけ（`javascript:` を防ぐ）。URL の文字は英数字と記号に限り、日本語の手前で止める。終わりの句読点や対にならないカッコは外す
  - 本文は必ず `textContent` か `createTextNode` で入れる（`innerHTML` は XSS になるので使わない）
- **メッセージの編集（2026-12-15 実装）**：時間の制限なし、前の文は残さず上書き（間違えて貼ったパスワードを消せるように）と本人が決めた。`{type:"edit", id, content}` を readPump が `chat` と同じ決まりで確かめ、`Hub.handleEdit` が UPDATE の WHERE に本人、部屋、`kind = ''` を入れて書き換え、全員に `edit` を送る。`chat_messages.edited_at` があれば「編集済み」。画面は `startEdit` が吹き出しを入力欄に替え、サーバーから `edit` が届いてから閉じる（断られても書いた文が消えない）
- **メッセージのメニュー（2026-12-15 実装）**：編集と削除をいつも横に出すと、うるさく押し間違えるので、右クリックと長押しのメニューにすると本人が決めた。`chat.html` の `attachMessageMenu` と `openMessageMenu`。キーボードでは Tab と Enter。中身はリアクション、コピー（文だけ）、編集（自分の文だけ）、削除（自分だけ、確認あり）。リンクの上、文字を選んでいるとき、Shift を押しているときは、ブラウザのメニューを出す。iPhone の Safari は長押しで contextmenu を起こさないので、touchstart から 450ms を自分で数える（実機での確認はまだ）
- **リアクション（2026-12-15 実装）**：`reactions.go`。👍 ❤️ 😂 🎉 👀 ✅ の6種類（`reactionEmojis` と `chat.html` の `REACTION_EMOJIS` を同じにする）。`message_reactions` 表（`message_id`、`user_id`、`emoji` の組が一意、論理削除なし）。`{type:"react", id, emoji}` で付け外しし、変わったメッセージの今の一覧を丸ごと `reactions` で全員に送る（差分だと数がずれうるため）。履歴では50件分を1回の問い合わせで読む（`attachReactions`）。1接続0.3秒に1回まで。お知らせ（system）には付けられない。メッセージや部屋を消すと一緒に消す
- 余力があれば：`@名前` のメンション、部屋一覧の未読数

### 5. 品質と性能

- 負荷試験、`go test -race` での Hub のテスト
- `handleChat` 内の DB 書き込みを Hub から切り離す

### 6. AWS での Terraform 検証

## 未完了の資料

- 企画書（コンセプトシート）は Claude Docs にある。ターゲット、GitHub 連携、ポジショニングマップの縦軸（「利用期間：常設 ↔ 期間限定」に変える案）、インフラとコストを反映して作り直す必要がある
- 企画書のリンクはこのリポジトリにはないので、作り直すときは本人にリンクを聞く
- 企画書の提出物：企画書、ポジショニングマップ、コンセプトツリー、アピールポイント、制作スケジュール

## 本人の進め方の好み

- Docker やインフラは初心者です。学びながら自分で書きたいので、説明は初心者向けに1行ずつ、意味と理由を添えて行う
- 自分で書いたファイルは、Claude が読んで間違いを指摘する（例：`restart: 10` を `unless-stopped` に直した）
- コミットは1ファイルずつ、日本語の「〜しました」調のメッセージで行う。コミットや push は本人に確認してから行う
