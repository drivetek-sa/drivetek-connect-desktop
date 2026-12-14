//go:build !windows

package blockpage

import (
	"os"
	"syscall"
)

// pathTrusted reports whether path is owned by root or this process's user,
// is not a symlink and (for a folder) is not writable by group or others.
func pathTrusted(path string) (trusted, exists bool, why string) {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, false, ""
		}
		return false, true, "cannot be checked: " + err.Error()
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return false, true, "is a symlink"
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false, true, "has no owner information"
	}
	if st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return false, true, "is owned by another user"
	}
	if fi.IsDir() && fi.Mode().Perm()&0o022 != 0 {
		return false, true, "is writable by other users"
	}
	return true, true, ""
}

// restrictParentDir keeps other users from adding to or renaming inside the
// CA folder's parent.
func restrictParentDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	return os.Chmod(dir, fi.Mode().Perm()&^0o022)
}
