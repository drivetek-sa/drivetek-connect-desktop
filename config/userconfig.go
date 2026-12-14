package config

import (
	"encoding/json"
	"fmt"
	"strings"
)

// CheckLocalDrivePath returns an error unless path is a plain absolute
// Windows path on a drive letter, such as C:\Users\ana\AppData\Local. The
// Windows manager service checks a user's folder with it before reading their
// config: a UNC path (\\host\share) would make the service authenticate to
// that host, and \\?\ or \\.\ paths, device names (CON, NUL, COM1) and
// alternate data streams reach things other than the user's own files.
//
// It checks only the text, so it is the same on every platform.
func CheckLocalDrivePath(path string) error {
	refuse := func(why string) error {
		return fmt.Errorf("%q is not a plain local path: %s", path, why)
	}
	if len(path) < 3 {
		return refuse("too short")
	}
	drive := path[0] | 0x20 // ASCII lowercase
	if drive < 'a' || drive > 'z' || path[1] != ':' || (path[2] != '\\' && path[2] != '/') {
		return refuse(`it doesn't start with a drive letter, such as C:\`)
	}
	rest := path[3:]
	for _, r := range rest {
		if r < 0x20 || strings.ContainsRune(`:*?"<>|`, r) {
			return refuse(fmt.Sprintf("it contains %q", r))
		}
	}
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' })
	if strings.Contains(strings.ReplaceAll(rest, "/", `\`), `\\`) {
		return refuse("it has an empty folder name")
	}
	for _, part := range parts {
		if part == "." || part == ".." {
			return refuse("it has a . or .. folder")
		}
		// Windows drops trailing dots and spaces, so "a." would name "a".
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return refuse("a folder name ends in a dot or space")
		}
		if isReservedDeviceName(part) {
			return refuse(fmt.Sprintf("%q is a device name", part))
		}
	}
	return nil
}

// isReservedDeviceName reports whether Windows treats name as a device,
// whatever its extension: CON, PRN, AUX, NUL, COM0-9, LPT0-9 (and the
// superscript digits), CONIN$ and CONOUT$.
func isReservedDeviceName(name string) bool {
	base := name
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if r := []rune(base); len(r) == 4 && (string(r[:3]) == "COM" || string(r[:3]) == "LPT") {
		return (r[3] >= '0' && r[3] <= '9') || r[3] == '¹' || r[3] == '²' || r[3] == '³'
	}
	return false
}

// LaunchUIAtLoginEnabledWithUserConfig is LaunchUIAtLoginEnabled for a
// per-user config file the caller has already read, or nil for none. The
// Windows manager service reads the file as the user (see
// ReadUserConfigIn), not as SYSTEM.
func LaunchUIAtLoginEnabledWithUserConfig(userConfig []byte) bool {
	merged := configFromSystemConfig(LoadSystemConfig())
	if len(userConfig) > 0 {
		var cfg Config
		if err := json.Unmarshal(userConfig, &cfg); err == nil {
			merged = mergeConfig(merged, &cfg)
		}
	}
	return openUIAtLogin(merged) || autoConnectAtLogin(merged)
}
