//go:build !windows

package main

import "os"

// createPrivateTemp creates an exclusively-owned 0600 temp file in
// dir (Unix enforcement behind writeBak's private-copy guarantee).
func createPrivateTemp(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".bak-tmp-*")
	if err != nil {
		return nil, err
	}
	// Identity-checked cleanup on chmod failure (Lstat + SameFile):
	info, _ := f.Stat()
	if errChmod := f.Chmod(0o600); errChmod != nil {
		_ = f.Close()
		if info != nil {
			if lstNow, errNow := os.Lstat(f.Name()); errNow == nil && lstNow.Mode().IsRegular() && os.SameFile(info, lstNow) {
				_ = os.Remove(f.Name())
			}
		}
		return nil, errChmod
	}
	return f, nil
}
