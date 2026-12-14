package blockpage

// Drivetek: the CA's folder and files are checked before the CA is read, not
// only when olm creates them. Otherwise a local user who creates the folder
// first (ProgramData lets any user create folders) could plant their own CA,
// which olm would then add to the machine's trusted roots, or own the folder
// and read the key olm writes into it.

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/fosrl/newt/logger"
)

// prepareCADir makes sure dir and its parent exist, are owned by a privileged
// account and are restricted, and moves aside any CA file a privileged
// account did not write, so loadOrCreateCA can trust what it reads.
func prepareCADir(dir string) error {
	parent := filepath.Dir(dir)
	if err := setAsideUntrusted(parent); err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", parent, err)
	}
	if err := restrictParentDir(parent); err != nil {
		return fmt.Errorf("restrict %s: %w", parent, err)
	}
	if err := setAsideUntrusted(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("restrict %s: %w", dir, err)
	}
	if err := restrictDir(dir); err != nil {
		return fmt.Errorf("restrict %s: %w", dir, err)
	}
	for _, name := range []string{caKeyFile, caCertFile, caKeyFile + ".tmp", caCertFile + ".tmp"} {
		if err := setAsideUntrusted(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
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
