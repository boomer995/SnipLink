package main

/*
#cgo LDFLAGS: -framework CoreServices
#include <CoreServices/CoreServices.h>
#include <stdlib.h>
#include <string.h>
#include <sys/xattr.h>

// Let Launch Services set the quarantine flags and timestamp appropriate to
// the current OS. Check that this volume actually retained the attribute.
static int quarantineFile(const char *path) {
    CFURLRef url = CFURLCreateFromFileSystemRepresentation(NULL, (const UInt8 *)path, strlen(path), false);
    if (!url) return 0;
    const void *keys[] = { kLSQuarantineTypeKey, kLSQuarantineAgentNameKey };
    const void *values[] = { kLSQuarantineTypeOtherDownload, CFSTR("SnipLink") };
    CFDictionaryRef props = CFDictionaryCreate(NULL, keys, values, 2,
        &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    Boolean ok = props && CFURLSetResourcePropertyForKey(url, kCFURLQuarantinePropertiesKey, props, NULL);
    if (props) CFRelease(props);
    CFRelease(url);
    return ok && getxattr(path, "com.apple.quarantine", NULL, 0, 0, XATTR_NOFOLLOW) > 0;
}
*/
import "C"

import (
	"errors"
	"os"
	"unsafe"
)

func markReceived(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file")
	}
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if C.quarantineFile(name) == 0 {
		return errors.New("failed to quarantine received file")
	}
	return nil
}
