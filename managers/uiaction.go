package managers

// UIAction is something another process asks the running UI to do.
type UIAction uint32

const (
	// UIActionOpenUpdate opens the update window, e.g. from the update toast's Open button.
	UIActionOpenUpdate UIAction = iota + 1
	// UIActionShow opens a window when the app is launched again while the UI
	// is already running, so it is reachable even if the tray icon is missing.
	UIActionShow
	// UIActionConnect and UIActionDisconnect turn the tunnel on or off exactly
	// as the tray's connect switch does, for the Omarchy bar widget
	// (omarchy-plugin/). Each does nothing when the tunnel is already there.
	UIActionConnect
	UIActionDisconnect
	// UIActionExitNodeNone stops routing all traffic through an exit node, and
	// UIActionRefreshExitNodes reloads the org's exit nodes, for the bar widget.
	// Both act exactly as the tray's Exit Node menu does.
	UIActionExitNodeNone
	UIActionRefreshExitNodes
	// UIActionDropReceiveNow collects this device's Drop inbox and refreshes
	// the inbox list in drop.json at once, without waiting for the next poll.
	UIActionDropReceiveNow
	// UIActionKeepAliveConnect is sent by the daemon's Always-On keepalive
	// when this user's tunnel has been down for a while. The UI connects
	// quietly if it can (signed in, set up, tunnel stopped) and does nothing
	// otherwise; the daemon asks again later with a growing delay.
	UIActionKeepAliveConnect
)

// UIActionDropSendBase plus an index into drop.json's "inboxes" asks the UI
// to send files to that inbox: it opens the file picker, titled with the
// inbox's name so the user sees where the files go before choosing them, as
// the tray's "Send File To" menu does. It stays below UIActionExitNodeBase,
// whose IDs have no upper bound.
const UIActionDropSendBase UIAction = 1 << 15

// DropSendIndex returns the inbox index a send-to-inbox action carries, and
// false for any other action.
func (a UIAction) DropSendIndex() (int, bool) {
	if a < UIActionDropSendBase || a >= UIActionExitNodeBase {
		return 0, false
	}
	return int(a - UIActionDropSendBase), true
}

// UIActionExitNodeBase plus a gateway site resource ID selects that exit node,
// as picking it in the tray's Exit Node menu does. The daemon passes any
// uint32 through, so this needs no daemon change.
const UIActionExitNodeBase UIAction = 1 << 16

// ExitNodeID returns the gateway site resource ID a select-exit-node action
// carries, and false for any other action.
func (a UIAction) ExitNodeID() (int, bool) {
	if a <= UIActionExitNodeBase {
		return 0, false
	}
	return int(a - UIActionExitNodeBase), true
}
