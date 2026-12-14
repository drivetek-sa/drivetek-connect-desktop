//go:build !windows

package blockpage

// Drivetek: tests for prepareCADir.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func asideCount(t *testing.T, dir, prefix string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix+".untrusted-") {
			n++
		}
	}
	return n
}

// A CA folder others could write to is moved aside, never read.
func TestPrepareCADirSetsAsideWritableFolder(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "olm")
	dir := filepath.Join(parent, "blockpage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(dir, caKeyFile)
	if err := os.WriteFile(planted, []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := prepareCADir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(planted); !os.IsNotExist(err) {
		t.Errorf("planted key still in place: %v", err)
	}
	if n := asideCount(t, parent, "blockpage"); n != 1 {
		t.Errorf("%d folders set aside, want 1", n)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("new folder mode %o, want 700", fi.Mode().Perm())
	}
}

// A symlinked key file is moved aside rather than followed.
func TestPrepareCADirSetsAsideSymlinkedKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "olm", "blockpage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, caKeyFile+".tmp")); err != nil {
		t.Fatal(err)
	}
	if err := prepareCADir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, caKeyFile+".tmp")); !os.IsNotExist(err) {
		t.Errorf("symlinked temp key still in place: %v", err)
	}
	if n := asideCount(t, dir, caKeyFile+".tmp"); n != 1 {
		t.Errorf("%d files set aside, want 1", n)
	}
}

// A clean folder is left alone.
func TestPrepareCADirKeepsTrustedFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "olm", "blockpage")
	ca, _, err := loadOrCreateCA(dir)
	if err != nil || ca == nil {
		t.Fatal(err)
	}
	again, _, err := loadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !again.cert.Equal(ca.cert) {
		t.Error("a trusted CA was replaced")
	}
}

// A folder that becomes untrusted after prepareCADir is neither read,
// written nor deleted from.
func TestCADirCheckedBeforeUse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "olm", "blockpage")
	ca, _, err := loadOrCreateCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readCA(dir); !errors.Is(err, errUntrustedCADir) {
		t.Errorf("readCA: %v, want errUntrustedCADir", err)
	}
	if err := writeCA(dir, ca.cert, ca.key); !errors.Is(err, errUntrustedCADir) {
		t.Errorf("writeCA: %v, want errUntrustedCADir", err)
	}
	if err := removeCAFiles(dir); !errors.Is(err, errUntrustedCADir) {
		t.Errorf("removeCAFiles: %v, want errUntrustedCADir", err)
	}
	if _, err := os.Stat(filepath.Join(dir, caKeyFile)); err != nil {
		t.Errorf("key deleted from an untrusted folder: %v", err)
	}

	// The parent counts too.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(dir), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := removeCAFiles(dir); !errors.Is(err, errUntrustedCADir) {
		t.Errorf("removeCAFiles with a writable parent: %v, want errUntrustedCADir", err)
	}

	m := &Manager{dir: dir, ca: ca}
	m.reloadFromDiskLocked()
	if m.ca != ca {
		t.Error("CA reloaded from an untrusted folder")
	}
}

// Removing from a folder that isn't there is not an error.
func TestRemoveCAFilesMissingFolder(t *testing.T) {
	if err := removeCAFiles(filepath.Join(t.TempDir(), "olm", "blockpage")); err != nil {
		t.Error(err)
	}
}

// A folder someone else keeps recreating between the set-aside and the
// create is refused, not restricted and used.
func TestEnsureTrustedDirFailsClosed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "blockpage")
	create := func(p string) (bool, error) {
		// Stands in for another user winning the race each time.
		if err := os.Mkdir(p, 0o777); err != nil {
			return false, err
		}
		return false, os.Chmod(p, 0o777)
	}
	restricted := false
	restrict := func(string) error { restricted = true; return nil }
	if err := ensureTrustedDir(dir, create, restrict); !errors.Is(err, errUntrustedCADir) {
		t.Errorf("ensureTrustedDir: %v, want errUntrustedCADir", err)
	}
	if restricted {
		t.Error("restricted (took over) a folder someone else made")
	}
}

// Drivetek: a folder this call made that comes out untrusted (the process's
// new folders aren't privileged-owned) fails at once, without setting its
// own folder aside again and again.
func TestEnsureTrustedDirOwnFolderUntrusted(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "blockpage")
	calls := 0
	create := func(p string) (bool, error) {
		calls++
		if err := os.Mkdir(p, 0o777); err != nil {
			return false, err
		}
		return true, os.Chmod(p, 0o777)
	}
	err := ensureTrustedDir(dir, create, func(string) error { return nil })
	if !errors.Is(err, errUntrustedCADir) || !strings.Contains(err.Error(), "just created") {
		t.Errorf("ensureTrustedDir: %v, want an errUntrustedCADir about its own folder", err)
	}
	if calls != 1 {
		t.Errorf("created the folder %d times, want 1", calls)
	}
	entries, _ := os.ReadDir(base)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".untrusted-") {
			t.Errorf("set its own folder aside as %s", e.Name())
		}
	}
}
