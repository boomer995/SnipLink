package main

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

// The wire-independent DROPFILES codec runs in Mac CI without touching
// either system's actual clipboard.
func TestWinDropUnicode(t *testing.T) {
	paths := []string{"C:\\文档\\春天 🌷.txt", "d:\\工作\\截图 01.png"}
	data := winEncodeDrop(paths)
	want := []byte{
		20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0,
		'C', 0, ':', 0, '\\', 0, 'x', 0, 0, 0, 0, 0,
	}
	if !bytes.Equal(winEncodeDrop([]string{"C:\\x"}), want) {
		t.Fatal("DROPFILES layout or UTF-16 termination is incompatible with Explorer")
	}
	if got := winDecodeDrop(data); !slices.Equal(got, paths) {
		t.Fatalf("multi-file Unicode roundtrip: %q", got)
	}
	// Non-trivial pFiles offset, arbitrary point / fNC and allocator padding.
	padded := append([]byte{}, data[:20]...)
	padded = append(padded, 255, 255, 0, 0)
	padded = append(padded, data[20:]...)
	padded = append(padded, 7, 8, 9)
	padded[0], padded[4], padded[12] = 24, 1, 1
	if got := winDecodeDrop(padded); !slices.Equal(got, paths) {
		t.Fatalf("padded list: %q", got)
	}
}

func TestWinDropInvalid(t *testing.T) {
	valid := winEncodeDrop([]string{"C:\\a", "D:\\b"})
	for i := range valid {
		if winDecodeDrop(valid[:i]) != nil {
			t.Fatalf("accepted truncated list: %d bytes", i)
		}
	}
	for _, tc := range []struct {
		offset int
		value  uint32
	}{
		{0, 0}, {0, 19}, {0, 21}, {0, 0xffffffff}, {16, 0},
		{20, 0}, {26, 0xd800}, {26, 0xdc00}, {30, '1'},
	} {
		bad := bytes.Clone(valid)
		binary.LittleEndian.PutUint32(bad[tc.offset:], tc.value)
		if winDecodeDrop(bad) != nil {
			t.Fatalf("accepted offset %d / value %x", tc.offset, tc.value)
		}
	}
	for _, path := range []string{
		"", "a", "C:foo", "C:\\", "C:\\foo\\..\\bar", "C:\\foo\\.\\bar",
		"C:\\a:b", "C:\\foo. ", "C:\\foo.", "C:\\bad\x00file", "C:\\a/../b",
		"\\\\server\\share\\a", "\\\\?\\C:\\foo", "\\\\.\\x", "C:\\a\\\\b", "1:\\x",
		"C:\\bad\xff", "X:\\" + strings.Repeat("a", 32764),
	} {
		if winEncodeDrop([]string{"C:\\ok", path}) != nil {
			t.Errorf("accepted invalid path of length %d", len(path))
		}
	}
	if winEncodeDrop(nil) != nil || winDecodeDrop(make([]byte, winDropLimit+1)) != nil {
		t.Fatal("accepted empty list or oversized buffer")
	}
	many := slices.Repeat([]string{"C:\\x"}, maxFileItems)
	limit := winEncodeDrop(many)
	if len(winDecodeDrop(limit)) != maxFileItems || winEncodeDrop(append(many, "C:\\y")) != nil {
		t.Fatal("incorrect outbound list count limit")
	}
	if winDecodeDrop(append(limit[:len(limit)-2], valid[20:]...)) != nil {
		t.Fatal("accepted oversized inbound list")
	}
}

func TestWinDropCopyEffect(t *testing.T) {
	for _, effect := range []uint32{0, 1, 2, 4, 5} {
		if got := winAllowsCopy(binary.LittleEndian.AppendUint32(nil, effect)); got != (effect == 1 || effect == 5) {
			t.Errorf("unexpected Explorer drop effect: %d", effect)
		}
	}
	if winAllowsCopy([]byte{1}) {
		t.Fatal("accepted truncated drop effect")
	}
}
