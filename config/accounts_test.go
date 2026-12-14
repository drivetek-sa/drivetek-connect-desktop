package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// accountManagerIn loads a manager whose accounts.json is in dir, as
// NewAccountManager does with the user's folder.
func accountManagerIn(t *testing.T, dir string) *AccountManager {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("LOCALAPPDATA", dir)
	return NewAccountManager()
}

// A file that can't be parsed is kept aside at the next save, not
// overwritten, and the save leaves no temporary file.
func TestAccountsBrokenFileKeptAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(userDataDirForTest(t, dir), AccountsFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	broken := []byte(`{"activeUserId":"u1","accounts":{"u1":{"userId":"u1"`)
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	m := accountManagerIn(t, dir)
	if m.HasAccount("u1") || m.GetActiveUserID() != "" {
		t.Fatal("a half-parsed account was used")
	}
	if got, _ := os.ReadFile(path); string(got) != string(broken) {
		t.Fatal("loading changed the broken file")
	}
	if err := m.AddAccount(Account{UserID: "u2", Hostname: "https://connect.example.com"}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	var aside string
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), AccountsFileName+".broken-"):
			aside = filepath.Join(filepath.Dir(path), e.Name())
		case e.Name() != AccountsFileName:
			t.Errorf("unexpected file %s", e.Name())
		}
	}
	if aside == "" {
		t.Fatal("the broken file was not kept")
	}
	if got, _ := os.ReadFile(aside); string(got) != string(broken) {
		t.Error("the kept file differs from the broken one")
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("accounts.json: %v, mode %v", err, fi)
	}
	if again := accountManagerIn(t, dir); !again.HasAccount("u2") {
		t.Error("the saved account didn't load")
	}
}

// userDataDirForTest is where NewAccountManager keeps its files with the
// config folder at dir.
func userDataDirForTest(t *testing.T, dir string) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	t.Setenv("LOCALAPPDATA", dir)
	return UserDataDir()
}

// A relative link target is resolved against the folder the link really
// is in, as the system does, not against the path's text.
func TestResolveConfigLinkRelativeInLinkedFolder(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real", "sub")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	// dir/alias -> real/sub; dir/alias/cfg.json -> ../target.json, which
	// the system resolves in real/, not in dir/.
	if err := os.Symlink(real, filepath.Join(dir, "alias")); err != nil {
		t.Skipf("can't make a symlink: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "target.json"), filepath.Join(real, "cfg.json")); err != nil {
		t.Fatal(err)
	}
	got, err := resolveConfigLink(filepath.Join(dir, "alias", "cfg.json"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(dir, "real"))
	if want = filepath.Join(want, "target.json"); got != want {
		t.Errorf("resolveConfigLink = %s, want %s", got, want)
	}
}
