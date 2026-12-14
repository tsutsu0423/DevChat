package main

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

// testImage は、テスト用の小さな画像（幅 4、高さ 2）
func testImage() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	return img
}

// pngChunk は PNG のチャンク1つ（長さ・名前・中身・チェック用の値）を作る
func pngChunk(name string, data []byte) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(len(data)))
	b.WriteString(name)
	b.Write(data)
	crc := crc32.ChecksumIEEE(append([]byte(name), data...))
	binary.Write(&b, binary.BigEndian, crc)
	return b.Bytes()
}

// insertAfterIHDR は、PNG の IHDR（先頭の8バイトのすぐあとのチャンク）の後ろにチャンクを差し込む
func insertAfterIHDR(pngData, chunk []byte) []byte {
	ihdrEnd := 8 + 12 + 13 // 先頭8バイト ＋ IHDR（長さ4・名前4・中身13・チェック4）
	out := append([]byte{}, pngData[:ihdrEnd]...)
	out = append(out, chunk...)
	return append(out, pngData[ihdrEnd:]...)
}

func TestSanitizePNGRemovesText(t *testing.T) {
	var buf bytes.Buffer
	png.Encode(&buf, testImage())
	data := insertAfterIHDR(buf.Bytes(), pngChunk("tEXt", []byte("Comment\x00SECRET-PLACE")))

	out, meta, err := sanitizeImage(data)
	if err != nil {
		t.Fatalf("受け付けられませんでした: %v", err)
	}
	if bytes.Contains(out, []byte("SECRET-PLACE")) {
		t.Error("tEXt のチャンクが残っています")
	}
	if meta.Type != "image/png" || meta.Width != 4 || meta.Height != 2 || meta.Size != int64(len(out)) {
		t.Errorf("情報が違います: %+v", meta)
	}
	// 抜いたあとも画像として最後まで読めるか
	if _, err := png.Decode(bytes.NewReader(out)); err != nil {
		t.Errorf("抜いたあとの PNG が読めません: %v", err)
	}
}

func TestSanitizeJPEGKeepsOnlyOrientation(t *testing.T) {
	var buf bytes.Buffer
	jpeg.Encode(&buf, testImage(), nil)
	// 向き 6（右に90度回す）と、撮影場所のつもりの文字を入れた EXIF を、先頭（FF D8）のすぐあとに差し込む
	exif := orientationAPP1(6)
	exif = append(exif[:len(exif)-4], []byte("GPS-SECRET")...) // 次の一覧の欄を、余計な文字で上書きする
	binary.BigEndian.PutUint16(exif[2:4], uint16(len(exif)-2))
	data := append([]byte{0xFF, 0xD8}, exif...)
	// コメント（COM）も入れる
	data = append(data, 0xFF, 0xFE, 0, 8, 'C', 'O', 'M', '-', 'S', 'E')
	data = append(data, buf.Bytes()[2:]...)

	out, meta, err := sanitizeImage(data)
	if err != nil {
		t.Fatalf("受け付けられませんでした: %v", err)
	}
	if bytes.Contains(out, []byte("GPS-SECRET")) || bytes.Contains(out, []byte("COM-SE")) {
		t.Error("EXIF かコメントが残っています")
	}
	// 向き 6 なので、幅と高さが入れ替わる
	if meta.Type != "image/jpeg" || meta.Width != 2 || meta.Height != 4 {
		t.Errorf("情報が違います: %+v", meta)
	}
	// 作り直した EXIF に向きが入っているか
	if got := exifOrientation(out[6:]); got != 6 {
		t.Errorf("向きが %d になりました（6 のはず）", got)
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Errorf("抜いたあとの JPEG が読めません: %v", err)
	}
}

func TestSanitizeJPEGWithoutExif(t *testing.T) {
	var buf bytes.Buffer
	jpeg.Encode(&buf, testImage(), nil)

	out, meta, err := sanitizeImage(buf.Bytes())
	if err != nil {
		t.Fatalf("受け付けられませんでした: %v", err)
	}
	if meta.Width != 4 || meta.Height != 2 {
		t.Errorf("情報が違います: %+v", meta)
	}
	if bytes.Contains(out, []byte("Exif")) {
		t.Error("向きがないのに EXIF が入りました")
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Errorf("JPEG が読めません: %v", err)
	}
}

func TestSanitizeGIF(t *testing.T) {
	var buf bytes.Buffer
	gif.Encode(&buf, testImage(), nil)

	out, meta, err := sanitizeImage(buf.Bytes())
	if err != nil {
		t.Fatalf("受け付けられませんでした: %v", err)
	}
	if meta.Type != "image/gif" || !bytes.Equal(out, buf.Bytes()) {
		t.Errorf("GIF はそのまま使うはず: %+v", meta)
	}
}

func TestSanitizeRejects(t *testing.T) {
	// 画像でないもの（SVG は中にスクリプトを書けるので受け付けない）
	for _, data := range [][]byte{
		[]byte("<html><script>alert(1)</script></html>"),
		[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		{},
	} {
		if _, _, err := sanitizeImage(data); err == nil {
			t.Errorf("受け付けてしまいました: %q", data)
		}
	}

	// ファイルは小さくても、縦横がとても大きい画像（20000×20000 = 4億画素）
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], 20000)
	binary.BigEndian.PutUint32(ihdr[4:8], 20000)
	ihdr[8] = 8 // 色の深さ
	ihdr[9] = 2 // RGB
	huge := append(append([]byte{}, pngSignature...), pngChunk("IHDR", ihdr)...)
	huge = append(huge, pngChunk("IEND", nil)...)
	if _, _, err := sanitizeImage(huge); err == nil {
		t.Error("大きすぎる画像を受け付けてしまいました")
	}

	// 途中で切れた PNG
	var buf bytes.Buffer
	png.Encode(&buf, testImage())
	if _, _, err := sanitizeImage(buf.Bytes()[:buf.Len()-20]); err == nil {
		t.Error("途中で切れた PNG を受け付けてしまいました")
	}
}

func TestImageKeyPattern(t *testing.T) {
	if !imageKeyPattern.MatchString("0123456789abcdef0123456789abcdef") {
		t.Error("正しい名前を断りました")
	}
	for _, k := range []string{"../../etc/passwd", "0123456789ABCDEF0123456789ABCDEF", "abc", ""} {
		if imageKeyPattern.MatchString(k) {
			t.Errorf("おかしな名前を通しました: %q", k)
		}
	}
}
