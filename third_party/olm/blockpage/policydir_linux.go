//go:build linux && !android

package blockpage

// Drivetek: olm runs as root and writes browser policy files into folders
// such as /opt/firefox/distribution, which a normal user owns when they
// installed a self-updating Firefox tarball there. Following a symlink that
// user planted would let them make root overwrite any file (a symlinked
// temporary file) or write a policy of their choosing into another browser's
// folder (a symlinked distribution folder). Each policy folder, and every
// folder above it, is now checked before olm reads or writes in it, and
// policy files are opened without following symlinks.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/fosrl/newt/logger"
)

// policyRoot is where checkPolicyDir starts its walk, and policyUID the user
// that must own every folder on the way. Tests point them at a temporary
// folder and their own user.
var (
	policyRoot = "/"
	policyUID  = 0
)

// untrustedPathError says a policy folder could be changed by someone other
// than policyUID, so olm leaves it alone.
type untrustedPathError struct {
	path   string
	reason string
}

func (e *untrustedPathError) Error() string {
	return e.path + " " + e.reason
}

func isUntrusted(err error) bool {
	var ue *untrustedPathError
	return errors.As(err, &ue)
}

// checkPolicyDir checks root, dir and every folder between them: each must
// be a real folder (not a symlink) owned by uid and not writable by group or
// others, so nobody but uid can change what dir leads to or what is in it.
// A missing folder is created (0755) when create is set; otherwise the walk
// ends there, since nobody but uid can create it under a checked folder.
// The error is an *untrustedPathError when a folder fails the check.
func checkPolicyDir(root string, uid int, dir string, create bool) error {
	root = filepath.Clean(root)
	dir = filepath.Clean(dir)
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsAbs(root) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return &untrustedPathError{dir, "is not under " + root}
	}
	if err := checkPolicyFolder(root, uid); err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	path := root
	for _, name := range strings.Split(rel, string(filepath.Separator)) {
		path = filepath.Join(path, name)
		err := checkPolicyFolder(path, uid)
		if errors.Is(err, fs.ErrNotExist) {
			if !create {
				return nil
			}
			// The parent passed the check, so only uid can have put
			// anything here since.
			if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			// Mkdir applies the umask.
			if err := os.Chmod(path, 0o755); err != nil {
				return err
			}
			err = checkPolicyFolder(path, uid)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkPolicyFolder checks one folder for checkPolicyDir. A missing folder
// gives an error wrapping fs.ErrNotExist.
func checkPolicyFolder(path string, uid int) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return &untrustedPathError{path, "is a symlink"}
	}
	if !fi.IsDir() {
		return &untrustedPathError{path, "is not a folder"}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &untrustedPathError{path, "has no owner information"}
	}
	if int(st.Uid) != uid {
		return &untrustedPathError{path, fmt.Sprintf("is owned by user %d", st.Uid)}
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return &untrustedPathError{path, "is writable by group or others"}
	}
	return nil
}

// readFileNoFollow reads path, failing instead of following it when it is a
// symlink, and only when it is a regular file.
func readFileNoFollow(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return io.ReadAll(f)
}

// skippedPolicies maps a browser whose policy olm left alone to the reason
// it last logged, so each reason is logged once rather than on every update.
var skippedPolicies sync.Map

// skipPolicyDir logs that olm leaves browser's policy alone because of err.
func skipPolicyDir(browser string, err error) {
	msg := err.Error()
	if old, loaded := skippedPolicies.Swap(browser, msg); loaded && old == msg {
		return
	}
	logger.Warn("Block page: leaving the %s policy alone because %s", browser, msg)
}

// anyLexists reports whether any of paths exists, without following a
// symlink at the end of it.
func anyLexists(paths ...string) bool {
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			return true
		}
	}
	return false
}
