package main

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

var historyKeyMu sync.Mutex

// The helper holds session.lock across processes. Serialize initial opt-in
// within this process too, so concurrent callers cannot replace a new key.
// protect/unprotect use current-user DPAPI with CRYPTPROTECT_UI_FORBIDDEN.
func historyKey(dir string, create bool) ([]byte, error) {
	historyKeyMu.Lock()
	defer historyKeyMu.Unlock()
	return dpapiHistoryKey(dir, create, protect, unprotect)
}

func dpapiHistoryKey(dir string, create bool, seal, open func([]byte) ([]byte, error)) ([]byte, error) {
	if dir == "" {
		return nil, errors.New("无法定位剪贴板历史目录。")
	}
	path := filepath.Join(dir, "history.key")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		if !create {
			return nil, errors.New("找不到剪贴板历史密钥文件。")
		}
		key := make([]byte, 32)
		rand.Read(key)
		wrapped, wrapErr := seal(key)
		clear(key)
		if wrapErr != nil || len(wrapped) == 0 || len(wrapped) > 16384 {
			return nil, errors.New("Windows 无法为当前账户保护剪贴板历史密钥。")
		}
		// atomicWrite creates a private temporary file before renaming it.
		if err = atomicWrite(path, wrapped); err != nil {
			return nil, errors.New("无法写入剪贴板历史密钥，请检查目录权限。")
		}
		f, err = os.Open(path)
	}
	if err != nil {
		return nil, errors.New("无法打开剪贴板历史密钥文件，请检查访问权限。")
	}
	defer f.Close()
	wrapped, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil || len(wrapped) == 0 || len(wrapped) > 16384 {
		return nil, errors.New("剪贴板历史密钥文件无法读取或已损坏。")
	}
	key, err := open(wrapped)
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("当前 Windows 账户无法解密剪贴板历史密钥，或密钥文件已损坏。")
	}
	return key, nil
}
