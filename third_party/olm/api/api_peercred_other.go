//go:build !linux && !darwin && !windows

package api

// Drivetek: without SO_PEERCRED, a restricted socket is root-only.

import (
	"net"
	"os"
)

func restrictListener(l net.Listener, socketPath, owner string) (net.Listener, error) {
	if err := os.Chmod(socketPath, 0600); err != nil {
		return l, err
	}
	return l, nil
}
