package blockpage

// Drivetek: the CA's folder and files are checked before the CA is read, not
// only when olm creates them. Otherwise a local user who creates the folder
// first (ProgramData lets any user create folders) could plant their own CA,
// which olm would then add to the machine's trusted roots, or own the folder
// and read the key olm writes into it.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/fosrl/newt/logger"
)

// errUntrustedCADir means the CA folder or its parent is not (or no longer)
// owned by a privileged account, or is a link, so olm neither reads, writes
// nor deletes anything in it.
var errUntrustedCADir = errors.New("block page CA folder is not trusted")

// prepareCADir makes sure dir and its parent exist, are owned by a privileged
// account and are restricted, and moves aside any CA file a privileged
// account did not write, so loadOrCreateCA can trust what it reads. It fails
// (errUntrustedCADir) rather than use a folder it can't make trusted.
func prepareCADir(dir string) error {
	parent := filepath.Dir(dir)
	createParent := func(p string) (bool, error) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return false, err
		}
		return mkdirReportCreated(p, 0o755)
	}
	if err := ensureTrustedDir(parent, createParent, restrictParentDir); err != nil {
		return err
	}
	createDir := func(p string) (bool, error) { return mkdirReportCreated(p, 0o700) }
	restrict := func(p string) error {
		if err := os.Chmod(p, 0o700); err != nil {
			return err
		}
		return restrictDir(p)
	}
	if err := ensureTrustedDir(dir, createDir, restrict); err != nil {
		return err
	}
	for _, name := range []string{caKeyFile, caCertFile, caKeyFile + ".tmp", caCertFile + ".tmp"} {
		if err := setAsideUntrusted(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return checkCADir(dir)
}

// ensureTrustedDir sets aside whatever untrusted thing is at path, creates
// the folder, and restricts it (on Windows that also makes Administrators
// its owner). Someone can create the folder between the first two steps, so
// it is checked before it is restricted: olm never takes over a folder
// someone else made, since handles they opened while they owned it would
// outlast the change. It tries a few times, then fails.
//
// create reports whether it made the folder itself. A folder this call just
// made that is still untrusted means this process's new folders are not
// owned by a privileged account (a non-SYSTEM run on Windows, say); setting
// it aside and retrying would only leave .untrusted-* folders behind, so
// that fails at once (Drivetek).
func ensureTrustedDir(path string, create func(string) (bool, error), restrict func(string) error) error {
	for attempt := 1; ; attempt++ {
		if err := setAsideUntrusted(path); err != nil {
			return err
		}
		created, err := create(path)
		if err != nil {
			return fmt.Errorf("create %s: %w", path, err)
		}
		trusted, _, why := pathTrusted(path)
		if !trusted {
			if created {
				return fmt.Errorf("%w: %s, which this process just created, %s; olm must run as SYSTEM or root to keep the block page CA", errUntrustedCADir, path, why)
			}
			if attempt < 3 {
				continue
			}
			return fmt.Errorf("%w: %s %s", errUntrustedCADir, path, why)
		}
		if err := restrict(path); err != nil {
			return fmt.Errorf("restrict %s: %w", path, err)
		}
		return checkTrusted(path)
	}
}

// mkdirReportCreated makes the folder and reports whether it did; a folder
// that already exists (someone else made it) is not an error (Drivetek).
func mkdirReportCreated(path string, perm os.FileMode) (bool, error) {
	if err := os.Mkdir(path, perm); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// checkCADir returns an error wrapping errUntrustedCADir unless dir and its
// parent are trusted (pathTrusted). It runs right before the CA is read,
// written or deleted, since a privileged account that set them up isn't the
// only one who could have changed them since.
func checkCADir(dir string) error {
	if err := checkTrusted(filepath.Dir(dir)); err != nil {
		return err
	}
	return checkTrusted(dir)
}

func checkTrusted(path string) error {
	trusted, exists, why := pathTrusted(path)
	if trusted {
		return nil
	}
	if !exists {
		why = "does not exist"
	}
	return fmt.Errorf("%w: %s %s", errUntrustedCADir, path, why)
}

// setAsideUntrusted renames path out of the way when it exists but a
// privileged account does not own it, or it is a link. Renaming, unlike
// deleting, never follows anything the path's owner put inside it.
func setAsideUntrusted(path string) error {
	trusted, exists, why := pathTrusted(path)
	if !exists || trusted {
		return nil
	}
	aside := fmt.Sprintf("%s.untrusted-%d", path, time.Now().UnixNano())
	logger.Warn("Block page: %s %s; moving it to %s", path, why, aside)
	if err := os.Rename(path, aside); err != nil {
		return fmt.Errorf("move untrusted %s aside: %w", path, err)
	}
	return nil
}
