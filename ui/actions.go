package ui

import (
	"fmt"
	"strings"

	"github.com/fosrl/newt/logger"
	"github.com/pkg/browser"
	"github.com/t1nk333r/drivetek-connect-desktop/managers"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// The links the app opens; the frontend's are in ui/frontend/src/lib.ts.
const (
	urlDocs     = "https://github.com/t1nk333r/drivetek-connect-desktop/blob/drivetek/DRIVETEK.md"
	urlSource   = "https://github.com/t1nk333r/drivetek-connect-desktop"
	urlUpstream = "https://github.com/fosrl/windows-linux"
)

func openURL(url string) {
	if err := browser.OpenURL(url); err != nil {
		// Sign-in URLs carry the device code and the email in the query.
		logger.Error("Failed to open %s: %v", redactURLForLog(url), err)
	}
}

// invokeMenuItem runs the action for a tray popup item. It is called on a
// service goroutine, so it may block.
func invokeMenuItem(id string) {
	// Like the macOS menu, the popup stays open for the connect switch, for
	// account and organization switches so their progress shows, and for exit
	// node selection so the checkmark just moves.
	keepOpen := id == menuIDConnect || strings.HasPrefix(id, menuPrefixAccount) || strings.HasPrefix(id, menuPrefixOrg) ||
		id == menuIDExitNodeNone || strings.HasPrefix(id, menuPrefixExitNode) || strings.HasPrefix(id, menuPrefixResourceExitNode)
	if !keepOpen {
		hideTrayPopup()
	}

	switch {
	case id == menuIDUpdate:
		showUpdateWindow()
	case id == menuIDReAuth:
		// Log in again to the active account, from Settings > Accounts.
		var hostname string
		if accountManager != nil {
			if active, _ := accountManager.ActiveAccount(); active != nil {
				hostname = active.Hostname
			}
		}
		showSettingsWindow(settingsTabAccounts, &LoginRequest{Hostname: hostname})
	case id == menuIDConnect:
		toggleConnection()
	case id == menuIDLogin, id == menuIDAddAccount:
		showSettingsWindow(settingsTabAccounts, &LoginRequest{})
	case id == menuIDOpenSetup:
		showOnboardingWindow()
	case id == menuIDManageAccounts:
		showSettingsWindow(settingsTabAccounts, nil)
	case id == menuIDLogout:
		logout()
	case id == menuIDSettings:
		showSettingsWindow(settingsTabGeneral, nil)
	case id == menuIDQuit:
		quit()
	case id == menuIDOpenStatus:
		showSettingsWindow(settingsTabStatus, nil)
	case id == menuIDDocs:
		openURL(urlDocs)
	case id == menuIDCheckUpdates:
		checkForUpdates()
	case id == menuIDInstallCLI:
		showCLIWindow()
	case strings.HasPrefix(id, menuPrefixAccount):
		switchAccount(strings.TrimPrefix(id, menuPrefixAccount))
	case strings.HasPrefix(id, menuPrefixOrg):
		selectOrganization(strings.TrimPrefix(id, menuPrefixOrg))
	case isResourceAction(id):
		invokeResourceAction(id)
	case id == menuIDExitNodeNone:
		disableExitNode()
	case strings.HasPrefix(id, menuPrefixExitNode):
		selectExitNode(strings.TrimPrefix(id, menuPrefixExitNode))
	case id == menuIDDropOpen, strings.HasPrefix(id, menuPrefixDropSend):
		invokeDropAction(id)
	default:
		logger.Error("Unknown tray menu item %q", id)
	}
}

func toggleConnection() {
	if tunnelManager == nil {
		logger.Error("Tunnel manager not initialized")
		showConnectionErrorNotification("Connection Error", "Tunnel manager is not initialized. Please restart the application.")
		return
	}

	// Allow disconnect for any state other than Stopped or Stopping so users
	// can cancel the connection process at any time.
	switch state := tunnelManager.State(); state {
	case tunnel.StateStopped:
		// Connecting needs setup to be finished; open it instead, like macOS.
		if onboardingNeeded() {
			showOnboardingWindow()
			return
		}
		on := true
		setPendingTunnel(&on)
		setConnectionError("")
		publish()
		openStatusTabOnConnect()
		// Connect turns Always-On on and it stays on if this attempt fails,
		// so the keepalive keeps trying until the user disconnects.
		setAlwaysOn(true)
		quietRepeatedConnectErrors.Store(false)
		if err := tunnelManager.Connect(); err != nil {
			logger.Error("Failed to start tunnel: %v", err)
			setPendingTunnel(nil)
			notifyConnectionError(err, "Connection Failed")
		}
	case tunnel.StateStopping:
		// The connect switch is disabled while stopping.
		return
	default:
		logger.Info("Disconnecting...")
		off := false
		setPendingTunnel(&off)
		publish()
		// Disconnect pauses Always-On until the next Connect.
		setAlwaysOn(false)
		if err := tunnelManager.Disconnect(); err != nil {
			logger.Error("Failed to stop tunnel: %v", err)
			setPendingTunnel(nil)
			notifyConnectionError(err, "Disconnect Failed")
		}
	}
	// The state callback may have fired before the pending value was set.
	onTunnelStateForMenu(tunnelManager.State())
	publish()
}

// setConnection turns the tunnel on or off for a request from outside the UI
// (the Omarchy bar widget, through the daemon). It goes through
// toggleConnection, so onboarding, always-on and error reporting behave as for
// the tray switch, and it does nothing when the tunnel is already in the
// requested state or still stopping.
func setConnection(on bool) {
	if tunnelManager == nil {
		toggleConnection() // reports the missing tunnel manager
		return
	}
	state := tunnelManager.State()
	if state == tunnel.StateStopping || on == (state != tunnel.StateStopped) {
		return
	}
	toggleConnection()
}

func openStatusTabOnConnect() {
	if configManager == nil || !configManager.GetOpenStatusTabOnConnect() {
		return
	}
	showSettingsWindow(settingsTabStatus, nil)
}

func switchAccount(userID string) {
	if accountManager == nil || authManager == nil {
		return
	}
	if !accountManager.HasAccount(userID) {
		logger.Error("Account %s no longer exists", userID)
		publish()
		return
	}
	if active, _ := accountManager.ActiveAccount(); active != nil && active.UserID == userID {
		return
	}
	stateMu.RLock()
	busy := switchingAccountID != "" || switchingOrgID != "" || loggingOut || removingAccountID != ""
	stateMu.RUnlock()
	if busy {
		return
	}
	// A connection error belongs to the account it happened on.
	setConnectionError("")
	setSwitchingAccount(userID)
	defer setSwitchingAccount("")

	// Switching users requires the tunnel to go down. Going through the
	// tunnel manager also stops its status polling for the old account.
	logger.Info("Stopping tunnel before switching accounts")
	if err := stopTunnelForAccountSwitch(); err != nil {
		logger.Error("Failed to shut down tunnel before switch: %v", err)
		showError(nil, "Tunnel Shutdown Failed", fmt.Sprintf("Failed to shut down tunnel before switching accounts: %v", err))
		publish()
		return
	}

	if err := authManager.SwitchAccount(userID); err != nil {
		logger.Error("Failed to switch account: %v", err)
		showError(nil, "Switching Account Failed", fmt.Sprintf("Failed to switch account: %v", err))
		publish()
		return
	}
	publish()
	// The org changed with the account: fetch its server settings and show it in
	// the settings window, so changes there are saved for the right org.
	refreshSettingsForCurrentOrg()
	refreshExitNodes()
}

func stopTunnelForAccountSwitch() error {
	if tunnelManager == nil {
		return managers.IPCClientStopTunnel()
	}
	return tunnelManager.StopForAccountSwitch()
}

func selectOrganization(orgID string) {
	if authManager == nil {
		return
	}
	if org := authManager.CurrentOrg(); org != nil && org.Id == orgID {
		return
	}
	stateMu.RLock()
	busy := switchingAccountID != "" || switchingOrgID != "" || loggingOut || removingAccountID != ""
	stateMu.RUnlock()
	if busy {
		return
	}
	setConnectionError("")
	setSwitchingOrg(orgID)
	defer setSwitchingOrg("")
	var found bool
	for _, org := range authManager.Organizations() {
		if org.Id != orgID {
			continue
		}
		found = true
		org := org
		if err := authManager.SelectOrganization(&org); err != nil {
			logger.Error("Failed to select organization: %v", err)
			showError(nil, "Organization Selection Failed", fmt.Sprintf("Failed to select organization: %v", err))
			break
		}
		publish()
		// An active tunnel is stopped and started again for the new org, so
		// the manager applies that org's settings (see
		// tunnel.Manager.ReconnectForOrgSwitch). Always-On stays as it was;
		// if the new connect fails, the keepalive retries as for any failed
		// connect.
		if tunnelManager != nil {
			if err := tunnelManager.ReconnectForOrgSwitch(); err != nil {
				logger.Error("Failed to reconnect the tunnel for the new organization: %v", err)
				notifyConnectionError(err, "Connection Failed")
			}
		}
		syncExitNodeAfterOrgSwitch(org.Id)
		break
	}
	if !found {
		logger.Error("Organization %s no longer exists", orgID)
	}
	publish()
}

// logout signs out of the active account and removes it, like the macOS
// client's Log Out.
func logout() {
	if accountManager == nil {
		return
	}
	if id := accountManager.GetActiveUserID(); id != "" {
		deleteAccount(id)
	}
}

// quit stops any active tunnels and exits the UI process. The manager service
// keeps running. Quitting pauses Always-On until the next Connect, so the
// daemon doesn't start the app again.
func quit() {
	setAlwaysOn(false)
	_ = managers.IPCClientStopAllTunnels() // ignore errors (e.g. no manager connection)
	app.Quit()
}
