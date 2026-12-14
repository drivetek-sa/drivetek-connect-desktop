package drop

import "golang.org/x/sys/unix"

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
