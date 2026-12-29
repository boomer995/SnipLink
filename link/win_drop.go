package main

import (
	"encoding/binary"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// DROPFILES has the same 20-byte layout on Win32 and Win64. GlobalSize may
// include allocator padding beyond the double NUL. These buffers stay local.
const (
	winDropHeader = 20
	winDropLimit  = winDropHeader + 2*(maxPathData+maxFileItems+1) + 4096
)

func winAllowsCopy(data []byte) bool {
	return len(data) >= 4 && binary.LittleEndian.Uint32(data)&1 != 0
}

// Only accept rooted drive paths. Reject UNC, Win32 device namespaces,
// alternate data streams, ambiguous separators and traversal components.
func winDropPath(s string) bool {
	if len(s) < 4 || s[1] != ':' || s[2] != '\\' || !utf8.ValidString(s) {
		return false
	}
	letter := s[0] | 0x20
	if letter < 'a' || letter > 'z' || strings.ContainsAny(s[3:], "/:*?\"<>|") {
		return false
	}
	for part := range strings.SplitSeq(s[3:], "\\") {
		if part == "" || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
		for _, r := range part {
			if r < 32 {
				return false
			}
		}
	}
	// On Windows IsLocal also rejects reserved DOS devices like NUL.
	return filepath.IsLocal(s[3:])
}

func winDecodeDrop(data []byte) []string {
	le := binary.LittleEndian
	if len(data) < winDropHeader || len(data) > winDropLimit || le.Uint32(data[16:]) == 0 {
		return nil // Only Unicode Explorer drops are supported.
	}
	offset := int(le.Uint32(data))
	if offset < winDropHeader || offset >= len(data) || offset%2 != 0 {
		return nil
	}
	var paths []string
	var units []uint16
	total := 0
	for i := offset; i+1 < len(data); i += 2 {
		u := le.Uint16(data[i:])
		// Reject unpaired UTF-16 surrogates instead of silently substituting
		// U+FFFD and opening a different file.
		wantLow := len(units) > 0 && units[len(units)-1]&0xfc00 == 0xd800
		if wantLow != (u&0xfc00 == 0xdc00) {
			return nil
		}
		if u != 0 {
			if len(units) >= 32766 {
				return nil
			}
			units = append(units, u)
			continue
		}
		if len(units) == 0 {
			return paths
		}
		path := string(utf16.Decode(units))
		total += len(path)
		if len(paths) >= maxFileItems || total > maxPathData || !winDropPath(path) {
			return nil
		}
		paths = append(paths, path)
		units = units[:0]
	}
	return nil // Truncated or missing the second terminator.
}

func winEncodeDrop(paths []string) []byte {
	if len(paths) == 0 || len(paths) > maxFileItems {
		return nil
	}
	le := binary.LittleEndian
	data := make([]byte, winDropHeader)
	le.PutUint32(data, winDropHeader)
	le.PutUint32(data[16:], 1) // fWide
	total := 0
	for _, path := range paths {
		total += len(path)
		if total > maxPathData || !winDropPath(path) {
			return nil
		}
		units := utf16.Encode([]rune(path))
		if len(units) > 32766 {
			return nil
		}
		for _, u := range units {
			data = le.AppendUint16(data, u)
		}
		data = le.AppendUint16(data, 0)
	}
	return le.AppendUint16(data, 0)
}
