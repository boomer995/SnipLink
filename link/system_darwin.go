package main

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func openBrowser(url string) error { return exec.Command("/usr/bin/open", url).Run() }
func lockExclusive(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
func parentDone(pid int) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for syscall.Kill(pid, 0) == nil {
			time.Sleep(450 * time.Millisecond)
		}
	}()
	return done
}

// atomicWrite creates a 0600 file under a 0700 user configuration directory.
func protect(b []byte) ([]byte, error)   { return b, nil }
func unprotect(b []byte) ([]byte, error) { return b, nil }
