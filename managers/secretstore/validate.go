package secretstore

import (
	"errors"
	"path/filepath"
	"strings"
	"unicode"
)

const maxUserIDLen = 128

// ValidateUserID ensures an account's user id is safe to use as a file name
// component (<userId>.secrets.*) on Windows and Linux. The server chooses the
// id. Pangolin's are 15 lowercase letters and digits; this allows a little
// more (ASCII letters, digits, '-', '_', '.', '@', '+') in case a server
// differs, but nothing a file system gives a meaning to: no separators, no
// ':' (an NTFS alternate data stream), no wildcards or quotes, no control or
// non-ASCII characters, no leading or trailing '.', and no Windows device
// name (CON, NUL, COM1, ...), which Windows opens as a device even with an
// extension after it.
func ValidateUserID(userID string) error {
	if userID == "" {
		return errors.New("user id is empty")
	}
	if len(userID) > maxUserIDLen {
		return errors.New("user id is too long")
	}
	for i := 0; i < len(userID); i++ {
		c := userID[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.', c == '@', c == '+':
		default:
			return errors.New("invalid user id")
		}
	}
	if strings.HasPrefix(userID, ".") || strings.HasSuffix(userID, ".") {
		return errors.New("invalid user id")
	}
	if isWindowsDeviceName(userID) {
		return errors.New("invalid user id")
	}
	return nil
}

// isWindowsDeviceName reports whether name, up to its first '.', is a
// reserved Windows device name.
func isWindowsDeviceName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if len(base) == 4 {
		prefix := strings.ToUpper(base[:3])
		if (prefix == "COM" || prefix == "LPT") && base[3] >= '0' && base[3] <= '9' {
			return true
		}
	}
	return false
}

// ValidateWindowsSID ensures a Windows SID string is safe as a directory name.
func ValidateWindowsSID(sid string) error {
	if sid == "" {
		return errors.New("windows sid is empty")
	}
	if len(sid) > 256 {
		return errors.New("windows sid is too long")
	}
	if !strings.HasPrefix(sid, "S-") {
		return errors.New("invalid windows sid")
	}
	for _, r := range sid {
		if r == '/' || r == '\\' || r == filepath.Separator || unicode.IsControl(r) {
			return errors.New("invalid windows sid")
		}
	}
	return nil
}
