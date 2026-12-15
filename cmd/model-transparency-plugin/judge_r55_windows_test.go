//go:build windows

package main

import "errors"

func mkFifo55(path string) error {
	return errors.New("unsupported on windows")
}
