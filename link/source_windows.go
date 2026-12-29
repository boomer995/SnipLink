package main

import (
	"os"
	"syscall"
	"unsafe"
)

func regularSource(info os.FileInfo) bool {
	infoWin, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && infoWin.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func localVolume(path string) bool {
	if !winDropPath(path) {
		return false
	}
	root, _ := syscall.UTF16PtrFromString(path[:3])
	drive, _, _ := winDriveType.Call(uintptr(unsafe.Pointer(root)))
	switch drive {
	case 2, 3, 5, 6: // Removable, fixed, CD-ROM, RAM disk.
		return true
	default:
		return false
	}
}

func openSource(path string) (*os.File, error) { return os.Open(path) }
