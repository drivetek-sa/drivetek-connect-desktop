//go:build !windows

package blockpage

// Drivetek: tests for prepareCADir.

import (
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
