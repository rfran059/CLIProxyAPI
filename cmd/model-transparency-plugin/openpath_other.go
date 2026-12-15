//go:build !windows

package main

import (
	"os"
	"syscall"
)

// openNoBlockRead opens without waiting on FIFOs and without
// following a final-component symlink (O_NOFOLLOW).
func openNoBlockRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}

// openNoBlockWrite opens for write without O_TRUNC; caller verifies
// the handle, then truncates explicitly.
func openNoBlockWrite(path string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, mode)
}

// openNoBlockReadWrite opens read/write, nonblocking, no-follow.
func openNoBlockReadWrite(path string, mode os.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, mode)
}
