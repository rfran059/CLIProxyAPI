//go:build !windows

package main

import "syscall"

func mkFifo55(path string) error {
	return syscall.Mkfifo(path, 0o600)
}
