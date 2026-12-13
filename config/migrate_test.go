package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s still exists (err %v)", path, err)
	}
}

func TestMoveLegacyDirWhole(t *testing.T) {
	root := t.TempDir()
	oldDir, newDir := filepath.Join(root, "old"), filepath.Join(root, "new")
	writeFile(t, filepath.Join(oldDir, "credentials", "1000", "u.secrets.json"), "secret")
	var notes MigrationNotes
	moveLegacyDir(oldDir, newDir, nil, &notes)
	if got := readFile(t, filepath.Join(newDir, "credentials", "1000", "u.secrets.json")); got != "secret" {
		t.Errorf("moved file has %q", got)
	}
	assertMissing(t, oldDir)
	if len(notes) != 1 || !strings.Contains(notes[0], "moved") {
		t.Errorf("notes %q", notes)
	}

	// Once done, it is nothing to do.
	notes = nil
	moveLegacyDir(oldDir, newDir, nil, &notes)
	if len(notes) != 0 {
		t.Errorf("second run noted %q", notes)
	}
}

func TestMoveLegacyDirMerges(t *testing.T) {
	root := t.TempDir()
	oldDir, newDir := filepath.Join(root, "old"), filepath.Join(root, "new")
	writeFile(t, filepath.Join(oldDir, "restart-state.json"), "old state")
	writeFile(t, filepath.Join(oldDir, "keepalive", "1000.json"), "old 1000")
	writeFile(t, filepath.Join(oldDir, "keepalive", "1001.json"), "old 1001")
	writeFile(t, filepath.Join(oldDir, ".removed"), "")
	// The new directory exists already (systemd's StateDirectory), with one
	// file newer than the old copy.
	writeFile(t, filepath.Join(newDir, "keepalive", "1000.json"), "new 1000")

	var notes MigrationNotes
	moveLegacyDir(oldDir, newDir, map[string]bool{".removed": true}, &notes)
	for path, want := range map[string]string{
		"restart-state.json":  "old state",
		"keepalive/1000.json": "new 1000",
		"keepalive/1001.json": "old 1001",
	} {
		if got := readFile(t, filepath.Join(newDir, path)); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	assertMissing(t, filepath.Join(newDir, ".removed"))
	assertMissing(t, oldDir)
	if len(notes) != 1 || !strings.Contains(notes[0], "1 it already had") {
		t.Errorf("notes %q", notes)
	}
}

func TestMoveLegacyDirLeavesAFile(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, "old")
	writeFile(t, oldDir, "not a directory")
	var notes MigrationNotes
	moveLegacyDir(oldDir, filepath.Join(root, "new"), nil, &notes)
	if readFile(t, oldDir) != "not a directory" || len(notes) != 1 {
		t.Errorf("file touched or not noted: %q", notes)
	}
}

func TestRenameLegacyFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, legacyConfigFileName), `{"mtu":1300}`)
	var notes MigrationNotes
	renameLegacyFile(dir, legacyConfigFileName, ConfigFileName, &notes)
	if got := readFile(t, filepath.Join(dir, ConfigFileName)); got != `{"mtu":1300}` {
		t.Errorf("renamed file has %q", got)
	}
	assertMissing(t, filepath.Join(dir, legacyConfigFileName))

	// The new file wins over an old one that shows up again.
	writeFile(t, filepath.Join(dir, legacyConfigFileName), `{"mtu":1200}`)
	renameLegacyFile(dir, legacyConfigFileName, ConfigFileName, &notes)
	if got := readFile(t, filepath.Join(dir, ConfigFileName)); got != `{"mtu":1300}` {
		t.Errorf("new file replaced: %q", got)
	}
	assertMissing(t, filepath.Join(dir, legacyConfigFileName))

	notes = nil
	renameLegacyFile(dir, legacyConfigFileName, ConfigFileName, &notes)
	if len(notes) != 0 {
		t.Errorf("nothing to do, but noted %q", notes)
	}
}

func TestMigrateLogFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, legacyLogFileBase+".log"), "current")
	writeFile(t, filepath.Join(dir, legacyLogFileBase+"-2026-12-12.log"), "yesterday")
	writeFile(t, filepath.Join(dir, "other.log"), "other")
	var notes MigrationNotes
	migrateLogFiles(dir, &notes)
	if got := readFile(t, filepath.Join(dir, LogFileName)); got != "current" {
		t.Errorf("current log: %q", got)
	}
	if got := readFile(t, filepath.Join(dir, LogFileBase+"-2026-12-12.log")); got != "yesterday" {
		t.Errorf("rotated log: %q", got)
	}
	if readFile(t, filepath.Join(dir, "other.log")) != "other" {
		t.Error("other.log changed")
	}
	assertMissing(t, filepath.Join(dir, legacyLogFileBase+".log"))
	assertMissing(t, filepath.Join(dir, legacyLogFileBase+"-2026-12-12.log"))

	// An old current log next to a new one becomes the rotated log of its day.
	old := filepath.Join(dir, legacyLogFileBase+".log")
	writeFile(t, old, "old current")
	day := time.Date(2026, 12, 10, 12, 0, 0, 0, time.Local)
	if err := os.Chtimes(old, day, day); err != nil {
		t.Fatal(err)
	}
	migrateLogFiles(dir, &notes)
	if got := readFile(t, filepath.Join(dir, LogFileBase+"-2026-12-10.log")); got != "old current" {
		t.Errorf("old current log: %q", got)
	}
	if got := readFile(t, filepath.Join(dir, LogFileName)); got != "current" {
		t.Errorf("current log replaced: %q", got)
	}
}

func TestConfigFileIn(t *testing.T) {
	dir := t.TempDir()
	if got := configFileIn(dir); got != filepath.Join(dir, ConfigFileName) {
		t.Errorf("empty dir: %s", got)
	}
	writeFile(t, filepath.Join(dir, legacyConfigFileName), "{}")
	if got := configFileIn(dir); got != filepath.Join(dir, legacyConfigFileName) {
		t.Errorf("only the old file: %s", got)
	}
	writeFile(t, filepath.Join(dir, ConfigFileName), "{}")
	if got := configFileIn(dir); got != filepath.Join(dir, ConfigFileName) {
		t.Errorf("both: %s", got)
	}
}

func TestMoveLegacyEntriesMergesFolders(t *testing.T) {
	root := t.TempDir()
	oldDir, newDir := filepath.Join(root, "old"), filepath.Join(root, "new")
	writeFile(t, filepath.Join(oldDir, "logs", "a.log"), "old a")
	writeFile(t, filepath.Join(oldDir, "logs", "b.log"), "old b")
	writeFile(t, filepath.Join(newDir, "logs", "a.log"), "new a")
	var notes MigrationNotes
	moveLegacyEntries(oldDir, newDir, map[string]string{"logs": "logs"}, &notes)
	if got := readFile(t, filepath.Join(newDir, "logs", "a.log")); got != "new a" {
		t.Errorf("a.log: %q", got)
	}
	if got := readFile(t, filepath.Join(newDir, "logs", "b.log")); got != "old b" {
		t.Errorf("b.log: %q", got)
	}
	assertMissing(t, oldDir)
}
