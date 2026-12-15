//go:build windows

package main

import "errors"

func mkFifo56(path string) error {
	return errors.New("unsupported on windows")
}
