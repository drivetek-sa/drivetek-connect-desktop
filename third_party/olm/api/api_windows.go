//go:build windows
// +build windows

package api

import (
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"github.com/fosrl/newt/logger"
	"golang.org/x/sys/windows"
)

// createSocketListener creates a Windows named pipe listener. When restricted
// (Drivetek), only SYSTEM, administrators and the owner SID may open it, so
// no other user can connect or create a pipe instance under its name. The
// owner's write access includes creating instances (FILE_APPEND_DATA), which
// clients that dial with GENERIC_WRITE, such as the CLI, need.
func createSocketListener(pipePath string, restricted bool, owner string) (net.Listener, error) {
	// Ensure the pipe path has the correct format
	if pipePath[0] != '\\' {
		pipePath = `\\.\pipe\` + pipePath
	}

	// Create a pipe configuration that allows everyone to write
	config := &winio.PipeConfig{
		// Set security descriptor to allow everyone full access
		// This SDDL string grants full access to Everyone (WD) and to the current owner (OW)
		SecurityDescriptor: "D:(A;;GA;;;WD)(A;;GA;;;OW)",
	}
	if restricted {
		sddl := "D:P(A;;GA;;;SY)(A;;GA;;;BA)"
		if owner != "" {
			if _, err := windows.StringToSid(owner); err != nil {
				return nil, fmt.Errorf("API pipe owner is not a SID: %q", owner)
			}
			sddl += "(A;;GRGW;;;" + owner + ")"
		}
		config.SecurityDescriptor = sddl
	}

	// Create a named pipe listener using go-winio with the configuration
	listener, err := winio.ListenPipe(pipePath, config)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on named pipe: %w", err)
	}

	logger.Debug("Created named pipe at %s (restricted: %v)", pipePath, restricted)
	return listener, nil
}

// cleanupSocket is a no-op on Windows as named pipes are automatically cleaned up
func cleanupSocket(pipePath string) {
	logger.Debug("Named pipe %s will be automatically cleaned up", pipePath)
}
