package main

/*
#include <sys/mount.h>
*/
import "C"

import (
	"os"
	"syscall"
)

func regularSource(info os.FileInfo) bool { return info.Mode()&os.ModeSymlink == 0 }

// Finder represents mounted remote shares as ordinary absolute paths.
// Check before announcing the filename and recheck the actual opened file.
func localVolume(path string) bool {
	var fs syscall.Statfs_t
	return syscall.Statfs(path, &fs) == nil && fs.Flags&C.MNT_LOCAL != 0
}

func openSource(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	var fs syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &fs) != nil || fs.Flags&C.MNT_LOCAL == 0 {
		f.Close()
		return nil, os.ErrPermission
	}
	return f, nil
}
