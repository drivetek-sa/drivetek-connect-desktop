//go:build windows

package config

// %ProgramData% lets every local user create files and folders, and new
// folders inherit that, so %ProgramData%\DrivetekConnect would otherwise be
// open to them: they could read tunnel configs (which hold the connected
// user's credentials), plant the machine-wide config, or create a folder the
// SYSTEM service later writes into. SecureSystemDirs closes that before the
// manager service uses the folder.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// SYSTEM and Administrators: full control. Users: read, so the UI can
	// read the machine-wide config.
	dataDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"
	// Tunnel configs hold credentials: SYSTEM and Administrators only.
	tunnelsDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	// The UI, running as the user, appends to the log the service writes.
	// Users may list the folder and create files in it (0x1200ab), and read
	// and append to files (0x12019d: read, append, write attributes and
	// extended attributes, which Go's O_APPEND asks for), but not delete,
	// rename or overwrite them. The OWNER RIGHTS entry keeps the owner of a
	// file a user created from changing its permissions.
	logsDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200ab;;;BU)(A;OIIO;0x12019d;;;BU)(A;OICI;0x1200a9;;;OW)"
)

// untrustedMarker is in the name of everything set aside.
const untrustedMarker = ".untrusted-"

// TunnelConfigDir is where the manager service writes tunnel configs for
// tunnel services to read.
func TunnelConfigDir() string {
	return filepath.Join(GetProgramDataDir(), "Tunnels")
}

// SecureSystemDirs gives %ProgramData%\DrivetekConnect, its Tunnels folder
// and its logs folder their permissions, after moving aside anything in them
// that SYSTEM or Administrators do not own. Only the manager service (SYSTEM)
// calls it, before it opens its log, so it returns what it did as notes for
// the caller to log. A problem with one entry doesn't stop the rest.
func SecureSystemDirs() (notes []string, err error) {
	var errs []error
	note := func(n string, err error) {
		if n != "" {
			notes = append(notes, n)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}

	root := GetProgramDataDir()
	note(setAsideUntrusted(root))
	if err := os.MkdirAll(root, 0o755); err != nil {
		return notes, err
	}
	if err := applyDACL(root, dataDirSDDL); err != nil {
		return notes, fmt.Errorf("restrict %s: %w", root, err)
	}

	// Users could create anything at the top level until now. Logs are
	// expected to have user-owned files, so only the folder itself is
	// checked there.
	note(setAsideUntrustedIn(root))

	tunnels, tunnelNotes, err := EnsureTunnelConfigDir()
	notes = append(notes, tunnelNotes...)
	if err != nil {
		errs = append(errs, err)
	} else {
		note(setAsideUntrustedIn(tunnels))
	}

	// Always, even after an error above: the root's DACL just reached the
	// logs folder, and without its own the UI could no longer append.
	logs := GetLogDir()
	if err := os.MkdirAll(logs, 0o755); err != nil {
		errs = append(errs, err)
	} else if err := applyDACL(logs, logsDirSDDL); err != nil {
		errs = append(errs, fmt.Errorf("restrict %s: %w", logs, err))
	}
	return notes, errors.Join(errs...)
}

// setAsideUntrustedIn sets aside each untrusted entry directly in dir,
// skipping ones already set aside, which stay untrusted and would otherwise
// be renamed again on every start.
func setAsideUntrustedIn(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var notes []string
	var errs []error
	for _, e := range entries {
		if strings.Contains(e.Name(), untrustedMarker) {
			continue
		}
		n, err := setAsideUntrusted(filepath.Join(dir, e.Name()))
		if n != "" {
			notes = append(notes, n)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return strings.Join(notes, "; "), errors.Join(errs...)
}

// EnsureTunnelConfigDir creates the Tunnels folder if needed and gives it
// SYSTEM and Administrators only access. It refuses a folder (or a parent)
// that someone else owns or that is a link.
func EnsureTunnelConfigDir() (dir string, notes []string, err error) {
	dir = TunnelConfigDir()
	for _, p := range []string{GetProgramDataDir(), dir} {
		note, err := setAsideUntrusted(p)
		if err != nil {
			return dir, notes, err
		}
		if note != "" {
			notes = append(notes, note)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return dir, notes, err
	}
	if err := applyDACL(dir, tunnelsDirSDDL); err != nil {
		return dir, notes, fmt.Errorf("restrict %s: %w", dir, err)
	}
	if trusted, _, why := pathTrusted(dir); !trusted {
		return dir, notes, fmt.Errorf("%s %s", dir, why)
	}
	return dir, notes, nil
}

// setAsideUntrusted renames path out of the way when it exists but SYSTEM or
// Administrators do not own it, or it is a reparse point. Renaming, unlike
// deleting, never follows anything its owner put inside it.
func setAsideUntrusted(path string) (note string, err error) {
	trusted, exists, why := pathTrusted(path)
	if !exists || trusted {
		return "", nil
	}
	aside := fmt.Sprintf("%s%s%d", path, untrustedMarker, time.Now().UnixNano())
	if err := os.Rename(path, aside); err != nil {
		return "", fmt.Errorf("%s %s, and moving it aside failed: %w", path, why, err)
	}
	return fmt.Sprintf("%s %s; moved it to %s", path, why, aside), nil
}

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

// applyDACL sets path's DACL from sddl, protected from its parent's. Windows
// passes inheritable entries on to existing children.
func applyDACL(path, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
}
