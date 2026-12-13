package config

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// linuxDirName names this app's directories under XDG, /etc, /var and /run,
// as the binary, package and service are named. The CLI (drivetek-connect)
// keeps its own files under drivetek-connect-cli, with some of the same
// names (accounts.json), so the two stay apart.
const linuxDirName = "drivetek-connect-client"

// UserDataDir is the per-user directory for config, accounts and caches:
// $XDG_CONFIG_HOME/drivetek-connect-client, normally
// ~/.config/drivetek-connect-client.
func UserDataDir() string {
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, linuxDirName)
	}
	return filepath.Join(homeDir(), ".config", linuxDirName)
}

// GetProgramDataDir returns the daemon's state directory, /var/lib/drivetek-connect-client.
func GetProgramDataDir() string {
	return filepath.Join("/var/lib", linuxDirName)
}

// GetLogDir returns the log directory: /var/log/drivetek-connect-client for
// the root daemon, and $XDG_STATE_HOME/drivetek-connect-client/logs
// (normally ~/.local/state/drivetek-connect-client/logs) for the UI, which
// runs as the user and cannot write under /var/log.
func GetLogDir() string {
	if os.Geteuid() == 0 {
		return DaemonLogDir()
	}
	return filepath.Join(UserStateDir(), "logs")
}

// UserStateDir is the per-user state directory (logs, Drop's history):
// $XDG_STATE_HOME/drivetek-connect-client, normally
// ~/.local/state/drivetek-connect-client.
func UserStateDir() string {
	return filepath.Join(stateHome(), linuxDirName)
}

// stateHome is $XDG_STATE_HOME, normally ~/.local/state.
func stateHome() string {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" || !filepath.IsAbs(state) {
		state = filepath.Join(homeDir(), ".local", "state")
	}
	return state
}

// DaemonLogDir is where the root daemon and tunnels log, /var/log/drivetek-connect-client.
func DaemonLogDir() string {
	return filepath.Join("/var/log", linuxDirName)
}

// RuntimeDir holds the daemon's sockets and tunnel configs,
// /run/drivetek-connect-client.
func RuntimeDir() string {
	return filepath.Join("/run", linuxDirName)
}

// systemConfigPath is the machine-wide config file,
// /etc/drivetek-connect-client/drivetek-connect.json, or an earlier
// version's until the daemon moves it.
func systemConfigPath() string {
	path := configFileIn(filepath.Join("/etc", linuxDirName))
	if _, err := os.Lstat(path); err != nil {
		legacy := filepath.Join("/etc", legacyLinuxDirName, legacyConfigFileName)
		if _, err := os.Lstat(legacy); err == nil {
			return legacy
		}
	}
	return path
}

// isLaptop reports whether the kernel exposes a system battery.
func isLaptop() bool {
	entries, err := os.ReadDir("/sys/class/power_supply")
	if err != nil {
		return false
	}
	for _, e := range entries {
		base := filepath.Join("/sys/class/power_supply", e.Name())
		typ, err := os.ReadFile(filepath.Join(base, "type"))
		if err != nil || strings.TrimSpace(string(typ)) != "Battery" {
			continue
		}
		// Peripheral batteries (mice, headsets) report scope "Device".
		if scope, err := os.ReadFile(filepath.Join(base, "scope")); err == nil &&
			strings.TrimSpace(string(scope)) == "Device" {
			continue
		}
		return true
	}
	return false
}

// homeDir returns $HOME, or the home directory from the user database when
// $HOME is unset (as it can be for services).
func homeDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return "/"
}

// UserDataDirFor is UserDataDir for the user whose home directory is home,
// for the root daemon, which can't see the user's environment.
func UserDataDirFor(home string) string {
	return filepath.Join(home, ".config", linuxDirName)
}

// UserConfigFileFor is the config file of the user whose home directory is
// home, for the root daemon: drivetek-connect.json in UserDataDirFor(home),
// or what an earlier version saved there until the user's UI moves it.
func UserConfigFileFor(home string) string {
	path := configFileIn(UserDataDirFor(home))
	if _, err := os.Lstat(path); err != nil {
		legacy := filepath.Join(home, ".config", legacyLinuxDirName, legacyConfigFileName)
		if _, err := os.Lstat(legacy); err == nil {
			return legacy
		}
	}
	return path
}
