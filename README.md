# DevChat

Go 製のリアルタイムチャットアプリケーションです。部屋（ルーム）ごとに WebSocket でメッセージをやり取りします。

ハッカソンや友人との短期チーム開発で、期間中の作業部屋として使うことを目指しています。

## 機能

- ユーザー登録、ログイン、ログアウト（bcrypt でパスワードをハッシュ化し、Cookie セッションで管理）
- 部屋の作成、一覧表示（在室人数つき）、削除（作成者のみ）
- 招待制の部屋：一覧に出て入室できるのはメンバーだけ。作成者がユーザー名で招待し、メンバーを外せる。メンバーは自分から抜けられる
- 部屋ごとのリアルタイムチャット（WebSocket）
- チャット履歴の保存と、入室時の履歴表示
- 自分のメッセージの編集と削除（編集すると「編集済み」と付く。前の文は残さない）
- メッセージへのリアクション（👍 ❤️ 😂 🎉 👀 ✅）。だれが付けたかは、マウスを乗せると出る
- 操作はメッセージの右クリック（スマホでは長押し、キーボードでは Tab で選んで Enter）で開くメニューにまとめている
- コードと URL の表示：` ``` ` で囲んだ部分をコードの枠（コピーボタン付き）で表示し、`http://` と `https://` の URL を別のタブで開くリンクにする
- 画像の添付（PNG、JPEG、GIF。5MB まで）：ボタン、貼り付け（Ctrl+V）、ドラッグ＆ドロップで送れる。送る前に確認のダイアログでプレビューを出す。撮影場所などの情報（EXIF）はサーバーで取り除き、写真の向きだけを残す。押すと元の大きさで別のタブに開く
- 画面の幅で3段階に切り替える：幅 1200px 以上は3列（左に自分の状況とメンバー、真ん中にチャット、右に締切と「詰まり」「GitHub」のタブ）、900〜1199px は2列（チャットと右のサイドバー。自分の状況とメンバーは「チーム」タブ）、それより狭い画面は1列（在室の帯とダイアログを使う）
- ライトとダークの切り替え（初めは OS の設定に合わせ、選んだものはブラウザに覚える）
- 時刻は「22:03」の形で出し、日付が変わるところに区切り線（「今日」「昨日」「12月8日(月)」）を入れる
- 名前は人ごとの色（ユーザー ID から6色の中で決める。チャット、在室の帯、メンバー一覧で同じ色）
- タイピングインジケーター
- 在室一覧の表示（誰が今この部屋を開いているか。メンバー一覧にも在室の印を付ける）
- 状況ステータス（作業中、詰まり中、休憩、仮眠中と、いまやっていることの一行。どのくらい続いているかも出す）。在室の帯の自分の名前を押して変える。部屋ごとに保存する。出すのは在室中の人だけで、12時間以上たった状況は、その人が戻ってきたときに消す（何日も前の「作業中」が残らないように）
- 詰まり（ブロッカー）ボード：何に詰まっているかを登録すると、未解決の一覧に残る。ほかのメンバーは「見ます」で手を挙げられ（先に押した1人だけ）、解決にできるのは登録した本人だけ。登録すると自分の状況が「詰まり中」になり、未解決がなくなると「作業中」に戻る。登録・「見ます」・解決はチャットにもお知らせとして残る
- 締切カウントダウン：作成者が締切の日時を設定すると、残り時間を出す（残り3時間でオレンジ、1時間で赤）
- GitHub 連携：作成者が部屋専用の Webhook の URL と合言葉を作り、GitHub のリポジトリに設定すると、push、プルリクエスト、CI（GitHub Actions）の結果が「GitHub」タブに並ぶ。行を押すと、コミットと変わったファイル、PR の説明と変更量、CI のかかった時間などを画面の中で見られる。PR の作成とマージ、CI の失敗はチャットにもお知らせする。複数のリポジトリをつなげる
- 自動の「離席中」（PC を10分操作していないか画面がロックされたら、名前を薄くして「離席中」と出す。選んだ状況は消さない）。ブラウザの Idle Detection API を使うので、本人が許可したときだけ動く（Chrome、Edge のみ。許可がなければ何もしない）
- 連投対策のレート制限（1接続あたり 0.5 秒に1通）
- 部屋が削除されたとき、在室中のユーザーをホームに戻す通知

## システム構成

```mermaid
flowchart LR
    subgraph Browser["ブラウザ"]
        UI["HTML / JS<br/>templates/*.html"]
    end

    subgraph Host["サーバー（Docker Compose）"]
        subgraph App["app コンテナ<br/>distroless/static-debian12"]
            Gin["Gin<br/>HTTP ルーティング・認証"]
            Hub["Hub（部屋ごとに1つ）<br/>goroutine + channel"]
        end
        subgraph DB["db コンテナ<br/>postgres:17"]
            PG[("PostgreSQL<br/>volume: pgdata")]
        end
    end

    UI -- "HTTP（ページ・部屋一覧 JSON）" --> Gin
    UI <-- "WebSocket /rooms/:id/ws" --> Hub
    Gin --> Hub
    Gin -- "GORM / pgx" --> PG
    Hub -- "メッセージ保存" --> PG
```

- 本番では、この前段に Cloudflare Tunnel とリバースプロキシを置いて HTTPS で公開しています（詳しくは「本番環境」を参照）
- app と db は Compose の内部ネットワークでつながります。DB のポート 5432 はホストに公開していません

## 動作環境とバージョン

### 実行環境（Docker）

| 項目               | バージョン・イメージ                | 備考                                                   |
| ------------------ | ----------------------------------- | ------------------------------------------------------ |
| Docker Engine      | 20.10 以上を推奨                    | Compose v2（`docker compose` コマンド）が必要          |
| ビルド用イメージ   | `golang:1.25`                       | マルチステージビルドの1段目。実行時には使わない        |
| 実行用イメージ     | `gcr.io/distroless/static-debian12` | シェルなしの最小イメージ。`nonroot` ユーザーで実行する |
| データベース       | `postgres:17`                       | 公式イメージ                                           |
| CPU アーキテクチャ | amd64 / arm64                       | どちらのイメージも両方に対応している                   |

### 必要なリソースの目安

| 項目         | 目安                                                                 |
| ------------ | -------------------------------------------------------------------- |
| メモリ       | 1GB 以上（ビルド時に Go のコンパイルで一時的に多く使う）             |
| ディスク     | 5GB 以上（イメージ約 1.5GB とビルドキャッシュ、DB データ）           |
| ネットワーク | 外向きの HTTPS が通ること（イメージ取得と Cloudflare Tunnel のため） |

### Go と主なライブラリ（`go.mod`）

| 役割                | ライブラリ                                            | バージョン |
| ------------------- | ----------------------------------------------------- | ---------- |
| 言語                | Go                                                    | 1.25.5     |
| Web フレームワーク  | github.com/gin-gonic/gin                              | v1.12.0    |
| セッション          | github.com/gin-contrib/sessions（cookie ストア）      | v1.0.4     |
| WebSocket           | github.com/gorilla/websocket                          | v1.5.3     |
| ORM                 | gorm.io/gorm                                          | v1.31.1    |
| PostgreSQL ドライバ | gorm.io/driver/postgres（内部で jackc/pgx/v5 v5.6.0） | v1.6.0     |
| パスワードハッシュ  | golang.org/x/crypto（bcrypt）                         | v0.48.0    |
| .env 読み込み       | github.com/joho/godotenv                              | v1.5.1     |

フロントエンドはフレームワークを使わず、素の HTML、CSS、JavaScript で書いています。

## ディレクトリ構成

```
GoChat/
├── chat.go              # main 関数、ルーティング、WebSocket の受け付け
├── hub.go               # 部屋ごとの Hub と、接続ごとの readPump / writePump
├── auth.go              # 登録、ログイン、ログアウト、認証ミドルウェア
├── models.go            # DB モデル。initDB() で DB に接続し AutoMigrate する
├── blockers.go          # 詰まり（ブロッカー）ボードの API
├── deadline.go          # 締切の API
├── github.go            # GitHub 連携（Webhook の受け取り、署名の検証、裏で処理する goroutine）
├── github_test.go       # GitHub 連携のテスト（go test ./...）
├── reactions.go         # メッセージへのリアクション
├── images.go            # 画像の添付（受け取り、中身の確認、メタデータの除去、配信）
├── images_test.go       # 画像の確認とメタデータの除去のテスト
├── templates/           # HTML（home, chat, login, register）
├── static/css/          # CSS（base.css, auth.css, home.css, chat.css）
├── static/js/           # JavaScript（theme.js：ライトとダークの切り替え、message.js：本文のコードの枠とリンク）
├── scripts/             # 運用スクリプト（DB のバックアップと取得）
├── Dockerfile           # マルチステージビルド
├── docker-compose.yml   # app と db をまとめて起動
├── .dockerignore        # .env などをイメージに入れないための設定
└── .env                 # 環境変数（Git 管理外。自分で作る）
```

## コンテナ構成（`docker-compose.yml`）

| サービス | イメージ                | ポート                         | 再起動           | 備考                                      |
| -------- | ----------------------- | ------------------------------ | ---------------- | ----------------------------------------- |
| `app`    | `Dockerfile` からビルド | `4001:4001`（ホストに公開）    | `unless-stopped` | `db` のヘルスチェックが通ってから起動する |
| `db`     | `postgres:17`           | 公開しない（内部の 5432 のみ） | `unless-stopped` | `pg_isready` で 5 秒ごとにヘルスチェック  |

| ボリューム | マウント先                 | 中身                                    |
| ---------- | -------------------------- | --------------------------------------- |
| `pgdata`   | `/var/lib/postgresql/data` | DB のデータ。コンテナを作り直しても残る |
| `uploads`  | `/app/uploads`（app）      | 送られた画像（`<部屋ID>/<推測されない名前>`）。コンテナを作り直しても残る |

アプリはテンプレートと CSS をイメージの中に持っているので、ホストのディレクトリをマウントする必要はありません。ログは標準出力に出るので、`docker compose logs app` で見られます。

## 環境変数（`.env`）

`docker-compose.yml` と同じディレクトリに `.env` を作ります。Git には含めません。

| 変数名              | 用途                       | 例                            |
| ------------------- | -------------------------- | ----------------------------- |
| `POSTGRES_USER`     | DB のユーザー名            | `gochat`                      |
| `POSTGRES_PASSWORD` | DB のパスワード            | 長いランダム文字列            |
| `POSTGRES_DB`       | DB 名                      | `gochat`                      |
| `session_secret`    | セッション Cookie の署名鍵 | 32 バイト以上のランダム文字列 |
| `COOKIE_SECURE`     | （省略可）`false` にすると、ログインの Cookie を http でも送る | 書かない（本番）、`false`（開発用） |

- `DSN`（DB 接続文字列）は `docker-compose.yml` の中で上の3つから組み立てるので、Docker で動かすときは `.env` に書かなくて構いません。Docker を使わずに `go run .` で動かすときだけ必要です
- `GIN_MODE=release` は `docker-compose.yml` で設定済みです
- `COOKIE_SECURE` は、書かなければ `true`（https のときだけ Cookie を送る）です。スマホから同じ Wi-Fi の PC（`http://192.168.x.x:4001`）を開いて確かめるときなど、https ではない環境でログインしたいときだけ `false` にします。`http://localhost` は Chrome や Edge が安全とみなすので、`false` にしなくてもログインできます。本番では書かないでください
- ランダム文字列は `openssl rand -base64 32` で作れます
- `POSTGRES_*` は DB を初めて作るときにだけ使われます。あとから変えても既存の DB には反映されないので注意してください

## 起動方法

```bash
# 1. リポジトリを取得する
git clone https://github.com/tsutsu0423/DevChat.git
cd DevChat

# 2. .env を作る（上の表を参照）

# 3. ビルドして起動する（-d で裏で動かす）
docker compose up --build -d

# 4. 状態を確認する
docker compose ps
docker compose logs -f app
```

起動したら http://localhost:4001/register でユーザー登録できます。

| 操作                   | コマンド                                                                       |
| ---------------------- | ------------------------------------------------------------------------------ |
| 停止（データは残る）   | `docker compose down`                                                          |
| 更新を反映             | `git pull` のあと `docker compose up --build -d`                               |
| DB のバックアップ      | `docker compose exec db pg_dump -U <POSTGRES_USER> <POSTGRES_DB> > backup.sql` |
| データごと削除（注意） | `docker compose down -v`                                                       |

## ルーティング

| メソッド   | パス                               | 説明                                                                     | 認証                       |
| ---------- | ---------------------------------- | ------------------------------------------------------------------------ | -------------------------- |
| GET / POST | `/register`                        | ユーザー登録                                                             | 不要                       |
| GET / POST | `/login`                           | ログイン                                                                 | 不要                       |
| POST       | `/logout`                          | ログアウト                                                               | 不要                       |
| GET        | `/static/*`                        | CSS                                                                      | 不要                       |
| GET        | `/`                                | ホーム（部屋一覧）                                                       | 必要                       |
| GET        | `/rooms`                           | 自分がメンバーの部屋の一覧を JSON で返す（ホームが5秒ごとに取得する）    | 必要                       |
| POST       | `/rooms`                           | 部屋を作成する（作成者は自動でメンバーになる）                           | 必要                       |
| DELETE     | `/rooms/:id`                       | 部屋を削除する（作成者のみ）                                             | メンバー                   |
| GET        | `/rooms/:id`                       | 部屋のチャット画面                                                       | メンバー                   |
| GET        | `/rooms/:id/ws`                    | 部屋の WebSocket                                                         | メンバー                   |
| GET        | `/rooms/:id/members`               | メンバー一覧を JSON で返す                                               | メンバー                   |
| POST       | `/rooms/:id/members`               | ユーザー名でメンバーを招待する（作成者のみ）                             | メンバー                   |
| DELETE     | `/rooms/:id/members/:userID`       | メンバーを外す（作成者のみ。作成者自身は外せない）。開いている接続も切る | メンバー                   |
| POST       | `/rooms/:id/leave`                 | 自分から部屋を抜ける（作成者は抜けられない）。開いている接続も切る       | メンバー                   |
| POST       | `/rooms/:id/blockers`              | 詰まりを登録する（`title`、100文字まで）                                 | メンバー                   |
| POST       | `/rooms/:id/blockers/:bid/claim`   | 「見ます」。もう一度押すと取り下げる                                     | 登録した本人以外のメンバー |
| POST       | `/rooms/:id/blockers/:bid/resolve` | 解決にする                                                               | 登録した本人               |
| POST       | `/rooms/:id/blockers/:bid/reopen`  | 未解決に戻す                                                             | 登録した本人               |
| DELETE     | `/rooms/:id/blockers/:bid`         | 詰まりを削除する                                                         | 登録した本人、部屋の作成者 |
| POST       | `/rooms/:id/deadline`              | 締切を設定する（`deadline` に RFC 3339。空なら消す）                     | 部屋の作成者               |
| GET        | `/rooms/:id/github`                | GitHub 連携の設定（Webhook の URL の token と合言葉）を返す              | 部屋の作成者               |
| POST       | `/rooms/:id/github`                | GitHub と連携する（token と合言葉を作る。連携済みなら今のものを返す）    | 部屋の作成者               |
| DELETE     | `/rooms/:id/github`                | 連携を解除する（届いた通知の一覧は残す）                                 | 部屋の作成者               |
| GET        | `/rooms/:id/github/events/:eid`    | GitHub の通知1件の詳しい内容（行を開いたときに読む）                     | メンバー                   |
| POST       | `/rooms/:id/images`                | 画像を送る（フォームの `image`。5MB まで、1人2秒に1枚、1部屋300MB まで） | メンバー                   |
| GET        | `/rooms/:id/images/:key`           | 画像を返す（`Cache-Control: private` で Cloudflare に覚えさせない）      | メンバー                   |
| POST       | `/webhooks/github/:token`          | GitHub からの通知を受け取る（下の「GitHub 連携」を参照）                 | 署名（`X-Hub-Signature-256`） |

未ログインで認証が必要なページに来た場合は `/login` にリダイレクトします。「メンバー」の欄のパスは、部屋のメンバーでなければ、部屋があっても 404 を返します（部屋があることを他人に知られないため）。

## WebSocket のメッセージ

すべて JSON で、`type` で種類を区別します。

| 向き                | `type`                       | 内容                                                                                                                                                                                                                       |
| ------------------- | ---------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| サーバー → ブラウザ | `me`                         | 自分のユーザー ID（接続直後に1回）                                                                                                                                                                                         |
| サーバー → ブラウザ | `history`                    | 接続直後の履歴。新しい50件を古い順の配列（`messages`）でまとめて送り、さらに古いものがあれば `hasMore` が true                                                                                                             |
| サーバー → ブラウザ | `olderHistory`               | `loadOlder` への返事。形は `history` と同じ                                                                                                                                                                                |
| サーバー → ブラウザ | `missed`                     | 再接続（`/rooms/:id/ws?after=<表示済みの一番新しいID>`）したときの、切れていた間のメッセージ（古い順）。50件を超えていたら、代わりに `reset: true` 付きの `history` を送り、ブラウザは表示を作り直す                       |
| サーバー → ブラウザ | `chat`                       | 新しいメッセージ（ID、本文、送信者、投稿時刻。時刻は RFC 3339 の UTC）。`kind` が `system` なら詰まりの登録や解決のお知らせ（削除できない）、`image` なら画像（`image` に URL、幅、高さ）                                                                              |
| サーバー → ブラウザ | `blockers`                   | 詰まりボードの一覧（未解決すべてと、新しい解決済み10件）。入室したときに送る                                                                                                                                               |
| サーバー → ブラウザ | `blocker` / `blockerDeleted` | 詰まりが1件増えた・変わった（`blocker`）、削除された（`id`）                                                                                                                                                               |
| サーバー → ブラウザ | `deadline`                   | 締切（RFC 3339 の UTC。なければ未設定）。入室したときと、変わったときに送る                                                                                                                                                |
| サーバー → ブラウザ | `githubEvents` / `githubEvent` | GitHub の通知。入室したときに新しい30件（`githubEvents`）、届くたびに1件（`githubEvent`）。詳しい内容は含めず、行を開いたときに HTTP で読む                                                                             |
| サーバー → ブラウザ | `presence`                   | 在室一覧（`users`：id、username と、状況を設定していれば status、statusText、statusAt、離席中なら idle）と人数（`count`）。人数はユーザーの人数で、同じ人がタブを複数開いていても1人。入退室と状況の変更のたびに全員に送る |
| サーバー → ブラウザ | `typing` / `stopTyping`      | だれが入力中か                                                                                                                                                                                                             |
| サーバー → ブラウザ | `edit`                       | 編集されたメッセージの ID、新しい本文、編集した時刻（`editedAt`。履歴の `chat` にも、編集済みなら付く） |
| サーバー → ブラウザ | `reactions`                  | リアクションが変わったメッセージの ID と、今のリアクションの一覧（絵文字ごとに、付けた人の ID と名前）。差分ではなく全体を送る。履歴の `chat` にも `reactions` が付く |
| サーバー → ブラウザ | `delete`                     | 削除されたメッセージの ID                                                                                                                                                                                                  |
| サーバー → ブラウザ | `error`                      | 送信を受け付けなかった理由（文字数オーバー、連投）。本人にだけ送る                                                                                                                                                         |
| サーバー → ブラウザ | `roomDeleted`                | 部屋が削除された                                                                                                                                                                                                           |
| サーバー → ブラウザ | `removed`                    | メンバーから外された、または自分で抜けた（`content` に理由）。このあとサーバーが接続を閉じる                                                                                                                               |
| ブラウザ → サーバー | `chat`                       | 送信する本文（空白だけは無視、2000文字まで）                                                                                                                                                                               |
| ブラウザ → サーバー | `edit`                       | 編集したいメッセージの ID と新しい本文。本人の普通のメッセージだけ（画像とお知らせは不可）。文字数と連投の制限は `chat` と同じ |
| ブラウザ → サーバー | `react`                      | リアクションを付ける。もう付けていれば外す。メッセージの ID と `emoji`（決まった6種類だけ）。1接続あたり0.3秒に1回まで |
| ブラウザ → サーバー | `delete`                     | 削除したいメッセージの ID                                                                                                                                                                                                  |
| ブラウザ → サーバー | `typing` / `stopTyping`      | 入力の開始と終了                                                                                                                                                                                                           |
| ブラウザ → サーバー | `loadOlder`                  | 上にスクロールしたときに送る。`before` の ID より古いメッセージを50件ください                                                                                                                                              |
| ブラウザ → サーバー | `idle` / `active`            | PC を操作していない（離席した）／また操作し始めた。同じ人の全部のタブが `idle` のときだけ、在室一覧で離席中になる                                                                                                          |
| ブラウザ → サーバー | `setStatus`                  | 自分の状況を変える。`status` は working / stuck / break / sleep（空なら「なし」）、`content` はいまやっていること（50文字まで）。1接続あたり1秒に1回まで                                                                   |

## データモデル

GORM の `AutoMigrate` が起動時にテーブルを作ります。`room_members`、`blockers`、`github_events`、`message_reactions` 以外のテーブルには `gorm.Model` の `id`、`created_at`、`updated_at`、`deleted_at` が付きます（削除は論理削除です）。`room_members` は、外したメンバーを再び招待できるよう、行を本当に消します。

| テーブル        | 主な列                                                                   | 制約                                                    |
| --------------- | ------------------------------------------------------------------------ | ------------------------------------------------------- |
| `users`         | `username`、`password`（bcrypt ハッシュ）                                | `username` は一意                                       |
| `rooms`         | `name`、`created_by`（ユーザー ID）、`deadline`、`webhook_token`、`webhook_secret` | `webhook_token` は一意（未連携は NULL）。名前は重複してよい（招待制のため） |
| `room_members`  | `room_id`、`user_id`、`created_at`、`status`、`status_text`、`status_at` | (`room_id`, `user_id`) は一意。`user_id` にインデックス |
| `chat_messages` | `content`、`user_id`、`username`、`room_id`、`kind`（空か `system` か `image`）、`image_key`、`image_type`、`image_width`、`image_height`、`image_size`、`edited_at`（編集していなければ NULL） | 履歴を速く読むためのインデックス（`room_id`, `id`）。`image_key` にインデックス |
| `message_reactions` | `message_id`、`user_id`、`emoji`、`room_id`                          | (`message_id`, `user_id`, `emoji`) は一意。`room_id` にインデックス。外すと行を本当に消す |
| `blockers`      | `room_id`、`user_id`、`title`、`helper_id`、`resolved_at`                | `room_id` にインデックス。削除は行を本当に消す          |
| `github_events` | `room_id`、`delivery_id`、`kind`、`state`、`repo`、`branch`、`actor`、`title`、`number`、`count`、`url`、`detail`（JSON） | `delivery_id` は一意（同じ通知を二重に保存しない）。`room_id` にインデックス |

## 並行処理の設計

```mermaid
flowchart TB
    subgraph Conn["接続ごと（1タブにつき1組）"]
        R["readPump goroutine<br/>受信だけ"]
        W["writePump goroutine<br/>送信と ping だけ"]
    end
    subgraph Room["部屋ごと"]
        H["Hub.run() goroutine<br/>clients マップを持つ唯一の goroutine"]
    end
    R -- "register / unregister / broadcast<br/>deleteReq / editReq / reactReq / typingReq / direct" --> H
    H -- "send チャネル（バッファ 256）" --> W
    HTTP["HTTP ハンドラ"] -- "countReq / roomDeleted" --> H
```

1. **部屋ごとに Hub を1つ**：部屋ごとに専用の goroutine が1本動きます。部屋どうしが互いに影響しません
2. **mutex ではなくチャネル**：在室者の一覧（`clients` マップ）は Hub の goroutine だけが触ります。ほかの goroutine は、チャネルで Hub に依頼します。mutex は部屋の対応表（`hubs`）を守る1か所だけで使います
3. **1接続に読み取りと書き込みの goroutine を1本ずつ**：gorilla/websocket は同じ接続への同時書き込みを許さないので、書き込みは `writePump` だけが行います
4. **ping/pong による死活確認**：54 秒ごとに ping を送り、60 秒応答がなければ切断します。スリープや回線断で残った接続を片付けるためです
5. **遅いクライアントの切断**：送信キューが満杯の接続は、待たずに切断します。1人が遅いせいで部屋全体が止まらないようにするためです
6. **レート制限**：1接続あたり 0.5 秒に1通までです。超えた分は保存も配信もせず、本人にだけ `error` で知らせます
7. **入室時の取りこぼし防止**：履歴は Hub の goroutine が登録の処理の中で読み、送ってから在室者に加えます。メッセージの DB 保存も同じ goroutine で1つずつ行うので、新しいメッセージは「履歴」か「配信」のどちらか一方で必ず届きます（取りこぼしも二重もありません）
8. **自動再接続**：接続が切れたら、ブラウザが 1秒、2秒、4秒…と待つ時間を倍に延ばしながら（上限30秒）つなぎ直します（指数バックオフ）。待つ時間に 0.5〜1倍のばらつきを掛けて、サーバーの再起動直後に全員が同時につなぎ直すのを避けます。つなぎ直すときは表示済みの一番新しい ID を送り、7. と同じ仕組みで、切れていた間のメッセージだけを受け取ります。つなげなかったときは画面を取り直して、外された・部屋が消えた（404）、ログインが切れた（`/login` への転送）なら再接続をやめます
9. **GitHub の通知は待ち行列と裏の goroutine で処理**：下の「GitHub 連携」を参照

## GitHub 連携

```mermaid
flowchart LR
    GH["GitHub"] -- "POST /webhooks/github/:token" --> W["webhook のハンドラ<br/>① 署名を確かめる<br/>② 待ち行列に入れる<br/>③ すぐ 202 を返す"]
    W -- "githubQueue（バッファ 100）" --> G["githubWorker goroutine<br/>④ 中身を読む<br/>⑤ DB に保存"]
    G -- "Publish / SendSystem" --> H["部屋の Hub"]
    H --> B["ブラウザ"]
```

1. **署名の検証**：作成者が部屋ごとに作る合言葉（シークレット）で、GitHub が `X-Hub-Signature-256` に入れてくる HMAC-SHA256 を計算し直して比べます。比べるときは `hmac.Equal` を使い、比べる時間から正しい署名を推測されないようにします
2. **すぐ返事をする**：GitHub は10秒ほどしか待たないので、受け取ったら中身を待ち行列（バッファ付きのチャネル）に入れて、すぐ `202` を返します。待ち行列がいっぱいなら待たずに `503` を返します（GitHub は自動では送り直さないので、Webhook の画面の Recent Deliveries から手で送り直します）
3. **DB の保存は Hub の外**：待ち行列から1件ずつ取り出す専用の goroutine（`githubWorker`）が、保存してから部屋の Hub に配信を頼みます。通知が続いても、チャットが遅くなりません
4. **二重に保存しない**：GitHub が通知ごとに付ける `X-GitHub-Delivery` を一意の列にし、`ON CONFLICT DO NOTHING` で保存します。同じ通知を送り直しても1件のままです
5. **テスト**：署名の検証と、通知の読み取り（push、PR、CI、ping、上限）は DB なしで動くので、`go test ./...` で確かめています（`github_test.go`）

## 本番環境

オンプレミスのサーバー（仮想マシン）で、Docker Compose を使って常時稼働させています。

```mermaid
flowchart LR
    U["ブラウザ"] -- "HTTPS / WSS" --> CF["Cloudflare"]
    CF -- "Cloudflare Tunnel" --> RP["リバースプロキシ<br/>（WebSocket 対応）"]
    RP -- "HTTP / WS（LAN 内）" --> App["GoChat<br/>Docker Compose"]
```

| 項目         | 内容                                                                                    | 理由                                                                   |
| ------------ | --------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| 公開方法     | Cloudflare Tunnel                                                                       | サーバーのポートをインターネットに開けずに済み、HTTPS も自動で付くため |
| HTTPS の終端 | Cloudflare                                                                              | アプリは HTTP のままでよく、証明書の管理が要らないため                 |
| ポート       | サーバー専用の `docker-compose.override.yml`（Git 管理外）で LAN 内のアドレスにだけ公開 | リポジトリの設定を変えずに、本番だけ公開範囲を絞るため                 |
| 再起動       | `restart: unless-stopped` と、OS 起動時の Docker 自動起動                               | サーバーを再起動しても GoChat が自動で立ち上がるため                   |
| 監視         | 外部と内部から1分ごとに死活確認                                                         | 止まったときにすぐ気づくため                                           |

### 本番の更新手順

```bash
cd /opt/apps/gochat
git pull
docker compose up -d --build
```

- 変更のあった `app` コンテナだけが作り直されます。DB のデータは volume に残ります
- 入れ替えの間、数秒ほど接続が切れます

### DB のバックアップ

サーバーで毎日バックアップを取り、別の場所にある PC に毎日コピーしています。サーバーが壊れても、データは PC 側に残ります。

```mermaid
flowchart LR
    DB["db コンテナ"] -- "pg_dump（毎日 3:00、cron）" --> S["サーバーの ~/backups<br/>14日分を保持"]
    S -- "scp（毎日、PC 起動時にも）" --> PC["別の場所の PC<br/>全期間を保持"]
```

| 項目             | 内容                                                                                               | 理由                                                                           |
| ---------------- | -------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| 取得             | `scripts/backup.sh` をサーバーの cron で毎日 3:00 に実行。`pg_dump` を gzip で圧縮して保存         | DB が小さく（数MB）、丸ごと取っても数KB で済むため                             |
| 確認             | 圧縮ファイルが壊れていないか、中身が空でないかを毎回確認。書き込み中は `.tmp` にしておく           | 壊れたファイルや書きかけのファイルを、正しいバックアップと取り違えないため     |
| サーバーでの保持 | 14日分。古いものは自動で削除                                                                       | PC を数日つけなくても、次に起動したときにまとめて取ってこられるため            |
| PC へのコピー    | `scripts/pull-backups.ps1` を Windows のタスクスケジューラで毎日実行。未取得のファイルだけをコピー | PC からサーバーへ取りに行く形にすると、PC 側で外から入れる口を開けずに済むため |
| 権限             | バックアップは本人だけが読めるようにしている（`umask 077`）                                        | 中身にパスワードのハッシュとメッセージが入るため                               |
| 画像             | 同じスクリプトで、`docker compose cp app:/app/uploads -` を tar にして保存。PC では30日分を保持    | アプリのコンテナには tar がない（distroless）が、cp は Docker 側が行うので使えるため。毎日全部の画像が入るので、PC では期間を区切る |

### DB の復元

ローカルの Docker で、バックアップから復元して本番と件数が一致することを確認済みです。本番での復元は、次の手順で行います（本番ではまだ実行していません）。

```bash
cd /opt/apps/gochat

# 1. 念のため、今の状態もバックアップしておく
~/bin/gochat-backup.sh

# 2. アプリを止める（DB は動かしたまま）
docker compose stop app

# 3. DB を空にして作り直す
docker compose exec -T db sh -c 'dropdb -U "$POSTGRES_USER" "$POSTGRES_DB" && createdb -U "$POSTGRES_USER" "$POSTGRES_DB"'

# 4. バックアップを流し込む（ファイル名は戻したい日時のものにする）
gzip -dc ~/backups/gochat_YYYYMMDD_HHMM.sql.gz | docker compose exec -T db sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"'

# 5. アプリを起動する
docker compose start app
```

- `docker compose down -v` は使わないでください。volume ごと DB が消えます
- PC 側のバックアップから戻すときは、先に `scp` でサーバーの `~/backups` に送ってから、同じ手順で復元します

## セキュリティ上の対応

| 対応              | 内容                                                                                                                    |
| ----------------- | ----------------------------------------------------------------------------------------------------------------------- |
| パスワード        | bcrypt でハッシュ化して保存                                                                                             |
| セッション Cookie | 署名付き（改ざん防止）。`Secure`、`HttpOnly`、`SameSite=Lax` を付けている。暗号化はしていない（中身はユーザー ID だけ） |
| WebSocket         | HTTPS のページでは `wss://` で接続する。接続時にも部屋のメンバーかを確かめる                                            |
| 部屋の権限        | 画面、WebSocket、API のすべてで、サーバー側でメンバーか・作成者かを確かめる                                             |
| 秘密情報          | `.env` を Git とイメージの両方から除外している                                                                          |
| 画像              | 拡張子ではなく中身で PNG、JPEG、GIF かを確かめる（SVG は中にスクリプトを書けるので受け付けない）。縦横が大きすぎる画像は断る。EXIF などのメタデータは、画素に触れずにファイルの部品単位で取り除く（画質は落ちない）。名前は推測されない32文字で、読むときもメンバーかを確かめる。`X-Content-Type-Options: nosniff` と `Content-Security-Policy: sandbox` を付けて返す |
| コンテナ          | distroless イメージを使い、`nonroot` ユーザーで実行している                                                             |

## 既知の課題

| 優先度 | 内容                                                                                               | 場所                  |
| ------ | -------------------------------------------------------------------------------------------------- | --------------------- |
| 低     | 再接続したとき、切れていた間の編集、削除、リアクションは画面に反映されない（読み込み直せば反映される） | `templates/chat.html` |
| 低     | メッセージの DB 保存を Hub の goroutine で行っているため、DB が遅いと部屋全体が遅くなる            | `hub.go`              |

## 今後の予定

- 不在中の会話の要約（Amazon Bedrock）
- 運営・メンター用の全チーム一覧（作るときに、部屋一覧も WebSocket でリアルタイムにする。今は5秒ごとの読み直しで、タブが裏にある間は止める）
