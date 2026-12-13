package ui

import (
	"os"
	"path/filepath"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

// widgetStateDir is $XDG_RUNTIME_DIR/drivetek-connect-client (the same name as the
// daemon's /run directory), or "" without a runtime directory.
func widgetStateDir() string {
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		return ""
	}
	return filepath.Join(rt, filepath.Base(config.RuntimeDir()))
}
