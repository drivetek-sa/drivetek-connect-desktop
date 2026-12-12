package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestXDGUserDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "user-dirs.dirs")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	home := "/home/u"

	write("# comment\nXDG_DESKTOP_DIR=\"$HOME/Desktop\"\nXDG_DOWNLOAD_DIR=\"$HOME/Herunterladen\"\n")
	if got := xdgUserDir(file, "XDG_DOWNLOAD_DIR", home); got != "/home/u/Herunterladen" {
		t.Fatalf("got %q", got)
	}
	write("XDG_DOWNLOAD_DIR=\"/data/downloads/\"\n")
	if got := xdgUserDir(file, "XDG_DOWNLOAD_DIR", home); got != "/data/downloads" {
		t.Fatalf("absolute: %q", got)
	}
	write("XDG_DOWNLOAD_DIR=\"$HOME/\"\n")
	if got := xdgUserDir(file, "XDG_DOWNLOAD_DIR", home); got != "" {
		t.Fatalf("disabled (home itself): %q", got)
	}
	write("XDG_DOWNLOAD_DIR=\"relative\"\n")
	if got := xdgUserDir(file, "XDG_DOWNLOAD_DIR", home); got != "" {
		t.Fatalf("relative: %q", got)
	}
	if got := xdgUserDir(filepath.Join(dir, "missing"), "XDG_DOWNLOAD_DIR", home); got != "" {
		t.Fatalf("missing file: %q", got)
	}
}

func TestWriteDropStateShape(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dropStateLast, dropDir = nil, ""
	writeDropState()
	if dropDir != "" {
		t.Fatal("writing drop.json probed the folder while Drop is unavailable")
	}
	path := filepath.Join(widgetStateDir(), dropStateFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	data, _ := os.ReadFile(path)
	// Off and unavailable without an org, with lists as [] not null, so the
	// widget reads it like `pgdrop status`.
	for _, want := range []string{`"available":false`, `"inboxes":[]`, `"received":[]`, `"device":"`,
		`"dir":"` + filepath.Join(home, "Downloads") + `"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("drop.json lacks %s: %s", want, data)
		}
	}
}

// A server that lost this device's inbox gets it created again.
func TestDropServeRecreatesMissingInbox(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".state"))
	dropDir, dropReadyInbox, dropError = "", "", ""
	me := dropMyInbox()

	var mkcols int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "MKCOL":
			mkcols++
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/"+me+"/" && r.URL.RawQuery == "json":
			http.NotFound(w, r) // the inbox vanished again
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dropServe(srv.URL)
	if mkcols != 1 || dropReadyInbox != "" || dropError == "" {
		t.Fatalf("first round: %d MKCOL, ready %q, error %q", mkcols, dropReadyInbox, dropError)
	}
	dropServe(srv.URL)
	if mkcols != 2 {
		t.Fatalf("inbox not created again: %d MKCOL", mkcols)
	}
}
