//go:build windows

package config

import (
	"os"

	"golang.org/x/sys/windows"
)

// openConfigFile opens path for reading. Unless followLinks, a reparse point
// (symlink or junction) at path itself isn't followed: such a file is opened
// as the link, which readConfigFile then refuses as not regular. A folder
// can't be opened this way at all.
func openConfigFile(path string, followLinks bool) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	attrs := uint32(windows.FILE_ATTRIBUTE_NORMAL)
	if !followLinks {
		attrs |= windows.FILE_FLAG_OPEN_REPARSE_POINT
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, attrs, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
