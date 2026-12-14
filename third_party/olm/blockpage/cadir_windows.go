//go:build windows

package blockpage

import (
	"errors"

	"golang.org/x/sys/windows"
)

// pathTrusted reports whether path is owned by SYSTEM or Administrators and
// is not a reparse point (a junction or symlink) or a file with more than
// one name (a hard link). Drivetek: it checks what path names, through one
// handle, never what it links to.
func pathTrusted(path string) (trusted, exists bool, why string) {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, false, ""
		}
		return false, true, "cannot be checked: " + err.Error()
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return false, true, "cannot be checked: " + err.Error()
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false, true, "is a reparse point"
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 && info.NumberOfLinks > 1 {
		return false, true, "is a hard link to another file"
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false, true, "has an unreadable owner: " + err.Error()
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return false, true, "has no owner"
	}
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return true, true, ""
	}
	return false, true, "is not owned by SYSTEM or Administrators"
}

// openNoFollow opens path itself, not what it links to; folders open too.
// Reading attributes and the owner isn't blocked by how others share it.
func openNoFollow(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// restrictParentDir gives the CA folder's parent the same SYSTEM and
// Administrators only access as the folder.
func restrictParentDir(dir string) error {
	return restrictDir(dir)
}
