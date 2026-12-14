package managers

import (
	"encoding/json"
	"io"
	"os"

	"github.com/fosrl/newt/logger"

	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// tunnelOwnerIn returns the Owner field of the tunnel config at path, which
// only the manager writes (in a folder only root/SYSTEM and administrators
// can write), or "" when it can't be read.
func tunnelOwnerIn(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	var cfg struct {
		Owner string `json:"owner"`
	}
	if err := json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&cfg); err != nil {
		return ""
	}
	return cfg.Owner
}

// tunnelOwnerSignedIn reports whether the user a tunnel's Owner names (a UID
// on Linux, a SID on Windows) has a signed-in session. A tunnel whose owner
// signed out is free for any user to replace or stop, so it can't lock the
// next user out. Replaced in tests.
var tunnelOwnerSignedIn = userKeySignedIn

// userKeySignedIn reports whether key has a signed-in session. When the
// sessions can't be listed the user counts as signed in.
func userKeySignedIn(key string) bool {
	sessions, ok := userKeySessions(key, noSession)
	return !ok || len(sessions) > 0
}

// noSession is a session ID no session has, for userKeySessions' except.
const noSession = ^uint32(0)

// adoptRunningTunnel logs a tunnel still running from before the manager
// restarted. It is left without a session in activeTunnels: which of its
// owner's sessions started it isn't known (a user may be signed in to
// several), and guessing one would let that session's sign-out stop it while
// the owner is still signed in elsewhere. Everything that needs its owner
// reads the Owner in its config instead: tunnelHeldByOther, the owner's
// StopAllTunnels, stopTunnelOfSignedOutOwner once the owner's last session
// signs out, and stopActiveTunnels for an update.
//
// The Windows service calls it once when it starts, which also starts
// gathering the device posture (startPostureRefresher).
func adoptRunningTunnel() {
	startPostureRefresher()
	name := tunnel.DefaultTunnelName
	if !tunnelRunning(name) {
		return
	}
	owner := runningTunnelOwner(name)
	if owner == "" {
		return
	}
	if !userKeySignedIn(owner) {
		logger.Info("Tunnel %s is running but its owner is not signed in", name)
		return
	}
	logger.Info("Tunnel %s is running from before the manager started; it belongs to %s", name, owner)
}

// stopTunnelOfSignedOutOwner stops the tunnel when the user its config names
// has no signed-in session left besides ended (the session that just signed
// out, which may still be listed for a moment). It catches a tunnel the
// manager did not record a session for, as after a manager restart.
func stopTunnelOfSignedOutOwner(ended uint32) {
	name := tunnel.DefaultTunnelName
	tunnelOwnershipLock.Lock()
	defer tunnelOwnershipLock.Unlock()
	if !tunnelRunning(name) {
		return
	}
	owner := runningTunnelOwner(name)
	if owner == "" {
		return
	}
	if sessions, ok := userKeySessions(owner, ended); !ok || len(sessions) > 0 {
		return
	}
	logger.Info("Stopping tunnel %s: its owner signed out", name)
	if err := UninstallTunnel(name); err != nil {
		logger.Error("Failed to stop tunnel %s: %v", name, err)
		return
	}
	activeTunnelsLock.Lock()
	delete(activeTunnels, name)
	activeTunnelsLock.Unlock()
	if tunnel.GetTunnelName() == name || tunnel.GetTunnelName() == "" {
		tunnel.SetState(tunnel.StateStopped)
	}
	IPCServerNotifyTunnelStateChange(tunnel.StateStopped)
}
