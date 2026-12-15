//go:build windows

package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"unsafe"
)

// createPrivateTemp creates an exclusively-owned temp file in dir
// whose security descriptor grants access ONLY to the current user
// (full control for the owner SID, nobody else). This is the Windows
// enforcement behind writeBak's private-copy guarantee: Go's
// os.File.Chmod on Windows only toggles the read-only ATTRIBUTE and
// installs no DACL, so it is never treated as access evidence here.
func createPrivateTemp(dir string) (*os.File, error) {
	for attempt := 0; attempt < 64; attempt++ {
		var entropy [8]byte
		if _, errRand := rand.Read(entropy[:]); errRand != nil {
			return nil, errRand
		}
		name := filepath.Join(dir, ".bak-tmp-"+hex.EncodeToString(entropy[:]))
		f, err := createPrivateFile(name)
		if err == nil {
			return f, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
	}
	return nil, os.ErrExist
}
func createPrivateFile(name string) (*os.File, error) {
	// Owner-only DACL via SDDL: D:P(A;;FA;;;<owner-SID>) — protected
	// DACL with a single full-control ACE for the current user.
	token := windows.GetCurrentProcessToken()
	user, errUser := token.GetTokenUser()
	if errUser != nil {
		return nil, errUser
	}
	sidStr := user.User.Sid.String()
	sddl := fmt.Sprintf("D:P(A;;FA;;;%s)", sidStr)
	sd, errSD := windows.SecurityDescriptorFromString(sddl)
	if errSD != nil {
		return nil, errSD
	}
	var sa windows.SecurityAttributes
	sa.Length = uint32(unsafe.Sizeof(sa))
	sa.SecurityDescriptor = sd
	pathPtr, errUTF16 := windows.UTF16PtrFromString(name)
	if errUTF16 != nil {
		return nil, errUTF16
	}
	handle, errCreate := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // no sharing: exclusive
		&sa,
		windows.CREATE_NEW, // exclusive creation
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if errCreate != nil {
		if errCreate == windows.ERROR_FILE_EXISTS {
			return nil, fmt.Errorf("%w: %s", os.ErrExist, name)
		}
		return nil, errCreate
	}
	return os.NewFile(uintptr(handle), name), nil
}
