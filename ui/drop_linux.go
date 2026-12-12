package ui

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// downloadsDir is the XDG download folder (XDG_DOWNLOAD_DIR in
// user-dirs.dirs), else ~/Downloads.
func downloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	if dir := xdgUserDir(filepath.Join(cfg, "user-dirs.dirs"), "XDG_DOWNLOAD_DIR", home); dir != "" {
		return dir
	}
	return filepath.Join(home, "Downloads")
}

// xdgUserDir reads one entry of a user-dirs.dirs file, as xdg-user-dir does:
// KEY="$HOME/path" or KEY="/absolute/path". It returns "" when the key is
// missing or points at the home folder itself (the spec's "disabled").
func xdgUserDir(file, key, home string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		value, ok := strings.CutPrefix(line, key+"=")
		if !ok {
			continue
		}
		value = strings.Trim(value, `"`)
		if rest, ok := strings.CutPrefix(value, "$HOME"); ok {
			value = home + rest
		}
		if !filepath.IsAbs(value) || filepath.Clean(value) == filepath.Clean(home) {
			return ""
		}
		return filepath.Clean(value)
	}
	return ""
}

// dropStateDir holds Drop's arrival history: $XDG_STATE_HOME/drivetek-connect,
// else ~/.local/state/drivetek-connect.
func dropStateDir() string {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, _ := os.UserHomeDir()
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "drivetek-connect")
}
