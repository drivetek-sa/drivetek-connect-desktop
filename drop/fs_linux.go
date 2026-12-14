package drop

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// renameNoReplace moves from to to unless to exists, in which case it fails
// with an error matching os.ErrExist. It uses renameat2(RENAME_NOREPLACE);
// where the file system or kernel lacks that, see renameReserved.
func renameNoReplace(from, to string) error {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) {
		return renameReserved(from, to)
	}
	return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
}

// freeSpace is how many bytes this user can still write in dir's file system.
func freeSpace(dir string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Frsize), nil // Frsize: the unit of Bavail, as df uses
}

// markFromInternet does nothing on Linux, which has no Mark of the Web.
func markFromInternet(path, hostURL string) error { return nil }
