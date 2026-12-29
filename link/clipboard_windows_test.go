package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// Pure conversion tests only. Never overwrite the tester's system clipboard.
func TestWinText(t *testing.T) {
	raw := winEncodeText([]byte("中\n📎\r\n文"))
	if bytes.Count(raw, []byte{13, 0, 10, 0}) != 2 {
		t.Fatalf("CRLF encoding: %x", raw)
	}
	got := winReadText(append(raw, 1, 0, 1, 0))
	if got.Kind != kindText || string(got.Data) != "中\n📎\n文" {
		t.Fatalf("text round-trip: %q", got.Data)
	}
	if winReadText(raw[:len(raw)-2]).Kind != 0 {
		t.Fatal("accepted unterminated data")
	}
	for _, bad := range [][]byte{nil, {'a', 0, 'b'}, {255}, bytes.Repeat([]byte{'a'}, maxText+1)} {
		if winEncodeText(bad) != nil {
			t.Fatal("accepted invalid text")
		}
	}
}

func winTestPixels(t *testing.T, data []byte, want ...color.NRGBA) {
	t.Helper()
	c, err := winReadDIB(data)
	if err != nil || c.Kind != kindPNG {
		t.Fatalf("DIB to PNG failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(c.Data))
	if err != nil {
		t.Fatal(err)
	}
	w := img.Bounds().Dx()
	if w*img.Bounds().Dy() != len(want) {
		t.Fatalf("wrong bounds: %v", img.Bounds())
	}
	for i, col := range want {
		got := color.NRGBAModel.Convert(img.At(i%w, i/w)).(color.NRGBA)
		if got != col {
			t.Fatalf("pixel %d: got %v, want %v", i, got, col)
		}
	}
}

func TestWinBitmap(t *testing.T) {
	if winImageSize(65536, 1) || winImageSize(1, 65536) || winImageSize(8000, 8000) {
		t.Fatal("accepted pathological bitmap dimensions")
	}
	red := color.NRGBA{255, 0, 0, 255}
	blue := color.NRGBA{0, 0, 255, 255}
	white := color.NRGBA{255, 255, 255, 255}
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, red)
	img.SetNRGBA(1, 1, blue)
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	raw := out.Bytes()
	dib, err := winMakeDIB(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dib[40:], []byte{
		255, 255, 255, 255, 255, 0, 0, 255,
		0, 0, 255, 255, 255, 255, 255, 255,
	}) {
		t.Fatalf("unexpected bottom-up BGRA: %x", dib[40:])
	}
	dib[43] = 0 // reserved in 32-bit BI_RGB, must not turn transparent
	winTestPixels(t, dib, red, white, white, blue)
	if !bytes.Equal(winPNGBytes(append(raw, 42, 1)), raw) || winPNGBytes(raw[:len(raw)-1]) != nil {
		t.Fatal("incorrect PNG allocation bounds")
	}

	// Top-down rows, one padding byte per 24-bit pixel in a one-pixel row.
	le := binary.LittleEndian
	le.PutUint32(dib[4:], 1)
	le.PutUint32(dib[8:], 0xfffffffe)
	le.PutUint16(dib[14:], 24)
	winTestPixels(t, dib[:48], white, blue)

	// V5 bitfields with a real alpha channel.
	v5 := make([]byte, 128)
	copy(v5, dib[:40])
	le.PutUint32(v5, 124)
	le.PutUint32(v5[8:], 1)
	le.PutUint16(v5[14:], 32)
	le.PutUint32(v5[16:], 3)
	for i, mask := range []uint32{0xff0000, 0xff00, 0xff, 0xff000000} {
		le.PutUint32(v5[40+i*4:], mask)
	}
	copy(v5[124:], []byte{1, 2, 3, 128})
	winTestPixels(t, v5, color.NRGBA{3, 2, 1, 128})

	for _, bad := range [][]byte{nil, dib[:47], v5[:123], v5[:127]} {
		if c, _ := winReadDIB(bad); c.Kind != 0 {
			t.Fatal("accepted truncated DIB")
		}
	}
	le.PutUint32(v5[8:], 0x80000000)
	if c, _ := winReadDIB(v5); c.Kind != 0 {
		t.Fatal("accepted oversized DIB")
	}
}

func TestWinFileBlocks(t *testing.T) {
	board := &winBoard{exclude: 0xc001, dropEffect: 0xc002}
	paths := []string{"C:\\SnipLink\\文稿 01.txt", "C:\\SnipLink\\🌳.png"}
	v, err := fileClip(paths)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := board.blocks(v)
	if err != nil || len(blocks) != 3 {
		t.Fatalf("file blocks: %d %v", len(blocks), err)
	}
	if blocks[0].format != board.exclude || blocks[1].format != board.dropEffect ||
		!bytes.Equal(blocks[1].data, []byte{1, 0, 0, 0}) || blocks[2].format != cfHDrop ||
		!bytes.Equal(blocks[2].data, winEncodeDrop(paths)) {
		t.Fatal("missing exclusion marker, copy-only effect or file drop")
	}
	if _, err = board.blocks(clip{Kind: kindFiles, Data: []byte("corrupt")}); err == nil {
		t.Fatal("malformed file metadata would replace the clipboard")
	}
	if winDropPath("C:\\NUL") || winDropPath("C:\\COM1") {
		t.Fatal("accepted a reserved Windows device")
	}
}

func TestWinReceivedZone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "收件.txt")
	if err := os.WriteFile(path, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := markReceived(path); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path + ":Zone.Identifier"); err != nil || string(data) != "[ZoneTransfer]\r\nZoneId=3\r\n" {
		t.Fatal("missing Internet zone on received file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "unchanged" {
		t.Fatal("zone marker changed the received data")
	}
	if markReceived(dir) == nil {
		t.Fatal("accepted directory as received file")
	}
}
