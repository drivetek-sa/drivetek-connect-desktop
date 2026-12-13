package config

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMigrateSystemNames(t *testing.T) {
	root := t.TempDir()
	oldLib := filepath.Join(root, "var/lib", legacyLinuxDirName)
	writeFile(t, filepath.Join(oldLib, "credentials/1000/u.secrets.json"), "secret")
	writeFile(t, filepath.Join(oldLib, "restart-state.json"), "state")
	writeFile(t, filepath.Join(oldLib, "restart-ui-after-update"), "1000\n")
	writeFile(t, filepath.Join(oldLib, ".removed"), "")
	writeFile(t, filepath.Join(root, "var/log", legacyLinuxDirName, legacyLogFileBase+".log"), "log")
	writeFile(t, filepath.Join(root, "etc", legacyLinuxDirName, legacyConfigFileName), `{"logLevel":"debug"}`)
	writeFile(t, filepath.Join(root, "etc", legacyLinuxDirName, "notes.txt"), "admin's")
	writeFile(t, filepath.Join(root, "run", legacyLinuxDirName, "tunnels/olm.json"), "{}")
	// systemd makes the new state and log directories before the daemon starts.
	for _, dir := range []string{"var/lib", "var/log", "run"} {
		if err := os.MkdirAll(filepath.Join(root, dir, linuxDirName), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	notes := migrateSystemNames(root, 0)
	newLib := filepath.Join(root, "var/lib", linuxDirName)
	for path, want := range map[string]string{
		filepath.Join(newLib, "credentials/1000/u.secrets.json"):  "secret",
		filepath.Join(newLib, "restart-state.json"):               "state",
		filepath.Join(newLib, "restart-ui-after-update"):          "1000\n",
		filepath.Join(root, "var/log", linuxDirName, LogFileName): "log",
		filepath.Join(root, "etc", linuxDirName, ConfigFileName):  `{"logLevel":"debug"}`,
	} {
		if got := readFile(t, path); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	assertMissing(t, filepath.Join(newLib, ".removed"))
	for _, dir := range []string{"var/lib", "var/log", "run"} {
		assertMissing(t, filepath.Join(root, dir, legacyLinuxDirName))
	}
	if got := readFile(t, filepath.Join(root, "etc", legacyLinuxDirName, "notes.txt")); got != "admin's" {
		t.Errorf("an administrator's file in /etc moved or changed: %q", got)
	}
	if len(notes) < 5 {
		t.Errorf("expected a note per step, got %q", notes)
	}
	for _, n := range notes {
		t.Log(n)
	}

	if again := migrateSystemNames(root, 0); len(again) != 0 {
		t.Errorf("second run noted %q", again)
	}
}

func TestMigrateSystemNamesKeepsALiveRuntimeDir(t *testing.T) {
	root := t.TempDir()
	oldRun := filepath.Join(root, "run", legacyLinuxDirName)
	if err := os.MkdirAll(oldRun, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(oldRun, "manager.sock"))
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	start := time.Now()
	notes := migrateSystemNames(root, 600*time.Millisecond)
	if time.Since(start) < 500*time.Millisecond {
		t.Error("didn't wait for the old daemon")
	}
	if _, err := os.Stat(oldRun); err != nil {
		t.Errorf("removed a live runtime directory: %v", err)
	}
	if len(notes) != 1 {
		t.Errorf("notes %q", notes)
	}
}

func TestMigrateUserNames(t *testing.T) {
	home := t.TempDir()
	configHome, stateHome, runtimeDir := filepath.Join(home, ".config"), filepath.Join(home, ".local/state"), filepath.Join(home, "run")
	writeFile(t, filepath.Join(configHome, legacyLinuxDirName, AccountsFileName), `{"accounts":{}}`)
	writeFile(t, filepath.Join(configHome, legacyLinuxDirName, legacyConfigFileName), `{"mtu":1300}`)
	writeFile(t, filepath.Join(configHome, legacyLinuxDirName, "gnome-extension-enabled"), "")
	// Not the app's: the owner keeps release signing keys in this folder.
	writeFile(t, filepath.Join(configHome, legacyLinuxDirName, "update-signify.sec"), "key")
	writeFile(t, filepath.Join(stateHome, legacyLinuxDirName, "logs", legacyLogFileBase+".log"), "ui log")
	writeFile(t, filepath.Join(stateHome, legacyLinuxDirName, "drop-received.json"), "[]")
	writeFile(t, filepath.Join(runtimeDir, legacyLinuxDirName, "drop.json"), "{}")

	notes := migrateUserNames(configHome, stateHome, runtimeDir)
	newConfig := filepath.Join(configHome, linuxDirName)
	newState := filepath.Join(stateHome, linuxDirName)
	for path, want := range map[string]string{
		filepath.Join(newConfig, AccountsFileName):          `{"accounts":{}}`,
		filepath.Join(newConfig, ConfigFileName):            `{"mtu":1300}`,
		filepath.Join(newConfig, "gnome-extension-enabled"): "",
		filepath.Join(newState, "logs", LogFileName):        "ui log",
		filepath.Join(newState, "drop-received.json"):       "[]",
	} {
		if got := readFile(t, path); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	if got := readFile(t, filepath.Join(configHome, legacyLinuxDirName, "update-signify.sec")); got != "key" {
		t.Errorf("a file that isn't the app's moved or changed: %q", got)
	}
	assertMissing(t, filepath.Join(configHome, legacyLinuxDirName, AccountsFileName))
	assertMissing(t, filepath.Join(configHome, linuxDirName, "update-signify.sec"))
	assertMissing(t, filepath.Join(stateHome, legacyLinuxDirName))
	assertMissing(t, filepath.Join(runtimeDir, legacyLinuxDirName))
	if len(notes) != 7 {
		t.Errorf("notes %q", notes)
	}

	if again := migrateUserNames(configHome, stateHome, runtimeDir); len(again) != 0 {
		t.Errorf("second run noted %q", again)
	}
}

func TestUserConfigFileFor(t *testing.T) {
	home := t.TempDir()
	if got, want := UserConfigFileFor(home), filepath.Join(home, ".config", linuxDirName, ConfigFileName); got != want {
		t.Errorf("nothing saved: %s, want %s", got, want)
	}
	legacy := filepath.Join(home, ".config", legacyLinuxDirName, legacyConfigFileName)
	writeFile(t, legacy, "{}")
	if got := UserConfigFileFor(home); got != legacy {
		t.Errorf("not migrated yet: %s, want %s", got, legacy)
	}
	current := filepath.Join(home, ".config", linuxDirName, ConfigFileName)
	writeFile(t, current, "{}")
	if got := UserConfigFileFor(home); got != current {
		t.Errorf("migrated: %s, want %s", got, current)
	}
}
