package ui

import (
	"os"
	"path/filepath"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"golang.org/x/sys/windows"
)

// downloadsDir is the user's Downloads known folder, which may have been
// moved, else %USERPROFILE%\Downloads.
func downloadsDir() string {
	if dir, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0); err == nil && dir != "" {
		return dir
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Downloads")
	}
	return ""
}

// dropStateDir holds Drop's arrival history, in the user's app data folder.
func dropStateDir() string {
	return config.UserDataDir()
}
