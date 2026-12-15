//go:build !windows

package main

import (
	"errors"
	"syscall"
)

func errnoValue(v uintptr) error { return syscall.Errno(v) }
func extractErr(err error, out *uintptr) bool {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		*out = uintptr(errno)
		return true
	}
	return false
}
