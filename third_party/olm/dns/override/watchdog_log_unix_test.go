//go:build !windows

package olm

// Drivetek: the watchdog's log is opened without following links.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpawnWatchdogRefusesLinkedLog(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := SpawnWatchdogConfig{Executable: "/bin/true", Subcommand: []string{"watchdog"}, InterfaceName: "x"}

	link := filepath.Join(dir, "symlink.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfg.LogFile = link
	if cmd, err := SpawnWatchdog(cfg); err == nil {
		_ = cmd.Wait()
		t.Error("a symlinked log was used")
	}

	hard := filepath.Join(dir, "hardlink.log")
	if err := os.Link(target, hard); err != nil {
		t.Fatal(err)
	}
	cfg.LogFile = hard
	if cmd, err := SpawnWatchdog(cfg); err == nil {
		_ = cmd.Wait()
		t.Error("a hard-linked log was used")
	}

	cfg.LogFile = filepath.Join(dir, "new.log")
	cmd, err := SpawnWatchdog(cfg)
	if err != nil {
		t.Fatalf("a new log was refused: %v", err)
	}
	_ = cmd.Wait()
	fi, err := os.Stat(cfg.LogFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("new log mode %o, want 600", fi.Mode().Perm())
	}

	cfg.LogFile = ""
	if cmd, err := SpawnWatchdog(cfg); err != nil {
		t.Errorf("no log (/dev/null) was refused: %v", err)
	} else {
		_ = cmd.Wait()
	}
}
