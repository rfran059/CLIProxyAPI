//go:build windows

package main

import "errors"

func mkFifo57(path string) error {
	return errors.New("unsupported on windows")
}
