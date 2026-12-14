package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// openLogFile opens the log for appending, creating it if needed. Users may
// create files in the logs folder, and with Developer Mode or the symbolic
// link right also links, so one could create a link under the log's name
// between the rotation's rename and this open, and have the service (SYSTEM)
// append to whatever it points to. The file is opened by handle without
// following a reparse point, and refused if it is one, a folder, or has more
// than one name (a hard link).
func openLogFile(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.FILE_APPEND_DATA|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "check", Path: path, Err: err}
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		windows.CloseHandle(h)
		return nil, fmt.Errorf("log file %s is a reparse point", path)
	case info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		windows.CloseHandle(h)
		return nil, fmt.Errorf("log file %s is a folder", path)
	case info.NumberOfLinks > 1:
		windows.CloseHandle(h)
		return nil, fmt.Errorf("log file %s is a hard link to another file", path)
	}
	return os.NewFile(uintptr(h), path), nil
}
