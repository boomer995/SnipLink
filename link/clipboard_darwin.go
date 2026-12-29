package main

/*
#cgo LDFLAGS: -framework AppKit -framework ImageIO -framework CoreGraphics -framework CoreFoundation
#include <stdint.h>
#include <stdlib.h>
uint64_t boardRevision(const char *name);
int readBoard(const char *name, void **out, int *size, int paste, int maxFiles);
uint64_t writeBoard(const char *name,int kind, const void *bytes, size_t size, int remote);
void releaseTestBoard(const char *name);
*/
import "C"
import (
	"bytes"
	"errors"
	"image/png"
	"unsafe"
)

type macBoard struct{ name *C.char }

func openClipboard() (clipboard, error) { return &macBoard{}, nil }

// Integration tests use unique, isolated pasteboards, never the user's general one.
func testBoard(id string) *macBoard {
	if id == "" {
		panic("test pasteboard must have a name")
	}
	return &macBoard{name: C.CString(id)}
}
func (b *macBoard) Close() {
	if b.name != nil {
		C.releaseTestBoard(b.name)
		C.free(unsafe.Pointer(b.name))
	}
}
func (b *macBoard) Revision() uint64    { return uint64(C.boardRevision(b.name)) }
func (b *macBoard) Read() (clip, error) { return b.read(0) }
func (b *macBoard) read(paste C.int) (clip, error) {
	var ptr unsafe.Pointer
	var size C.int
	kind := C.readBoard(b.name, &ptr, &size, paste, maxFileItems)
	if kind < 0 {
		return clip{}, errors.New("pasteboard unreadable or too large")
	}
	if kind == 0 {
		return clip{}, nil
	}
	defer C.free(ptr)
	v := clip{byte(kind), C.GoBytes(ptr, size)}
	if v.Kind == kindFiles {
		if _, err := filePaths(v); err != nil {
			return clip{}, err
		}
	}
	return v, nil
}
func (b *macBoard) Write(v clip) (uint64, error) { return b.put(v, 1) }
func (b *macBoard) put(v clip, remote C.int) (uint64, error) {
	if v.Kind == kindFiles {
		if _, err := filePaths(v); err != nil {
			return 0, err
		}
	} else if !v.valid() {
		return 0, errFrame
	}
	if v.Kind == kindPNG {
		if _, err := png.Decode(bytes.NewReader(v.Data)); err != nil {
			return 0, err
		}
	}
	seq := uint64(C.writeBoard(b.name, C.int(v.Kind), unsafe.Pointer(&v.Data[0]), C.size_t(len(v.Data)), remote))
	if seq == 0 {
		return 0, errors.New("pasteboard write failed")
	}
	return seq, nil
}
