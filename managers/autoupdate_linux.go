package managers

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"golang.org/x/sys/unix"
)

// maxUserConfigSize bounds how much of a user's config file the daemon reads.
const maxUserConfigSize = 1024 * 1024

// sessionAutoDownloadUpdates reports whether the user uid has automatic
// update downloads on, in the machine config or their own. If their config
// can't be read, only the machine config counts.
func sessionAutoDownloadUpdates(uid uint32) (bool, error) {
	data, err := readUserConfig(uid)
	return config.AutoDownloadUpdatesEnabledWithUserConfig(data), err
}

// readUserConfig reads uid's config file,
// ~/.config/drivetek-connect-client/drivetek-connect.json (see
// config.UserConfigFileFor).
// The daemon runs as root and the user controls the file, so it must be a
// regular file the user owns: a symlink, FIFO or device is refused.
func readUserConfig(uid uint32) ([]byte, error) {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return nil, err
	}
	path := config.UserConfigFileFor(u.HomeDir)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != uid {
		return nil, fmt.Errorf("%s is not a regular file owned by uid %d", path, uid)
	}
	return io.ReadAll(io.LimitReader(f, maxUserConfigSize))
}

// signedInSessions returns the UIDs of users with a login session. logind
// keeps /run/user/<uid> while a user is signed in.
func signedInSessions() []uint32 {
	entries, _ := os.ReadDir("/run/user")
	var uids []uint32
	for _, e := range entries {
		if uid, err := strconv.ParseUint(e.Name(), 10, 32); err == nil && uid != 0 && e.IsDir() {
			uids = append(uids, uint32(uid))
		}
	}
	return uids
}

// userSignedIn reports whether uid is still signed in at this computer,
// judged by their sessions as tunnel owners are (uidSignedIn), so a UI that
// went away was quit (or crashed) rather than closed by sign-out. The user's
// own State doesn't do: it stays "online" while they linger or while a
// closed session's processes keep running. When logind can't be asked the
// user counts as signed out, so nothing is installed or launched for them.
func userSignedIn(uid uint32) bool {
	signedIn, ok := uidSignedIn(uid)
	return ok && signedIn
}
