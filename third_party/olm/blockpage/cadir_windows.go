//go:build windows

package blockpage

import (
	"golang.org/x/sys/windows"
)

// pathTrusted reports whether path is owned by SYSTEM or Administrators and
// is not a reparse point (a junction or symlink).
func pathTrusted(path string) (trusted, exists bool, why string) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, true, "has an invalid name"
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		if err == windows.ERROR_FILE_NOT_FOUND || err == windows.ERROR_PATH_NOT_FOUND {
			return false, false, ""
		}
		return false, true, "cannot be checked: " + err.Error()
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false, true, "is a reparse point"
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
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

// restrictParentDir gives the CA folder's parent the same SYSTEM and
// Administrators only access as the folder.
func restrictParentDir(dir string) error {
	return restrictDir(dir)
}
