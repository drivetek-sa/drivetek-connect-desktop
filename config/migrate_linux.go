package config

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"time"
)

// legacyLinuxDirName named this app's Linux directories before 1.5, when the
// binary was drivetek-connect. The CLI's binary has that name now.
const legacyLinuxDirName = "drivetek-connect"

// legacyDaemonWait is how long the daemon waits for an older daemon to stop
// before moving its files.
const legacyDaemonWait = 15 * time.Second

// MigrateSystemNames moves what the daemon of an earlier version saved under
// the old names: /var/lib and /var/log/drivetek-connect move to
// drivetek-connect-client, the logs become drivetek-connect.log, and the
// machine config /etc/drivetek-connect/pangolin.json becomes
// /etc/drivetek-connect-client/drivetek-connect.json. A stale
// /run/drivetek-connect is removed. The daemon runs it as root before it
// opens its log.
func MigrateSystemNames() MigrationNotes {
	return migrateSystemNames("/", legacyDaemonWait)
}

func migrateSystemNames(root string, wait time.Duration) MigrationNotes {
	var notes MigrationNotes
	oldRun := filepath.Join(root, "run", legacyLinuxDirName)
	oldSocket := filepath.Join(oldRun, "manager.sock")
	// The packages stop the old service before starting this one; wait in
	// case something else still runs it, so its last writes come along.
	deadline := time.Now().Add(wait)
	for legacyDaemonRunning(oldSocket) && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}

	// .removed is the old package's "was removed" marker for its own
	// scripts; the new package keeps its own.
	moveLegacyDir(filepath.Join(root, "var", "lib", legacyLinuxDirName),
		filepath.Join(root, "var", "lib", linuxDirName), map[string]bool{".removed": true}, &notes)
	newLog := filepath.Join(root, "var", "log", linuxDirName)
	moveLegacyDir(filepath.Join(root, "var", "log", legacyLinuxDirName), newLog, nil, &notes)
	migrateLogFiles(newLog, &notes)
	// /etc is the administrator's: only the machine config moves.
	moveLegacyEntries(filepath.Join(root, "etc", legacyLinuxDirName), filepath.Join(root, "etc", linuxDirName),
		map[string]string{legacyConfigFileName: ConfigFileName}, &notes)

	if _, err := os.Lstat(oldRun); err == nil {
		if legacyDaemonRunning(oldSocket) {
			notes.addf("left %s: an older daemon still answers on it", oldRun)
		} else if err := os.RemoveAll(oldRun); err != nil {
			notes.addf("failed to remove the stale %s: %v", oldRun, err)
		} else {
			notes.addf("removed the stale %s", oldRun)
		}
	}
	return notes
}

// legacyDaemonRunning reports whether a daemon answers on socket.
func legacyDaemonRunning(socket string) bool {
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// MigrateUserNames moves what an earlier version's UI saved for this user:
// its files in ~/.config/drivetek-connect (accounts, settings) and
// ~/.local/state/drivetek-connect (logs, Drop's history) move to
// drivetek-connect-client, pangolin.json becomes drivetek-connect.json, and
// the bar widget's old state file goes. The UI runs it before it opens its
// log.
func MigrateUserNames() MigrationNotes {
	configHome, err := os.UserConfigDir()
	if err != nil {
		configHome = filepath.Join(homeDir(), ".config")
	}
	return migrateUserNames(configHome, stateHome(), os.Getenv("XDG_RUNTIME_DIR"))
}

// legacyUserConfigFiles are the files earlier versions kept in
// ~/.config/drivetek-connect, with their new names. Only these move: people
// keep other things in that folder (the owner's release signing keys live
// there), and those stay where they are.
var legacyUserConfigFiles = map[string]string{
	AccountsFileName:          AccountsFileName,
	legacyConfigFileName:      ConfigFileName,
	"fingerprint_cache.json":  "fingerprint_cache.json",
	"gnome-extension-enabled": "gnome-extension-enabled",
}

// legacyUserStateFiles are what earlier versions kept in
// ~/.local/state/drivetek-connect.
var legacyUserStateFiles = map[string]string{
	"logs":               "logs",
	"drop-received.json": "drop-received.json",
}

func migrateUserNames(configHome, stateHome, runtimeDir string) MigrationNotes {
	var notes MigrationNotes
	moveLegacyEntries(filepath.Join(configHome, legacyLinuxDirName), filepath.Join(configHome, linuxDirName),
		legacyUserConfigFiles, &notes)

	newState := filepath.Join(stateHome, linuxDirName)
	moveLegacyEntries(filepath.Join(stateHome, legacyLinuxDirName), newState, legacyUserStateFiles, &notes)
	migrateLogFiles(filepath.Join(newState, "logs"), &notes)

	// The bar widget state is rewritten under the new name while the app
	// runs; the old copy would only look stale.
	if runtimeDir != "" {
		oldRun := filepath.Join(runtimeDir, legacyLinuxDirName)
		if err := os.Remove(filepath.Join(oldRun, "drop.json")); err == nil {
			notes.addf("removed the old %s", filepath.Join(oldRun, "drop.json"))
		} else if !errors.Is(err, os.ErrNotExist) {
			notes.addf("failed to remove %s: %v", filepath.Join(oldRun, "drop.json"), err)
		}
		_ = os.Remove(oldRun) // only if empty
	}
	return notes
}
