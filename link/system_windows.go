package main

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

func openBrowser(url string) error {
	verb, _ := syscall.UTF16PtrFromString("open")
	target, _ := syscall.UTF16PtrFromString(url)
	ret, _, _ := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW").Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, 1)
	if ret <= 32 {
		return errors.New("failed to launch browser")
	}
	return nil
}
func lockExclusive(f *os.File) bool {
	var ol syscall.Overlapped
	ret, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx").Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	return ret != 0
}
func parentDone(pid int) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
		if err != nil {
			return
		}
		defer syscall.CloseHandle(h)
		syscall.WaitForSingleObject(h, syscall.INFINITE)
	}()
	return done
}

type dataBlob struct {
	Size uint32
	Data *byte
}

func dpapi(b []byte, fn string) ([]byte, error) {
	if len(b) == 0 || len(b) > 16384 {
		return nil, errors.New("invalid config")
	}
	in := dataBlob{uint32(len(b)), &b[0]}
	var out dataBlob
	ok, _, err := syscall.NewLazyDLL("crypt32.dll").NewProc(fn).Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(b)
	if ok == 0 {
		return nil, err
	}
	defer syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(out.Data))))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
func protect(b []byte) ([]byte, error)   { return dpapi(b, "CryptProtectData") }
func unprotect(b []byte) ([]byte, error) { return dpapi(b, "CryptUnprotectData") }
