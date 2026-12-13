package ui

import (
	"sync/atomic"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/auth"
	"github.com/t1nk333r/drivetek-connect-desktop/managers"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

const (
	startupRetryInitialDelay = 2 * time.Second
	startupRetryMaxDelay     = 5 * time.Minute
)

// quietRepeatedConnectErrors is set while the keepalive, not the user, is
// connecting: a tunnel error that is already shown is then not notified
// again, since the keepalive retries every couple of minutes.
var quietRepeatedConnectErrors atomic.Bool

// alwaysOnEnabled reports this user's Always-On. The manager holds it (and on
// Linux saves it, and `drivetek-connect-client --keepalive` can change it from a
// shell), so it is asked each time; the last known value covers a lost
// manager connection.
func alwaysOnEnabled() bool {
	enabled, err := managers.IPCClientAlwaysOnState()
	alwaysOnMutex.Lock()
	defer alwaysOnMutex.Unlock()
	if err == nil {
		alwaysOn = enabled
	}
	return alwaysOn
}

// setAlwaysOn tells the manager this user's Always-On. It is always sent,
// since the manager's value may have changed without this UI knowing.
func setAlwaysOn(enabled bool) {
	alwaysOnMutex.Lock()
	alwaysOn = enabled
	alwaysOnMutex.Unlock()
	if err := managers.IPCClientSetAlwaysOn(enabled); err != nil {
		logger.Error("Failed to tell the manager Always-On is %v: %v", enabled, err)
	}
}

// handleAlwaysOnStopped runs when the tunnel reaches Stopped. Only the user
// turns Always-On off (Disconnect, Quit, signing out, or
// `drivetek-connect-client --keepalive pause`); a tunnel that stops for any other
// reason is reconnected while it is on. A lost tunnel reconnects at once; one
// stopped by an error is left to the daemon's keepalive, which retries with a
// growing delay (Linux).
func handleAlwaysOnStopped() {
	if tunnelManager == nil {
		return
	}
	switch tunnelManager.TakeStopReason() {
	case tunnel.StopReasonLost:
		if !alwaysOnEnabled() {
			return
		}
		go reconnectAlwaysOn()
	}
}

func reconnectAlwaysOn() {
	if tunnelManager == nil {
		return
	}
	logger.Info("Always-On: reconnecting after the tunnel dropped")
	if err := tunnelManager.Connect(); err != nil {
		logger.Error("Always-On reconnect failed: %v", err)
		notifyConnectionError(err, "Connection Failed")
		publish()
	}
}

// keepAliveConnect answers the daemon's keepalive (UIActionKeepAliveConnect):
// it connects if Always-On is on, the app is set up and signed in, and the
// tunnel is stopped, and otherwise does nothing. A failure is logged and
// shown in the app but not notified, since the daemon asks again; the same
// error notification would otherwise repeat every couple of minutes.
func keepAliveConnect() {
	am := authManager
	switch {
	case tunnelManager == nil || am == nil:
		return
	case !alwaysOnEnabled():
		logger.Info("Keepalive: Always-On is paused; not connecting")
		return
	case onboardingNeeded():
		logger.Info("Keepalive: setup is not finished; not connecting")
		return
	case !am.IsAuthenticated():
		logger.Info("Keepalive: not signed in; not connecting")
		return
	case !tunnelIsStopped():
		// The daemon sees no tunnel process. If this UI still shows one
		// starting or up, it died unnoticed: stopping it as lost makes
		// handleAlwaysOnStopped reconnect.
		tunnelManager.StopIfTunnelGone()
		return
	}
	if am.IsServerDown() {
		_ = am.CheckHealthAndSetState()
		if am.IsServerDown() {
			logger.Info("Keepalive: server unreachable; not connecting yet")
			return
		}
		// As in waitForServer: the account wasn't loaded while it was down.
		if err := am.Initialize(); err != nil {
			logger.Error("Keepalive: failed to reload account: %v", err)
		}
		publish()
	}
	if !am.IsAuthenticated() || am.SessionExpired() || am.CurrentOrg() == nil {
		logger.Info("Keepalive: not signed in or no organization selected; not connecting")
		return
	}
	if !tunnelIsStopped() {
		return
	}
	logger.Info("Keepalive: the tunnel is down; connecting")
	quietRepeatedConnectErrors.Store(true)
	if err := tunnelManager.Connect(); err != nil {
		logger.Error("Keepalive connect failed: %v", err)
		message := err.Error()
		if connErr, ok := err.(*tunnel.ConnectionError); ok {
			message = connErr.Message
		}
		setConnectionError(message)
	}
	publish()
}

func tunnelIsStopped() bool {
	if tunnelManager == nil {
		return false
	}
	state := tunnelManager.State()
	return state == tunnel.StateStopped || state == tunnel.StateStopping
}

// waitForServer retries the server health check with exponential backoff until
// it passes or keepWaiting returns false. On success it reloads auth, because
// Initialize skips loading the user and organizations while the server is down.
func waitForServer(am *auth.AuthManager, label string, keepWaiting func() bool) bool {
	delay := startupRetryInitialDelay
	for {
		logger.Info("%s: server health check failed, retrying in %v", label, delay)
		time.Sleep(delay)
		if !am.IsAuthenticated() || !keepWaiting() {
			logger.Info("%s: stopped waiting for the server", label)
			return false
		}
		_ = am.CheckHealthAndSetState()
		if !am.IsServerDown() {
			logger.Info("%s: server is reachable, reloading account", label)
			if err := am.Initialize(); err != nil {
				logger.Error("%s: failed to reload account: %v", label, err)
			}
			publish()
			return true
		}
		delay *= 2
		if delay > startupRetryMaxDelay {
			delay = startupRetryMaxDelay
		}
	}
}

// adoptRunningTunnel shows a tunnel that is already running when the UI starts
// (for example after signing back in), so auto-connect and Always-On resume
// see it as active instead of replacing it. Only the signed-in user's
// organization's tunnel is adopted.
func adoptRunningTunnel(am *auth.AuthManager) {
	if tunnelManager == nil || am == nil || !am.IsAuthenticated() {
		return
	}
	orgID := ""
	if org := am.CurrentOrg(); org != nil {
		orgID = org.Id
	}
	if tunnelManager.AdoptRunningTunnel(orgID) {
		publish()
	}
}

// resumeAlwaysOn reconnects after the UI restarts while Always-On is set.
func resumeAlwaysOn(am *auth.AuthManager) {
	setAlwaysOn(true)
	if am == nil || !am.IsAuthenticated() {
		logger.Info("Always-On resume skipped: not signed in")
		publish()
		return
	}
	if am.IsServerDown() {
		keepWaiting := func() bool { return alwaysOnEnabled() && tunnelIsStopped() }
		if !waitForServer(am, "Always-On resume", keepWaiting) {
			return
		}
	}
	if !am.IsAuthenticated() || am.SessionExpired() || am.CurrentOrg() == nil {
		logger.Info("Always-On resume skipped: not signed in or no organization selected")
		publish()
		return
	}
	if tunnelManager == nil {
		logger.Error("Always-On resume skipped: tunnel manager is not initialized")
		return
	}
	state := tunnelManager.State()
	if state != tunnel.StateStopped && state != tunnel.StateStopping {
		logger.Info("Always-On resume: tunnel already active")
		publish()
		return
	}
	if err := tunnelManager.Connect(); err != nil {
		logger.Error("Always-On resume failed: %v", err)
		notifyConnectionError(err, "Connection Failed")
		publish()
	}
}

// autoConnect starts the tunnel when the app starts and connect-at-start is enabled.
// It does nothing when the user is signed out, the session needs
// re-authentication, or no organization is selected. A failed connect shows
// the same error notification as the tray Connect action.
func autoConnect(am *auth.AuthManager) {
	if am == nil || !am.IsAuthenticated() {
		logger.Info("Auto-connect skipped: not signed in")
		return
	}
	if am.IsServerDown() {
		if !waitForServer(am, "Auto-connect", tunnelIsStopped) {
			return
		}
	}
	if !am.IsAuthenticated() || am.SessionExpired() || am.CurrentOrg() == nil {
		logger.Info("Auto-connect skipped: not signed in or no organization selected")
		return
	}
	if tunnelManager == nil {
		logger.Error("Auto-connect skipped: tunnel manager is not initialized")
		return
	}

	setAlwaysOn(true)

	state := tunnelManager.State()
	if state != tunnel.StateStopped && state != tunnel.StateStopping {
		logger.Info("Auto-connect: tunnel already active")
		publish()
		return
	}

	if err := tunnelManager.Connect(); err != nil {
		logger.Error("Auto-connect failed: %v", err)
		notifyConnectionError(err, "Connection Failed")
		publish()
	}
}
