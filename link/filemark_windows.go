package main

import (
	"errors"
	"os"
)

// Keep Windows' usual attachment checks when the user pastes a received
// file from the local cache into a folder on NTFS.
func markReceived(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file")
	}
	return os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600)
}
