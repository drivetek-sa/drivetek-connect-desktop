//go:build windows

package secretstore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"golang.org/x/sys/windows"
)

var (
	advapi32                                                 = windows.NewLazySystemDLL("advapi32.dll")
	procConvertStringSecurityDescriptorToSecurityDescriptorW = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procSetFileSecurityW                                     = advapi32.NewProc("SetFileSecurityW")
)

const (
	secretsFileSuffix   = ".secrets.dpapi"
	credentialsDirName  = "Credentials"
	credentialsRootSDDL = "O:SYG:SYD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	// Administrators get full control on secret files so elevated admins can back up, delete, or fix
	// the store in Explorer without takeown/icacls. Plaintext remains DPAPI-protected for LOCAL SYSTEM.
	secretsFileSDDL = "O:SYG:SYD:PAI(A;;FA;;;SY)(A;;FA;;;BA)"
)

func credentialsRoot() string {
	return filepath.Join(config.GetProgramDataDir(), credentialsDirName)
}

func userSecretsPath(windowsSID, userID string) (string, error) {
	if err := ValidateWindowsSID(windowsSID); err != nil {
		return "", err
	}
	if err := ValidateUserID(userID); err != nil {
		return "", err
	}
	root, err := ensureCredentialsRoot()
	if err != nil {
		return "", err
	}
	userDir := filepath.Join(root, windowsSID)
	if err := ensureUserDir(userDir); err != nil {
		return "", err
	}
	path := filepath.Join(userDir, userID+secretsFileSuffix)
	if filepath.Dir(path) != userDir {
		return "", errors.New("invalid secrets path")
	}
	return path, nil
}

// ensureCredentialsRoot returns the Credentials folder, creating it if
// needed. Every call checks it, and the data folder it is in, and sets its
// permissions again (secureDir), failing rather than use a folder someone
// else could control.
func ensureCredentialsRoot() (string, error) {
	// The manager service secured this at startup (config.SecureSystemDirs).
	if err := checkDir(config.GetProgramDataDir(), 0, nil); err != nil {
		return "", err
	}
	root := credentialsRoot()
	if err := os.Mkdir(root, 0); err != nil && !os.IsExist(err) {
		return "", err
	}
	return root, secureDir(root)
}

// ensureUserDir creates a user's folder in the Credentials folder if needed,
// and checks it and sets its permissions every time (secureDir).
func ensureUserDir(userDir string) error {
	if err := os.Mkdir(userDir, 0); err != nil && !os.IsExist(err) {
		return err
	}
	return secureDir(userDir)
}

// secureDir sets dir's owner, group and DACL from credentialsRootSDDL. It
// first checks, through the same handle, that dir is a folder, not a
// reparse point, and owned by SYSTEM or Administrators: anyone else who
// owned it could change its permissions back, and a link would take the
// secrets somewhere else.
func secureDir(dir string) error {
	sd, err := windows.SecurityDescriptorFromString(credentialsRootSDDL)
	if err != nil {
		return err
	}
	return checkDir(dir, windows.WRITE_DAC|windows.WRITE_OWNER, func(h windows.Handle) error {
		return windows.SetKernelObjectSecurity(h,
			windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, sd)
	})
}

// checkDir opens dir itself (not a link's target) with extra access on top
// of what the check needs, returns an error unless it is a folder owned by
// SYSTEM or Administrators and not a reparse point, then calls then (if
// given) with the handle.
func checkDir(dir string, access uint32, then func(windows.Handle) error) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("check %s: %w", dir, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("path is a reparse point: %s", dir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("path is not a folder: %s", dir)
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil ||
		!(owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
		return fmt.Errorf("%s is not owned by SYSTEM or Administrators", dir)
	}
	if then != nil {
		return then(h)
	}
	return nil
}

func verifyNotReparsePoint(path string, allowMissing bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if allowMissing && os.IsNotExist(err) {
			return err
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("path is a symlink: %s", path)
	}
	// Detect reparse points (junctions, etc.)
	p := windows.StringToUTF16Ptr(path)
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("path is a reparse point: %s", path)
	}
	return nil
}

func applySecurityDescriptor(path, sddl string) error {
	sddlPtr, err := windows.UTF16PtrFromString(sddl)
	if err != nil {
		return err
	}
	var sd *windows.SECURITY_DESCRIPTOR
	var sdSize uint32
	r0, _, e1 := procConvertStringSecurityDescriptorToSecurityDescriptorW.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		1,
		uintptr(unsafe.Pointer(&sd)),
		uintptr(unsafe.Pointer(&sdSize)),
	)
	if r0 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return e1
		}
		return syscall.EINVAL
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(sd)))

	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	securityInfo := uintptr(windows.OWNER_SECURITY_INFORMATION | windows.GROUP_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION)
	r0, _, e1 = procSetFileSecurityW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		securityInfo,
		uintptr(unsafe.Pointer(sd)),
		0,
	)
	if r0 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return e1
		}
		return syscall.EINVAL
	}
	return nil
}

func writeLockedDownFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := verifyNotReparsePoint(dir, false); err != nil {
		return err
	}

	var tempName [16]byte
	if _, err := rand.Read(tempName[:]); err != nil {
		return err
	}
	tempPath := filepath.Join(dir, "."+hex.EncodeToString(tempName[:])+".tmp")

	if err := os.WriteFile(tempPath, data, 0); err != nil {
		return err
	}
	if err := applySecurityDescriptor(tempPath, secretsFileSDDL); err != nil {
		os.Remove(tempPath)
		return err
	}
	// Windows: Renaming over an existing file often fails with ERROR_ACCESS_DENIED when the
	// destination has restrictive DACLs (WireGuard-style SY-only + BA delete). Remove the
	// destination first, then rename — LocalSystem owns the path and has full access.
	if err := removePathForReplace(path); err != nil {
		os.Remove(tempPath)
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		os.Remove(tempPath)
		return err
	}
	return nil
}

// removePathForReplace deletes an existing file so a temp file can be renamed into place.
func removePathForReplace(path string) error {
	_, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, e0 := windows.GetFileAttributes(pathPtr)
	if e0 == nil && attrs != windows.INVALID_FILE_ATTRIBUTES && attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
		_ = windows.SetFileAttributes(pathPtr, attrs&^windows.FILE_ATTRIBUTE_READONLY)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func readSecretsFile(path string) ([]byte, error) {
	if err := verifyNotReparsePoint(path, false); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func removeSecretsFile(path string) error {
	if err := verifyNotReparsePoint(path, true); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
