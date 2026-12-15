//go:build windows

package main

import (
	"os"
	"strconv"
	"syscall"
)

// fileID renders a stat identity, or "" when unavailable. On Windows
// there is no inode; creation time is NOT an identity, so this returns
// "" there — recovery ownership uses fileIDHandle exclusively. (Unix:
// dev:ino from Stat_t.)
func fileID(st os.FileInfo) string {
	return ""
}

// fileIDHandle derives the strong Windows identity (volume serial + file
// index) from an open handle. Returns "" when unavailable.
func fileIDHandle(f *os.File) string {
	var info syscall.ByHandleFileInformation
	h := syscall.Handle(f.Fd())
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		return ""
	}
	return strconv.FormatUint(uint64(info.VolumeSerialNumber), 10) + ":" +
		strconv.FormatUint(uint64(info.FileIndexHigh), 10) + ":" +
		strconv.FormatUint(uint64(info.FileIndexLow), 10)
}
