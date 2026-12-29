package main

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

// The local login keychain supports file-based ACLs for this ad-hoc signed
// helper. Do not search all keychains, sync to iCloud, change an existing
// item's ACL, or let a background lookup open an authorization dialog.
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
enum { historyLocked = 1 };
enum { loginRead, loginAdd, loginAuthorize };
static OSStatus historyLoginItem(const char *path, const char *account,
                                 void *key, int operation) {
    static const char service[] = "local.sniplink.desktop.history";
    Boolean allowed = false;
    OSStatus rc = SecKeychainGetUserInteractionAllowed(&allowed);
    if (rc != errSecSuccess) return rc;
    rc = SecKeychainSetUserInteractionAllowed(false);
    if (rc != errSecSuccess) return rc;

    SecKeychainRef login = NULL;
    SecKeychainStatus flags = 0;
    rc = SecKeychainOpen(path, &login);
    if (rc == errSecSuccess && login == NULL) rc = errSecNoSuchKeychain;
    if (rc == errSecSuccess) rc = SecKeychainGetStatus(login, &flags);
    if (rc == errSecSuccess && !(flags & kSecUnlockStateStatus)) rc = historyLocked;
    // Only the explicit retry of a failed read may ask the OS for consent.
    if (rc == errSecSuccess && operation == loginAuthorize)
        rc = SecKeychainSetUserInteractionAllowed(true);
    if (rc == errSecSuccess) {
        if (operation == loginAdd) {
            rc = SecKeychainAddGenericPassword(login, sizeof(service)-1, service,
                    (UInt32)strlen(account), account, 32, key, NULL);
        } else {
            UInt32 length = 0;
            void *data = NULL;
            rc = SecKeychainFindGenericPassword(login, sizeof(service)-1, service,
                    (UInt32)strlen(account), account, &length, &data, NULL);
            if (rc == errSecSuccess) {
                if (data && length == 32) memcpy(key, data, 32);
                else rc = errSecDecode;
            }
            if (data) {
                memset_s(data, length, 0, length);
                SecKeychainItemFreeContent(NULL, data);
            }
        }
    }
    if (login) CFRelease(login);
    OSStatus restored = SecKeychainSetUserInteractionAllowed(allowed);
    return restored == errSecSuccess ? rc : errSecNotAvailable;
}
#pragma clang diagnostic pop
*/
import "C"

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"unsafe"
)

// The interaction policy for file-based keychains is process-wide.
var historyKeyMu sync.Mutex

const (
	historyMissing   = int(C.errSecItemNotFound)
	historyDuplicate = int(C.errSecDuplicateItem)
	historyLocked    = int(C.historyLocked)
	historyDenied    = int(C.errSecInteractionNotAllowed)
	historyCanceled  = int(C.errSecUserCanceled)
	loginRead        = int(C.loginRead)
	loginAdd         = int(C.loginAdd)
	loginAuthorize   = int(C.loginAuthorize)
)

func historyKey(dir string, create bool) ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, errors.New("无法定位本机登录钥匙串。")
	}
	login := filepath.Join(home, "Library", "Keychains", "login.keychain-db")
	return loginHistoryKey(dir, create, func(account string, key []byte, op int) int {
		historyKeyMu.Lock()
		defer historyKeyMu.Unlock()
		path := C.CString(login)
		defer C.free(unsafe.Pointer(path))
		a := C.CString(account)
		defer C.free(unsafe.Pointer(a))
		return int(C.historyLoginItem(path, a, unsafe.Pointer(&key[0]), C.int(op)))
	})
}

// Never replace an existing key, including items restricted to an older app
// signature. After opt-in, read back through the same noninteractive ACL path.
func loginHistoryKey(dir string, create bool, access func(string, []byte, int) int) ([]byte, error) {
	path, err := filepath.Abs(dir)
	if err != nil || dir == "" {
		return nil, errors.New("无法定位剪贴板历史目录。")
	}
	hash := sha256.Sum256([]byte(path))
	account := hex.EncodeToString(hash[:])
	key := make([]byte, 32)
	rc := access(account, key, loginRead)
	if rc == historyMissing && create {
		rand.Read(key)
		rc = access(account, key, loginAdd)
		clear(key)
		if rc == 0 || rc == historyDuplicate {
			rc = access(account, key, loginRead)
		}
	}
	if rc == 0 {
		return key, nil
	}
	clear(key)
	if !create {
		switch rc {
		case historyDenied, C.errSecInteractionRequired, C.errSecAuthFailed, C.errSecNoAccessForItem:
			return nil, &historyAccessPrompt{retry: func() ([]byte, error) {
				buf := make([]byte, 32)
				if result := access(account, buf, loginAuthorize); result != 0 {
					clear(buf)
					return nil, historyLoginError(result)
				}
				return buf, nil
			}}
		}
	}
	return nil, historyLoginError(rc)
}

func historyLoginError(rc int) error {
	switch rc {
	case historyMissing:
		return errors.New("登录钥匙串中找不到剪贴板历史密钥。")
	case historyLocked:
		return errors.New("登录钥匙串已锁定，请解锁后重试。")
	case historyCanceled:
		return errors.New("已取消授权，原有历史已保留。可点「开启历史记录」重试。")
	case historyDenied, C.errSecInteractionRequired, C.errSecAuthFailed, C.errSecMissingEntitlement, C.errSecNoAccessForItem:
		return errors.New("当前版本无权读取剪贴板历史密钥，请检查登录钥匙串中该项目的访问权限。")
	case C.errSecReadOnly:
		return errors.New("登录钥匙串为只读，无法保存剪贴板历史密钥。")
	case C.errSecDecode:
		return errors.New("登录钥匙串中的剪贴板历史密钥格式错误。")
	default:
		return errors.New("无法访问本机登录钥匙串，请检查钥匙串是否可用。")
	}
}
