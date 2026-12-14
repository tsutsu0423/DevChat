package main

// images.go：チャットへの画像の添付。
//
// 流れ：
//  1. ブラウザが POST /rooms/:id/images に画像を送る（WebSocket は1回 32KB までなので、画像は HTTP で送る）
//  2. 中身が PNG、JPEG、GIF のどれかを確かめ、撮影場所などの情報（メタデータ）を取り除いてから、
//     サーバーのディスク（Docker の volume）の uploads/<部屋ID>/<推測されない名前> に保存する
//  3. 普通のメッセージと同じく Hub の goroutine で DB に保存して全員に配る（kind が "image"）
//  4. 画面は GET /rooms/:id/images/:key で画像を読む（メンバーだけ）

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // image.DecodeConfig が GIF を読めるようにする（_ は「登録だけして、名前は使わない」の意味）
	_ "image/jpeg" // 同じく JPEG
	_ "image/png"  // 同じく PNG
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// maxImageBytes: 1枚の大きさの上限（chat.html の MAX_IMAGE_BYTES と同じ値にする）
	maxImageBytes = 5 << 20 // 5MB（<< 20 は「×1024×1024」）
	// maxImagePixels: 縦×横の画素数の上限。小さいファイルでも、とても大きな画像だと見る人のブラウザが
	// 大量のメモリを使って固まるため（PNG は同じ色が続くと、数 KB で何万画素四方の画像も作れてしまう）
	maxImagePixels = 25_000_000 // スマホの写真（1200万画素ほど）は入る大きさ
	// maxRoomImageBytes: 1部屋に保存できる画像の合計。友人のサーバーのディスクを使い切らないように
	maxRoomImageBytes = 300 << 20 // 300MB
	// imageMinInterval: 1人が画像を送れる最短間隔（連投でディスクを埋められないように）
	imageMinInterval = 2 * time.Second
)

// uploadDir は画像を保存するフォルダ。Docker では volume をつないだ /app/uploads（docker-compose.yml の UPLOAD_DIR）。
// 環境変数がなければ、実行した場所の uploads フォルダ
var uploadDir = "uploads"

// imageKeyPattern は、画像の名前（randomHex(16) で作る32文字の16進数）の形。
// URL から来た名前をそのままファイルの場所に使うので、「../」などで別の場所を読まれないよう、形を確かめてから使う
var imageKeyPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ImageMeta は保存した画像1枚の情報（Hub に渡して、DB の chat_messages に保存する）
type ImageMeta struct {
	Key    string // ファイルの名前（URL にも使う）
	Type   string // "image/png" など。画像を返すときの Content-Type
	Width  int    // 表示したときの幅と高さ（スマホの縦向きの写真は、回転したあとの値）
	Height int
	Size   int64 // ファイルの大きさ（バイト）。部屋ごとの合計の上限を確かめるのに使う
}

// ImageView は、ブラウザに送る画像の情報（WSMessage の image）。
// 幅と高さを先に送るのは、画像が読み込まれる前から場所を空けておき、読み込んだ瞬間に
// チャット欄の中身がずれて、一番下まで見えなくなったり、読んでいた場所が動いたりしないようにするため
type ImageView struct {
	URL    string `json:"url"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// imageURL は、画像を読む URL を返す
func imageURL(roomID uint, key string) string {
	return fmt.Sprintf("/rooms/%d/images/%s", roomID, key)
}

// roomImageDir は、その部屋の画像を置くフォルダ
func roomImageDir(roomID uint) string {
	return filepath.Join(uploadDir, strconv.FormatUint(uint64(roomID), 10))
}

// removeImageFile は画像のファイルを消す（メッセージを削除したときなど）。
// もう無ければ何もしない
func removeImageFile(roomID uint, key string) {
	if !imageKeyPattern.MatchString(key) {
		return
	}
	if err := os.Remove(filepath.Join(roomImageDir(roomID), key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("画像を消せませんでした: %v", err)
	}
}

// ---- 画像の中身を確かめて、メタデータを取り除く ----

// errBadImage は「画像として受け付けない」ときのエラー。メッセージはそのまま本人に見せる
type errBadImage string

func (e errBadImage) Error() string { return string(e) }

// sanitizeImage は、送られてきたデータが PNG、JPEG、GIF の画像かを確かめ、
// 撮影場所や撮影した機種などの情報を取り除いたデータを返す。
//
// 画像を一度読み込んで作り直す（デコードしてエンコードし直す）方法もあるが、それだと
// JPEG の画質が落ちるうえ、大きな画像ではサーバーのメモリを大量に使う。ここでは、画像のファイルが
// 「部品（PNG はチャンク、JPEG はセグメント）」の並びでできていることを利用して、
// 見た目に関係のない部品だけを抜き取る。画素のデータには触れないので、画質は変わらない
func sanitizeImage(data []byte) ([]byte, ImageMeta, error) {
	// 拡張子やブラウザが言う種類は信用せず、中身の先頭（ヘッダー）を読んで種類と大きさを確かめる
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ImageMeta{}, errBadImage("PNG、JPEG、GIF の画像だけ送れます")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxImagePixels {
		return nil, ImageMeta{}, errBadImage("画像の縦横が大きすぎます（2500万画素まで）")
	}

	meta := ImageMeta{Width: cfg.Width, Height: cfg.Height}
	var out []byte
	switch format {
	case "png":
		meta.Type = "image/png"
		out, err = stripPNG(data)
	case "jpeg":
		meta.Type = "image/jpeg"
		var orientation int
		out, orientation, err = stripJPEG(data)
		// 5〜8 は「90度回して表示する」向き。ブラウザは回してから表示するので、場所を空ける幅と高さも入れ替える
		if orientation >= 5 && orientation <= 8 {
			meta.Width, meta.Height = meta.Height, meta.Width
		}
	case "gif":
		// GIF には撮影場所などを入れる場所がないので、そのまま使う（動く GIF も動いたまま）
		meta.Type = "image/gif"
		out = data
	default:
		return nil, ImageMeta{}, errBadImage("PNG、JPEG、GIF の画像だけ送れます")
	}
	if err != nil {
		return nil, ImageMeta{}, errBadImage("画像のファイルが壊れているため送れません")
	}
	meta.Size = int64(len(out))
	return out, meta, nil
}

// pngSignature は PNG のファイルの先頭に必ずある8バイト
var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// pngKeepChunks は、残す PNG のチャンクのうち、なくても画像は読めるが見た目に関わるもの。
// 名前の1文字目が大文字のチャンク（IHDR、PLTE、IDAT、IEND）は画像に必須なので、ここに書かなくても必ず残す。
// 文字の情報（tEXt、zTXt、iTXt）、撮影情報（eXIf）、作った時刻（tIME）などは捨てる
var pngKeepChunks = map[string]bool{
	"tRNS": true, // 透明にする色
	"gAMA": true, // 明るさの補正
	"cHRM": true, // 色の基準
	"sRGB": true, // 色の空間
	"iCCP": true, // 色のプロファイル（ないと色味が変わることがある）
	"sBIT": true,
	"pHYs": true, // 解像度
	"acTL": true, // 動く PNG（APNG）のための3つ
	"fcTL": true,
	"fdAT": true,
}

// stripPNG は、PNG から見た目に関係のないチャンクを抜く。
// PNG は「先頭の8バイト」のあとに「長さ(4)・名前(4)・中身・チェック用の値(4)」のチャンクが並んでいる
func stripPNG(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, pngSignature) {
		return nil, errors.New("PNG の先頭が違います")
	}
	out := bytes.NewBuffer(make([]byte, 0, len(data)))
	out.Write(pngSignature)
	rest := data[len(pngSignature):]
	for {
		if len(rest) < 12 {
			return nil, errors.New("PNG が途中で切れています")
		}
		length := binary.BigEndian.Uint32(rest[0:4])
		if uint64(length) > uint64(len(rest)-12) {
			return nil, errors.New("PNG のチャンクの長さがおかしい")
		}
		total := 12 + int(length)
		name := string(rest[4:8])
		// 1文字目が大文字（'A'〜'Z'）のチャンクは必須、それ以外は残すと決めたものだけ
		if (name[0] >= 'A' && name[0] <= 'Z') || pngKeepChunks[name] {
			out.Write(rest[:total]) // チェック用の値ごとそのまま写すので、計算し直さなくてよい
		}
		rest = rest[total:]
		if name == "IEND" {
			return out.Bytes(), nil // IEND が最後のチャンク。後ろに何か付いていても捨てる
		}
	}
}

// stripJPEG は、JPEG から撮影場所などの情報が入るセグメントを抜く。
// JPEG は「FF D8（始まり）」のあとに「FF と種類(1)・長さ(2)・中身」のセグメントが並び、
// 「FF DA（画素のデータの始まり）」から後ろが画素のデータになっている。
//
// スマホで撮った写真は、本当の向きが EXIF（APP1 のセグメント）の Orientation に入っていて、
// ブラウザはそれを見て回してから表示する。EXIF を丸ごと捨てると写真が横倒しになるので、
// 向きだけを読み取って、向きだけが入った小さな EXIF を作り直して入れる。戻り値の int はその向き（1〜8。不明なら 0）
func stripJPEG(data []byte) ([]byte, int, error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, 0, errors.New("JPEG の先頭が違います")
	}
	var kept bytes.Buffer
	orientation := 0
	i := 2
	for {
		// セグメントの前に FF が余分に並んでいることがある（埋め草）ので読み飛ばす
		if i >= len(data) || data[i] != 0xFF {
			return nil, 0, errors.New("JPEG のセグメントが見つからない")
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			return nil, 0, errors.New("JPEG が途中で切れています")
		}
		marker := data[i]
		i++

		if marker == 0xDA {
			// 画素のデータの始まり。ここから最後までは、そのまま残す
			kept.Write([]byte{0xFF, marker})
			kept.Write(data[i:])
			break
		}
		if marker == 0xD9 {
			return nil, 0, errors.New("画素のデータがない JPEG")
		}
		if i+2 > len(data) {
			return nil, 0, errors.New("JPEG が途中で切れています")
		}
		length := int(binary.BigEndian.Uint16(data[i : i+2])) // 長さには、長さ自身の2バイトも入っている
		if length < 2 || i+length > len(data) {
			return nil, 0, errors.New("JPEG のセグメントの長さがおかしい")
		}
		body := data[i+2 : i+length]
		segment := data[i-2 : i+length] // FF と種類から、中身の最後まで（埋め草の FF は含めない）
		i += length

		switch {
		case marker == 0xE1:
			// APP1：EXIF（撮影場所、機種、日時など）や XMP。向きだけ読んで、セグメントは捨てる
			if o := exifOrientation(body); o != 0 {
				orientation = o
			}
		case marker == 0xE2:
			// APP2：色のプロファイル（ICC_PROFILE）は色味に関わるので残す。それ以外（iPhone の MPF など）は捨てる
			if bytes.HasPrefix(body, []byte("ICC_PROFILE\x00")) {
				kept.Write(segment)
			}
		case marker == 0xE0 || marker == 0xEE:
			// APP0（JFIF）と APP14（Adobe）は、色の読み方に関わるので残す
			kept.Write(segment)
		case marker >= 0xE3 && marker <= 0xEF, marker == 0xFE:
			// そのほかの APP（APP13 の IPTC には場所が入ることもある）と、コメント（COM）は捨てる
		default:
			// 画像を読むのに必要なセグメント（量子化テーブル、ハフマンテーブル、画像の大きさなど）は残す
			kept.Write(segment)
		}
	}

	var out bytes.Buffer
	out.Grow(kept.Len() + 64)
	out.Write([]byte{0xFF, 0xD8})
	if orientation >= 2 && orientation <= 8 {
		out.Write(orientationAPP1(orientation)) // 1 は「回さない」なので、入れなくても同じ
	}
	out.Write(kept.Bytes())
	return out.Bytes(), orientation, nil
}

// exifOrientation は、APP1 のセグメントの中身（EXIF）から向き（Orientation、1〜8）を読む。見つからなければ 0。
// EXIF は「Exif\0\0」のあとに TIFF という形式で書かれていて、最初の一覧（IFD0）に向きの項目（番号 0x0112）がある
func exifOrientation(body []byte) int {
	if !bytes.HasPrefix(body, []byte("Exif\x00\x00")) {
		return 0 // XMP など、EXIF ではない APP1
	}
	tiff := body[6:]
	if len(tiff) < 8 {
		return 0
	}
	// 数字の並べ方（バイトオーダー）。"II" は小さい桁が先、"MM" は大きい桁が先
	var order binary.ByteOrder
	switch string(tiff[0:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	ifd := int(order.Uint32(tiff[4:8])) // IFD0 の場所
	if ifd < 8 || ifd+2 > len(tiff) {
		return 0
	}
	count := int(order.Uint16(tiff[ifd : ifd+2]))
	for n := 0; n < count; n++ {
		entry := ifd + 2 + n*12 // 1項目は12バイト（番号2、型2、個数4、値4）
		if entry+12 > len(tiff) {
			return 0
		}
		if order.Uint16(tiff[entry:entry+2]) == 0x0112 {
			o := int(order.Uint16(tiff[entry+8 : entry+10]))
			if o >= 1 && o <= 8 {
				return o
			}
			return 0
		}
	}
	return 0
}

// orientationAPP1 は、向きだけが入った EXIF の APP1 セグメントを作る（ほかの情報は一切入れない）
func orientationAPP1(orientation int) []byte {
	body := []byte{
		'E', 'x', 'i', 'f', 0, 0, // EXIF の印
		'M', 'M', 0, 42, 0, 0, 0, 8, // TIFF の頭：大きい桁が先、42（決まった数）、IFD0 は8バイト目から
		0, 1, // 項目は1つ
		0x01, 0x12, // 番号：向き（Orientation）
		0, 3, // 型：2バイトの数（SHORT）
		0, 0, 0, 1, // 個数：1
		0, byte(orientation), 0, 0, // 値（2バイトの数を、4バイトの欄の前半に書く）
		0, 0, 0, 0, // 次の一覧はない
	}
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:4], uint16(len(body)+2)) // 長さには、長さ自身の2バイトも入れる
	return append(seg, body...)
}

// ---- 連投の制限 ----

// 最後に画像を送った時刻（ユーザー ID → 時刻）。
// HTTP のリクエストはそれぞれ別の goroutine で同時に動くので、この map は mutex で守る。
// （部屋の Hub のように、1つの goroutine が順番に処理する「持ち主」がいないため。
// 短い読み書きだけなので、ロックで待つ時間はほとんどない）
var (
	imageUploadMu sync.Mutex
	lastImageAt   = make(map[uint]time.Time)
)

// allowImageUpload は、前に送ってから imageMinInterval たっていれば true を返し、時刻を記録する
func allowImageUpload(userID uint) bool {
	imageUploadMu.Lock()
	defer imageUploadMu.Unlock()
	if time.Since(lastImageAt[userID]) < imageMinInterval {
		return false
	}
	lastImageAt[userID] = time.Now()
	return true
}

// ---- HTTP ----

// registerImageRoutes は、画像の送信と読み込みの URL を登録する（ログインが必要なグループに入れる）
func registerImageRoutes(r *gin.RouterGroup) {
	// 画像を送る（メンバーだけ）。フォームの image に画像のファイルを入れる
	r.POST("/rooms/:id/images", func(c *gin.Context) {
		room, userID, ok := roomForMember(c)
		if !ok {
			return
		}
		if !allowImageUpload(userID) {
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "画像の送信が速すぎます。少し待ってから送ってください"})
			return
		}

		// 受け取る大きさに上限をかける（フォームの区切りなどの分、少し余裕を持たせる）。
		// 上限がないと、巨大なデータを送りつけてサーバーのメモリやディスクを使い切らせることができてしまう
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxImageBytes+64<<10)
		file, _, err := c.Request.FormFile("image")
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "画像は5MBまでです"})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": "画像を受け取れませんでした"})
			return
		}
		defer file.Close()
		// 1バイト多く読めたら、上限を超えている
		data, err := io.ReadAll(io.LimitReader(file, maxImageBytes+1))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "画像を受け取れませんでした"})
			return
		}
		if len(data) > maxImageBytes {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "画像は5MBまでです"})
			return
		}

		out, meta, err := sanitizeImage(data)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		// 部屋ごとの合計の上限。削除したメッセージ（deleted_at が入っている）の画像はファイルも消しているので数えない
		var used int64
		db.Model(&ChatMessage{}).Where("room_id = ? AND kind = ?", room.ID, "image").
			Select("COALESCE(SUM(image_size), 0)").Scan(&used)
		if used+meta.Size > maxRoomImageBytes {
			c.JSON(http.StatusBadRequest, gin.H{"error": "この部屋に保存できる画像の合計（300MB）を超えます。いらない画像を削除してから送ってください"})
			return
		}

		// ファイルの名前は推測されない文字列にする（連番だと、ほかの部屋の画像の URL を当てずっぽうで試せてしまう。
		// 読み込みのときにメンバーかどうかも確かめるので、二重の守り）
		key, err := randomHex(16)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "画像を保存できませんでした"})
			return
		}
		dir := roomImageDir(room.ID)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			log.Printf("画像のフォルダを作れませんでした: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "画像を保存できませんでした"})
			return
		}
		// いったん .tmp の名前で書き、書き終わってから本来の名前に変える
		// （書いている途中で読まれたり、途中で止まって壊れたファイルが残ったりしないように）
		path := filepath.Join(dir, key)
		if err := os.WriteFile(path+".tmp", out, 0o640); err != nil {
			log.Printf("画像を保存できませんでした: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "画像を保存できませんでした"})
			return
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			os.Remove(path + ".tmp")
			log.Printf("画像を保存できませんでした: %v", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "画像を保存できませんでした"})
			return
		}
		meta.Key = key

		// DB への保存と全員への配信は、普通のメッセージと同じく Hub の goroutine に任せる
		// （入室したときの履歴との間で、取りこぼしも二重も起きない）
		h := getOrCreateHub(room.ID)
		h.broadcast <- BroadcastMsg{UserID: userID, Username: usernameOf(userID), Kind: "image", Image: &meta}
		c.JSON(http.StatusCreated, gin.H{})
	})

	// 画像を読む（メンバーだけ）
	r.GET("/rooms/:id/images/:key", func(c *gin.Context) {
		room, _, ok := roomForMember(c)
		if !ok {
			return
		}
		key := c.Param("key")
		if !imageKeyPattern.MatchString(key) {
			c.String(http.StatusNotFound, "画像が見つかりません")
			return
		}
		// 削除したメッセージの画像は返さない（GORM は deleted_at が入った行を自動で除く）
		var m ChatMessage
		if err := db.Where("room_id = ? AND image_key = ? AND kind = ?", room.ID, key, "image").First(&m).Error; err != nil {
			c.String(http.StatusNotFound, "画像が見つかりません")
			return
		}

		// Content-Type は保存したときに確かめた種類にする（ファイルの名前に拡張子がないので、自分で付ける）
		c.Header("Content-Type", m.ImageType)
		// private：ブラウザは覚えてよいが、途中のサーバー（Cloudflare）は覚えてはいけない。
		// Cloudflare は .png などで終わる URL を自動で覚えるので、覚えられると部屋のメンバーでない人にも返ってしまう。
		// 同じ名前の画像の中身は変わらないので、ブラウザには長く（1年）覚えてもらう
		c.Header("Cache-Control", "private, max-age=31536000, immutable")
		// nosniff：ブラウザに中身から種類を推測させない（画像のふりをした HTML などとして動かさない）。
		// CSP の sandbox：万一ページとして開かれても、スクリプトなどを一切動かさない
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
		c.File(filepath.Join(roomImageDir(room.ID), key))
	})
}
