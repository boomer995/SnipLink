package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	"image/png"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

const (
	cfDIB         = 8
	cfUnicodeText = 13
	cfHDrop       = 15
	cfDIBV5       = 17
)

var (
	clipUser         = syscall.NewLazyDLL("user32.dll")
	clipKernel       = syscall.NewLazyDLL("kernel32.dll")
	winRegister      = clipUser.NewProc("RegisterClipboardFormatW")
	winSequence      = clipUser.NewProc("GetClipboardSequenceNumber")
	winCreateWindow  = clipUser.NewProc("CreateWindowExW")
	winDestroyWindow = clipUser.NewProc("DestroyWindow")
	winOpen          = clipUser.NewProc("OpenClipboard")
	winClose         = clipUser.NewProc("CloseClipboard")
	winAvailable     = clipUser.NewProc("IsClipboardFormatAvailable")
	winGet           = clipUser.NewProc("GetClipboardData")
	winEmpty         = clipUser.NewProc("EmptyClipboard")
	winSet           = clipUser.NewProc("SetClipboardData")
	winAlloc         = clipKernel.NewProc("GlobalAlloc")
	winFree          = clipKernel.NewProc("GlobalFree")
	winSize          = clipKernel.NewProc("GlobalSize")
	winLock          = clipKernel.NewProc("GlobalLock")
	winUnlock        = clipKernel.NewProc("GlobalUnlock")
	winCopy          = clipKernel.NewProc("RtlMoveMemory")
	winDriveType     = clipKernel.NewProc("GetDriveTypeW")
)

type winBoard struct {
	png, exclude, ignore, history, cloud, dropEffect uintptr
}

func openClipboard() (clipboard, error) {
	b := new(winBoard)
	for name, format := range map[string]*uintptr{
		"PNG": &b.png,
		"ExcludeClipboardContentFromMonitorProcessing": &b.exclude,
		"Clipboard Viewer Ignore":                      &b.ignore,
		"CanIncludeInClipboardHistory":                 &b.history,
		"CanUploadToCloudClipboard":                    &b.cloud,
		"Preferred DropEffect":                         &b.dropEffect,
	} {
		w, _ := syscall.UTF16PtrFromString(name)
		id, _, err := winRegister.Call(uintptr(unsafe.Pointer(w)))
		if id == 0 {
			return nil, err
		}
		*format = id
	}
	return b, nil
}

func (*winBoard) Close() {}

func (*winBoard) Revision() uint64 {
	seq, _, _ := winSequence.Call()
	return uint64(uint32(seq))
}

func acquireWindowsClipboard(owner uintptr) error {
	deadline := time.Now().Add(160 * time.Millisecond)
	for {
		ok, _, err := winOpen.Call(owner)
		if ok != 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(8 * time.Millisecond)
	}
}

func winHas(format uintptr) bool {
	ok, _, _ := winAvailable.Call(format)
	return ok != 0
}

// The clipboard owns this handle. Copy within the lock, then do any expensive
// conversion after CloseClipboard so other apps can copy and paste meanwhile.
func winBytes(format uintptr, limit int) []byte {
	h, _, _ := winGet.Call(format)
	if h == 0 {
		return nil
	}
	size, _, _ := winSize.Call(h)
	if size == 0 || size > uintptr(limit) {
		return nil
	}
	p, _, _ := winLock.Call(h)
	if p == 0 {
		return nil
	}
	defer winUnlock.Call(h)
	data := make([]byte, size)
	winCopy.Call(uintptr(unsafe.Pointer(&data[0])), p, size)
	return data
}

func (b *winBoard) snapshot() (uintptr, []byte, error) {
	if err := acquireWindowsClipboard(0); err != nil {
		return 0, nil, err
	}
	defer winClose.Call()
	if winHas(b.exclude) || winHas(b.ignore) {
		return 0, nil, nil
	}
	for _, f := range []uintptr{b.cloud, b.history} {
		if winHas(f) {
			d := winBytes(f, 4096)
			if len(d) < 4 || binary.LittleEndian.Uint32(d) != 1 {
				return 0, nil, nil
			}
		}
	}
	// Explorer can advertise a thumbnail and a text representation alongside
	// CF_HDROP. Never fall through to either when a file list is present.
	if winHas(cfHDrop) {
		if winHas(b.dropEffect) && !winAllowsCopy(winBytes(b.dropEffect, 4096)) {
			return 0, nil, nil // A cut or link operation is local only.
		}
		data := winBytes(cfHDrop, winDropLimit)
		if len(data) == 0 {
			return 0, nil, errFrame
		}
		return cfHDrop, data, nil
	}
	// GlobalSize can include allocator padding. Only transmit through the PNG
	// IEND chunk or the UTF-16 terminator, never the entire allocation.
	if winHas(b.png) {
		if d := winPNGBytes(winBytes(b.png, maxPNG+4096)); d != nil {
			return b.png, d, nil
		}
	}
	for _, f := range []uintptr{cfDIB, cfDIBV5} {
		if winHas(f) {
			if d := winBytes(f, 4*maxPixels+16384); d != nil {
				return f, d, nil
			}
		}
	}
	if winHas(cfUnicodeText) {
		return cfUnicodeText, winBytes(cfUnicodeText, 4*maxText+4096), nil
	}
	return 0, nil, nil
}

func (b *winBoard) Read() (clip, error) {
	f, data, err := b.snapshot()
	if err != nil || len(data) == 0 {
		return clip{}, err
	}
	switch f {
	case cfHDrop:
		paths := winDecodeDrop(data)
		if len(paths) == 0 {
			return clip{}, errFrame
		}
		// A drive-letter path can still be a mapped network share. Check
		// once per volume, outside the system clipboard lock.
		seen := make(map[string]bool)
		for _, path := range paths {
			root := path[:3]
			if !seen[root] {
				if !localVolume(path) {
					return clip{}, errFrame
				}
				seen[root] = true
			}
		}
		return fileClip(paths)
	case b.png:
		return clip{Kind: kindPNG, Data: data}, nil
	case cfDIB, cfDIBV5:
		return winReadDIB(data)
	case cfUnicodeText:
		return winReadText(data), nil
	}
	return clip{}, nil
}

type winBlock struct {
	format uintptr
	data   []byte
	handle uintptr
}

func (b *winBoard) blocks(c clip) ([]winBlock, error) {
	// Do not let a received item be uploaded a second time by Windows cloud
	// clipboard, replayed by clipboard history, or reflected by another poll.
	blocks := []winBlock{{format: b.exclude, data: []byte{1, 0, 0, 0}}}
	switch c.Kind {
	case kindFiles:
		paths, err := filePaths(c)
		if err != nil {
			return nil, err
		}
		data := winEncodeDrop(paths)
		if data == nil {
			return nil, errFrame
		}
		// DROPEFFECT_COPY. Never let Explorer move the cached originals.
		blocks = append(blocks, winBlock{format: b.dropEffect, data: []byte{1, 0, 0, 0}}, winBlock{format: cfHDrop, data: data})
	case kindText:
		data := winEncodeText(c.Data)
		if data == nil {
			return nil, errors.New("invalid clipboard text")
		}
		blocks = append(blocks, winBlock{format: cfUnicodeText, data: data})
	case kindPNG:
		dib, err := winMakeDIB(c.Data)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, winBlock{format: b.png, data: c.Data}, winBlock{format: cfDIB, data: dib})
	default:
		return nil, errors.New("unsupported clipboard type")
	}
	return blocks, nil
}

func (b *winBoard) Write(c clip) (uint64, error) {
	blocks, err := b.blocks(c)
	if err != nil {
		return 0, err
	}
	// Prepare all movable handles before replacing any local content.
	defer func() {
		for _, block := range blocks {
			if block.handle != 0 {
				winFree.Call(block.handle)
			}
		}
	}()
	for i := range blocks {
		block := &blocks[i]
		n := uintptr(len(block.data))
		const gmemMoveableZeroInit = 0x42
		h, _, err := winAlloc.Call(gmemMoveableZeroInit, n)
		if h == 0 {
			return 0, err
		}
		block.handle = h
		p, _, err := winLock.Call(h)
		if p == 0 {
			return 0, err
		}
		winCopy.Call(p, uintptr(unsafe.Pointer(&block.data[0])), n)
		winUnlock.Call(h)
	}

	// EmptyClipboard requires a non-NULL owner for SetClipboardData. The
	// formats are fully rendered, so the message-only window can be destroyed
	// immediately after CloseClipboard and needs no long-lived message pump.
	class, _ := syscall.UTF16PtrFromString("STATIC")
	const hwndMessage = ^uintptr(2)
	owner, _, err := winCreateWindow.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if owner == 0 {
		return 0, err
	}
	defer winDestroyWindow.Call(owner)
	if err := acquireWindowsClipboard(owner); err != nil {
		return 0, err
	}
	defer winClose.Call()
	if ok, _, err := winEmpty.Call(); ok == 0 {
		return 0, err
	}
	for i, block := range blocks {
		if h, _, err := winSet.Call(block.format, block.handle); h == 0 {
			return b.Revision(), err
		}
		blocks[i].handle = 0 // Windows now owns the memory.
	}
	// Sample while locked. A post-close sample could swallow a local copy
	// made immediately afterwards. The exclusion marker also filters any
	// later revision changes caused by Windows synthesizing other formats.
	return b.Revision(), nil
}

func winReadText(data []byte) clip {
	units := make([]uint16, 0, len(data)/2)
	for len(data) >= 2 {
		u := binary.LittleEndian.Uint16(data)
		if u == 0 {
			s := strings.ReplaceAll(string(utf16.Decode(units)), "\r\n", "\n")
			if len(s) == 0 || len(s) > maxText {
				return clip{}
			}
			return clip{Kind: kindText, Data: []byte(s)}
		}
		units = append(units, u)
		data = data[2:]
	}
	return clip{} // Untrusted, unterminated CF_UNICODETEXT.
}

func winEncodeText(data []byte) []byte {
	if len(data) == 0 || len(data) > maxText || !utf8.Valid(data) || bytes.IndexByte(data, 0) != -1 {
		return nil
	}
	s := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n", "\r\n")
	units := utf16.Encode([]rune(s))
	out := make([]byte, 2*(len(units)+1))
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:], u)
	}
	return out
}

func winImageSize(w, h int) bool {
	return w > 0 && h > 0 && w <= 65535 && h <= 65535 && w <= maxPixels/h
}

func winPNGBytes(data []byte) []byte {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || !winImageSize(cfg.Width, cfg.Height) {
		return nil
	}
	for pos := 8; pos+12 <= len(data); {
		n := int(binary.BigEndian.Uint32(data[pos:]))
		if n < 0 || n > len(data)-pos-12 || pos+12+n > maxPNG {
			return nil
		}
		if n == 0 && string(data[pos+4:pos+8]) == "IEND" {
			return data[:pos+12]
		}
		pos += n + 12
	}
	return nil
}

// Stop encoding high-entropy bitmaps as soon as they exceed the wire limit.
type winPNGBuffer struct{ bytes.Buffer }

var errWinPNGTooLarge = errors.New("clipboard image exceeds PNG limit")

func (w *winPNGBuffer) Write(data []byte) (int, error) {
	if len(data) > maxPNG-w.Len() {
		return 0, errWinPNGTooLarge
	}
	return w.Buffer.Write(data)
}

// SnipLite writes 32-bit bottom-up BI_RGB. Also accept padded 24-bit rows,
// top-down DIBs and the usual BGR[A] masks in BITMAPV4HEADER/BITMAPV5HEADER.
func winReadDIB(d []byte) (clip, error) {
	if len(d) < 40 {
		return clip{}, nil
	}
	le := binary.LittleEndian
	header := int(le.Uint32(d))
	if (header != 40 && header != 108 && header != 124) || header > len(d) {
		return clip{}, nil
	}
	w, h := int(int32(le.Uint32(d[4:]))), int(int32(le.Uint32(d[8:])))
	bottomUp := h > 0
	if h < 0 {
		h = -h
	}
	bits := le.Uint16(d[14:])
	if !winImageSize(w, h) || le.Uint16(d[12:]) != 1 || (bits != 24 && bits != 32) || le.Uint32(d[32:]) != 0 {
		return clip{}, nil
	}
	alpha := false
	switch le.Uint32(d[16:]) {
	case 0: // BI_RGB ignores the reserved high byte.
	case 3: // BI_BITFIELDS
		if bits != 32 || len(d) < 52 || le.Uint32(d[40:]) != 0xff0000 || le.Uint32(d[44:]) != 0xff00 || le.Uint32(d[48:]) != 0xff {
			return clip{}, nil
		}
		if header == 40 {
			header += 12
		} else {
			alpha = le.Uint32(d[52:]) == 0xff000000
		}
	default:
		return clip{}, nil
	}
	step := int(bits / 8)
	stride := (step*w + 3) &^ 3
	if stride > (len(d)-header)/h {
		return clip{}, nil
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := y
		if bottomUp {
			row = h - 1 - y
		}
		src := d[header+row*stride:][:stride]
		dst := img.Pix[y*img.Stride:][:img.Stride]
		for x := 0; x < w; x++ {
			i, j := x*step, x*4
			dst[j], dst[j+1], dst[j+2], dst[j+3] = src[i+2], src[i+1], src[i], 255
			if alpha {
				dst[j+3] = src[i+3]
			}
		}
	}
	var buf winPNGBuffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		if errors.Is(err, errWinPNGTooLarge) {
			return clip{}, nil
		}
		return clip{}, err
	}
	return clip{Kind: kindPNG, Data: buf.Bytes()}, nil
}

// Keep the original PNG for transparency and high bit depth. Legacy DIB
// consumers receive an opaque, white-backed 32-bit bitmap for compatibility.
func winMakeDIB(data []byte) ([]byte, error) {
	if len(data) > maxPNG || len(winPNGBytes(data)) != len(data) || len(data) == 0 {
		return nil, errors.New("invalid clipboard image")
	}
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	out := make([]byte, 40+4*w*h)
	le := binary.LittleEndian
	le.PutUint32(out, 40)
	le.PutUint32(out[4:], uint32(w))
	le.PutUint32(out[8:], uint32(h))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(len(out)-40))
	row := image.NewRGBA(image.Rect(0, 0, w, 1))
	for y := 0; y < h; y++ {
		draw.Draw(row, row.Rect, image.White, image.Point{}, draw.Src)
		draw.Draw(row, row.Rect, src, image.Pt(0, y), draw.Over)
		dst := out[40+(h-1-y)*4*w:][:4*w]
		for i := 0; i < len(dst); i += 4 {
			dst[i], dst[i+1], dst[i+2], dst[i+3] = row.Pix[i+2], row.Pix[i+1], row.Pix[i], 255
		}
	}
	return out, nil
}
