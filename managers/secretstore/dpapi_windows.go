//go:build windows

package secretstore

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// dpapiDescription is the description DPAPI stores with each secrets file,
// checked when decrypting so one user's file can't stand in for another's.
func dpapiDescription(windowsSID, userID string) string {
	return fmt.Sprintf("drivetek-connect-client:%s:%s", windowsSID, userID)
}

// legacyDPAPIDescription is the description before 1.5. Files with it are
// still read, then written again with the new one (see Store.Load).
func legacyDPAPIDescription(windowsSID, userID string) string {
	return fmt.Sprintf("Pangolin:%s:%s", windowsSID, userID)
}

func encrypt(plaintext []byte, windowsSID, userID string) ([]byte, error) {
	return encryptWithDescription(plaintext, dpapiDescription(windowsSID, userID))
}

func encryptWithDescription(plaintext []byte, desc string) ([]byte, error) {
	if len(plaintext) == 0 {
		return nil, errors.New("cannot encrypt empty data")
	}
	descPtr, err := windows.UTF16PtrFromString(desc)
	if err != nil {
		return nil, err
	}

	in := windows.DataBlob{Size: uint32(len(plaintext)), Data: &plaintext[0]}
	var out windows.DataBlob
	err = windows.CryptProtectData(&in, descPtr, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))

	ciphertext := make([]byte, out.Size)
	copy(ciphertext, unsafe.Slice(out.Data, out.Size))
	return ciphertext, nil
}

// decrypt returns the plaintext, and whether the file has the description
// from before 1.5 and should be written again.
func decrypt(ciphertext []byte, windowsSID, userID string) ([]byte, bool, error) {
	if len(ciphertext) == 0 {
		return nil, false, errors.New("cannot decrypt empty data")
	}
	expectedDesc := dpapiDescription(windowsSID, userID)
	legacy := false

	in := windows.DataBlob{Size: uint32(len(ciphertext)), Data: &ciphertext[0]}
	var out windows.DataBlob
	var descPtr *uint16
	err := windows.CryptUnprotectData(&in, &descPtr, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	if err != nil {
		return nil, false, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	if descPtr != nil {
		defer windows.LocalFree(windows.Handle(unsafe.Pointer(descPtr)))
		actualDesc := windows.UTF16PtrToString(descPtr)
		switch actualDesc {
		case expectedDesc:
		case legacyDPAPIDescription(windowsSID, userID):
			legacy = true
		default:
			return nil, false, fmt.Errorf("dpapi description mismatch")
		}
	}

	plaintext := make([]byte, out.Size)
	copy(plaintext, unsafe.Slice(out.Data, out.Size))
	return plaintext, legacy, nil
}
