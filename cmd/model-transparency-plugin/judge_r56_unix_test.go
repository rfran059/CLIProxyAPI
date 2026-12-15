//go:build !windows

package main

import "syscall"

func mkFifo56(path string) error {
	return syscall.Mkfifo(path, 0o600)
}
