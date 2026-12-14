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
	// read the machine-wide config. The OWNER RIGHTS entries (OW) leave an
	// object's owner only what the other entries give them, so owning
	// something never brings the right to change its permissions (WRITE_DAC).
	dataDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)(A;OICI;RC;;;OW)"
	// Tunnel configs hold credentials: SYSTEM and Administrators only.
	tunnelsDirSDDL  = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;RC;;;OW)"
	tunnelsFileSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;RC;;;OW)"
	// The UI, running as the user, appends to the log the service writes.
	// Users may list the folder and create files in it (0x1200ab), and read
	// and append to files (0x12019d: read, append, write attributes and
	// extended attributes, which Go's O_APPEND asks for), but not delete,
	// rename or overwrite them. The OWNER RIGHTS entry keeps the owner of a
	// file a user created from changing its permissions.
	logsDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200ab;;;BU)(A;OIIO;0x12019d;;;BU)(A;OICI;0x1200a9;;;OW)"
	// logsLockSDDL is logsDirSDDL without Users' right to create files, for
	// while the files already there are checked.
	logsLockSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;BU)(A;OIIO;0x12019d;;;BU)(A;OICI;0x1200a9;;;OW)"
	// logsFileSDDL is what a file in logs inherits from logsDirSDDL.
	logsFileSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x12019d;;;BU)(A;;0x1200a9;;;OW)"

	// UpdatesDirName is the updater's folder for a downloaded update.
	UpdatesDirName = "updates"
	// UpdatesDirSDDL is the DACL of the updates folder: SYSTEM and
	// Administrators only. The updater creates the folder with it, and the
	// manager service sets it again at startup.
	UpdatesDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	// updatesFileSDDL is what a file in updates inherits from UpdatesDirSDDL.
	updatesFileSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)"

	// blockPageDirSDDL is the DACL of the block page folder, which holds the
	// CA olm adds to the machine's trusted roots: SYSTEM and Administrators
	// only, the same entries olm gives it.
	blockPageDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

	// rootFileSDDL is the DACL of each file directly in the data folder (the
	// machine-wide config, an earlier version's config, the restart flag):
	// what such a file inherits from dataDirSDDL, set on it explicitly.
	rootFileSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)(A;;RC;;;OW)"
)

// blockPageDirName is the folder in the data folder where tunnels keep the
// DNS block page CA. olm's BlockPageDir is its "ca" folder (set in
// tunnel/build.go), so the parent olm also restricts (to SYSTEM and
// Administrators) is this folder, not the data folder, which users must be
// able to read. Like Tunnels, users can't create anything in it.
const blockPageDirName = "blockpage"

// untrustedMarker is in the name of everything set aside.
const untrustedMarker = ".untrusted-"

// TunnelConfigDir is where the manager service writes tunnel configs for
// tunnel services to read.
func TunnelConfigDir() string {
	return filepath.Join(GetProgramDataDir(), "Tunnels")
}

// SecureSystemDirs gives %ProgramData%\DrivetekConnect, the files in it, and
// its Tunnels, logs and blockpage folders their permissions (creating
// Tunnels, logs and blockpage if needed), after moving aside anything in them
// that SYSTEM or Administrators do not own. Only the manager service (SYSTEM)
// calls it, before it opens its log, so it returns what it did as notes for
// the caller to log.
//
// It fails closed: when something untrusted can't be moved aside, or a
// folder isn't owned by SYSTEM or Administrators or is a reparse point
// afterwards, it returns an error, and the service must not run. A user who
// keeps a folder they own here (say, by holding it open so it can't be
// renamed) could otherwise change its permissions and swap what's inside
// for a junction, through which SYSTEM would write and set permissions
// anywhere. Each rename is tried for about 5 s (a process that is closing
// can hold an entry briefly), and it goes on past one that still fails, so
// the error names every entry that has to be dealt with, not only the first.
//
// Permissions are set on an opened handle (setDACL), never passed on to what
// a folder already holds through Windows' inheritance propagation, so no
// link a user left behind, even set aside, is ever followed. Files in
// Tunnels, logs and updates get theirs one by one.
func SecureSystemDirs() (notes []string, err error) {
	addNote := func(n string) {
		if n != "" {
			notes = append(notes, n)
		}
	}
	var errs []error

	root := GetProgramDataDir()
	n, err := ensureTrustedDir(root)
	addNote(n)
	if err != nil {
		return notes, err
	}
	// From here users can't add anything at the top level.
	if err := setDACL(root, dataDirSDDL); err != nil {
		return notes, fmt.Errorf("restrict %s: %w", root, err)
	}
	// Users could create anything at the top level until now, the Tunnels,
	// logs and updates folders included.
	n, stuck, err := setAsideUntrustedIn(root)
	addNote(n)
	if err != nil {
		errs = append(errs, err)
	}
	// A folder of ours that is stuck has been reported already; trying it
	// again below would only repeat that.
	isStuck := func(path string) bool {
		for _, name := range stuck {
			if strings.EqualFold(name, filepath.Base(path)) {
				return true
			}
		}
		return false
	}
	// Files there (the machine-wide config, say) kept whatever DACL they
	// were created with; the root's is not passed on to them.
	n, err = secureRootFiles(root, isStuck)
	addNote(n)
	if err != nil {
		errs = append(errs, err)
	}

	tunnels, logs, updates := TunnelConfigDir(), GetLogDir(), filepath.Join(root, UpdatesDirName)
	blockPage := filepath.Join(root, blockPageDirName)
	if !isStuck(tunnels) {
		_, tunnelNotes, err := EnsureTunnelConfigDir()
		notes = append(notes, tunnelNotes...)
		if err != nil {
			errs = append(errs, err)
		}
	}
	if !isStuck(logs) {
		if err := secureLogsDir(logs, addNote); err != nil {
			errs = append(errs, err)
		}
	}
	if !isStuck(updates) {
		if err := secureUpdatesDir(updates, addNote); err != nil {
			errs = append(errs, err)
		}
	}
	if !isStuck(blockPage) {
		if err := secureBlockPageDir(blockPage, addNote); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return notes, errors.Join(errs...)
	}

	// Everything the service goes on to use must still be trusted. updates
	// may not exist yet; the updater creates it, and checks it, when needed.
	for _, p := range []string{root, tunnels, logs, blockPage} {
		if err := requireTrustedDir(p); err != nil {
			return notes, err
		}
	}
	return notes, nil
}

// secureLogsDir makes sure logs is a trusted folder and gives it, and each
// file in it, their permissions.
func secureLogsDir(logs string, addNote func(string)) error {
	n, err := ensureTrustedDir(logs)
	addNote(n)
	if err != nil {
		return err
	}
	// Users keep only what they need while the files are checked: logs is
	// expected to hold user-owned files, but not links or folders.
	if err := setDACL(logs, logsLockSDDL); err != nil {
		return fmt.Errorf("restrict %s: %w", logs, err)
	}
	n, err = secureFilesIn(logs, logsFileSDDL, false)
	addNote(n)
	if err != nil {
		return err
	}
	if err := setDACL(logs, logsDirSDDL); err != nil {
		return fmt.Errorf("restrict %s: %w", logs, err)
	}
	return nil
}

// secureUpdatesDir gives the updater's folder, when it exists, the
// permissions the updater creates it with, and each file in it SYSTEM and
// Administrators only access. A folder from an earlier version can still
// carry what it inherited from %ProgramData%, which let users add files.
// setAsideUntrustedIn has already moved it aside unless SYSTEM or
// Administrators own it.
func secureUpdatesDir(updates string, addNote func(string)) error {
	if _, exists, _ := pathTrusted(updates); !exists {
		return nil
	}
	if err := requireTrustedDir(updates); err != nil {
		return err
	}
	if err := setDACL(updates, UpdatesDirSDDL); err != nil {
		return fmt.Errorf("restrict %s: %w", updates, err)
	}
	n, err := secureFilesIn(updates, updatesFileSDDL, true)
	addNote(n)
	return err
}

// secureBlockPageDir creates the block page folder if needed, gives it
// SYSTEM and Administrators only access, and sets aside anything in it they
// don't own. olm keeps its CA in the ca folder inside and checks that, and
// what it holds, itself before using it.
//
// Before, olm kept the CA in %ProgramData%\olm\blockpage, a tree where users
// could create entries; that folder is left alone (olm's uninstall cleanup
// still takes its CA out of the trusted roots, which it finds by subject).
func secureBlockPageDir(dir string, addNote func(string)) error {
	n, err := ensureTrustedDir(dir)
	addNote(n)
	if err != nil {
		return err
	}
	if err := setDACL(dir, blockPageDirSDDL); err != nil {
		return fmt.Errorf("restrict %s: %w", dir, err)
	}
	n, _, err = setAsideUntrustedIn(dir)
	addNote(n)
	return err
}

// secureRootFiles gives each file directly in the data folder rootFileSDDL,
// through its handle, and sets aside any that is not a regular file with one
// name owned by SYSTEM or Administrators. Folders are left to the steps that
// handle each one, and entries isStuck reports have been reported already.
func secureRootFiles(root string, isStuck func(string) bool) (string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	var notes []string
	var errs []error
	for _, e := range entries {
		path := filepath.Join(root, e.Name())
		if e.IsDir() || strings.Contains(e.Name(), untrustedMarker) || isStuck(path) {
			continue
		}
		why := secureFile(path, rootFileSDDL, true)
		if why == "" {
			continue
		}
		n, err := setAside(path, why)
		if n != "" {
			notes = append(notes, n)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return strings.Join(notes, "; "), errors.Join(errs...)
}

// setAsideUntrustedIn sets aside each untrusted entry directly in dir,
// skipping ones already set aside, which stay untrusted and would otherwise
// be renamed again on every start. It goes on past an entry it can't move,
// returns the names of all such entries in stuck, and an error naming each.
func setAsideUntrustedIn(dir string) (note string, stuck []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, err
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
			stuck = append(stuck, e.Name())
			errs = append(errs, err)
		}
	}
	return strings.Join(notes, "; "), stuck, errors.Join(errs...)
}

// secureFilesIn gives each regular file directly in dir the DACL fileSDDL,
// through its handle, and sets aside everything else: reparse points, hard
// links, folders, and files it can't open to change. With ownedBySystem,
// files must also be owned by SYSTEM or Administrators. Set-aside entries
// are skipped. It goes on past an entry it can't move and returns an error
// naming each.
func secureFilesIn(dir, fileSDDL string, ownedBySystem bool) (string, error) {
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
		path := filepath.Join(dir, e.Name())
		why := secureFile(path, fileSDDL, ownedBySystem)
		if why == "" {
			continue
		}
		n, err := setAside(path, why)
		if n != "" {
			notes = append(notes, n)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return strings.Join(notes, "; "), errors.Join(errs...)
}

// secureFile sets path's DACL to fileSDDL when it is a regular file with one
// name, and (if ownedBySystem) is owned by SYSTEM or Administrators. Otherwise,
// or when that fails, it returns why.
func secureFile(path, fileSDDL string, ownedBySystem bool) (why string) {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return "cannot be opened: " + err.Error()
	}
	defer windows.CloseHandle(h)
	st, err := handleState(h)
	if err != nil {
		return "cannot be checked: " + err.Error()
	}
	switch {
	case st.reparse:
		return "is a reparse point"
	case st.dir:
		return "is a folder"
	case st.links > 1:
		return "is a hard link to another file"
	case ownedBySystem && !st.ownerTrusted:
		return "is not owned by SYSTEM or Administrators"
	}
	if err := setHandleDACL(h, fileSDDL); err != nil {
		return "cannot be restricted: " + err.Error()
	}
	return ""
}

// EnsureTunnelConfigDir creates the Tunnels folder if needed and gives it,
// and the files in it, SYSTEM and Administrators only access. It refuses a
// data folder that someone else owns or that is a link, and moves aside
// anything in Tunnels SYSTEM or Administrators didn't create.
func EnsureTunnelConfigDir() (dir string, notes []string, err error) {
	dir = TunnelConfigDir()
	if err := requireTrustedDir(GetProgramDataDir()); err != nil {
		return dir, notes, err
	}
	n, err := ensureTrustedDir(dir)
	if n != "" {
		notes = append(notes, n)
	}
	if err != nil {
		return dir, notes, err
	}
	if err := setDACL(dir, tunnelsDirSDDL); err != nil {
		return dir, notes, fmt.Errorf("restrict %s: %w", dir, err)
	}
	n, err = secureFilesIn(dir, tunnelsFileSDDL, true)
	if n != "" {
		notes = append(notes, n)
	}
	if err != nil {
		return dir, notes, err
	}
	return dir, notes, requireTrustedDir(dir)
}

// ensureTrustedDir makes sure path is a folder owned by SYSTEM or
// Administrators and not a reparse point, setting aside anything else there
// first and creating it if needed. Someone could create it between the two,
// so it checks again after, and gives up after a few tries.
func ensureTrustedDir(path string) (note string, err error) {
	var notes []string
	for range 3 {
		n, err := setAsideUntrusted(path)
		if n != "" {
			notes = append(notes, n)
		}
		if err != nil {
			return strings.Join(notes, "; "), err
		}
		if err := os.Mkdir(path, 0o755); err != nil && !os.IsExist(err) {
			return strings.Join(notes, "; "), err
		}
		if requireTrustedDir(path) == nil {
			return strings.Join(notes, "; "), nil
		}
	}
	return strings.Join(notes, "; "), requireTrustedDir(path)
}

// requireTrustedDir returns an error unless path is a folder owned by SYSTEM
// or Administrators and not a reparse point.
func requireTrustedDir(path string) error {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return fmt.Errorf("%s cannot be checked: %w", path, err)
	}
	defer windows.CloseHandle(h)
	st, err := handleState(h)
	switch {
	case err != nil:
		return fmt.Errorf("%s cannot be checked: %w", path, err)
	case st.reparse:
		return fmt.Errorf("%s is a reparse point", path)
	case !st.dir:
		return fmt.Errorf("%s is not a folder", path)
	case !st.ownerTrusted:
		return fmt.Errorf("%s is not owned by SYSTEM or Administrators", path)
	}
	return nil
}

// setAsideUntrusted renames path out of the way when it exists but SYSTEM or
// Administrators do not own it, or it is a reparse point or a hard link.
// Renaming, unlike deleting, never follows anything its owner put inside it.
func setAsideUntrusted(path string) (note string, err error) {
	trusted, exists, why := pathTrusted(path)
	if !exists || trusted {
		return "", nil
	}
	return setAside(path, why)
}

// setAside renames path to <path>.untrusted-<time>, saying why in the note.
// A rename that fails is tried again for about 5 s, since a process that is
// closing can still hold path open.
func setAside(path, why string) (note string, err error) {
	var aside string
	err = retryWithBackoff(setAsideRetryDelays, time.Sleep, func() error {
		aside = fmt.Sprintf("%s%s%d", path, untrustedMarker, time.Now().UnixNano())
		return os.Rename(path, aside)
	})
	if err != nil {
		return "", fmt.Errorf("%s %s, and moving it aside failed: %w", path, why, err)
	}
	return fmt.Sprintf("%s %s; moved it to %s", path, why, aside), nil
}

// pathTrusted reports whether path is owned by SYSTEM or Administrators and
// is not a reparse point (a junction or symlink) or a file with more than one
// name (a hard link). It checks what path names, through one handle, never
// what it links to.
func pathTrusted(path string) (trusted, exists bool, why string) {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return false, false, ""
		}
		return false, true, "cannot be checked: " + err.Error()
	}
	defer windows.CloseHandle(h)
	st, err := handleState(h)
	switch {
	case err != nil:
		return false, true, "cannot be checked: " + err.Error()
	case st.reparse:
		return false, true, "is a reparse point"
	case !st.dir && st.links > 1:
		return false, true, "is a hard link to another file"
	case !st.ownerTrusted:
		return false, true, "is not owned by SYSTEM or Administrators"
	}
	return true, true, ""
}

// openNoFollow opens path itself, not what it links to, for access. Folders
// open too. Reading attributes and permissions isn't blocked by how others
// share the file.
func openNoFollow(path string, access uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(p, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

type fileState struct {
	reparse, dir, ownerTrusted bool
	links                      uint32
}

// handleState reads what pathTrusted and friends check from an open handle.
func handleState(h windows.Handle) (fileState, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fileState{}, err
	}
	st := fileState{
		reparse: info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0,
		dir:     info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0,
		links:   info.NumberOfLinks,
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return st, fmt.Errorf("reading the owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return st, errors.New("it has no owner")
	}
	st.ownerTrusted = owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)
	return st, nil
}

// setDACL sets the DACL of the folder or file path names (never one it links
// to; a reparse point is refused) from sddl, protected from its parent's.
// Unlike SetNamedSecurityInfo it doesn't pass inheritable entries on to what
// the folder already holds, which would follow links in it.
func setDACL(path, sddl string) error {
	h, err := openNoFollow(path, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	st, err := handleState(h)
	if err != nil {
		return err
	}
	if st.reparse {
		return fmt.Errorf("%s is a reparse point", path)
	}
	return setHandleDACL(h, sddl)
}

// setHandleDACL sets the DACL of an open file or folder, protected from
// its parent's.
func setHandleDACL(h windows.Handle, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	return windows.SetKernelObjectSecurity(h,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, sd)
}
