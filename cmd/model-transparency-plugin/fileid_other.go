//go:build !windows

package main

import (
	"os"
	"syscall"
)

// fileID renders a file identity from stat, or "" when unavailable.
func fileID(st os.FileInfo) string {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys != nil {
		return strconvDevIno(sys)
	}
	return ""
}

// fileIDHandle mirrors the Windows strong identity on Unix via fstatat
// on the open handle (dev:ino); "" when unavailable.
func fileIDHandle(f *os.File) string {
	st, errStat := f.Stat()
	if errStat != nil {
		return ""
	}
	return fileID(st)
}

func strconvDevIno(sys *syscall.Stat_t) string {
	return itoaUint(uint64(sys.Dev)) + ":" + itoaUint(uint64(sys.Ino))
}

func itoaUint(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
