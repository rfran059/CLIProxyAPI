//go:build windows

package main

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var errSymlinkRefused = errors.New("path is a symlink; refusing")

const (
	fileFlagOpenReparsePoint = 0x00200000
	// Directories (and some special files) open only with
	// BACKUP_SEMANTICS; harmless for regular files.
	fileFlagBackupSemantics = 0x02000000
)

// rejectReparseHandle fails closed when the opened handle is a
// reparse point (symlink/junction).
func rejectReparseHandle(f *os.File) error {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info); err != nil {
		return err
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errSymlinkRefused
	}
	return nil
}

// openNoFollowWin opens the existing final component WITHOUT
// following a reparse point, then rejects reparse handles.
func openNoFollowWin(path string, access uint32) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(
		name,
		access,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		fileFlagOpenReparsePoint|fileFlagBackupSemantics,
		0,
	)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	if err := rejectReparseHandle(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func openNoBlockRead(path string) (*os.File, error) {
	return openNoFollowWin(path, syscall.GENERIC_READ)
}

func openNoBlockWrite(path string, mode os.FileMode) (*os.File, error) {
	_ = mode
	// Write paths verify content through the same handle.
	return openNoFollowWin(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE)
}

func openNoBlockReadWrite(path string, mode os.FileMode) (*os.File, error) {
	_ = mode
	return openNoFollowWin(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE)
}

var _ = unsafe.Pointer(nil)
