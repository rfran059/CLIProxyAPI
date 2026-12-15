//go:build !windows

package main

import "syscall"

func mkFifo57(path string) error {
	return syscall.Mkfifo(path, 0o600)
}
