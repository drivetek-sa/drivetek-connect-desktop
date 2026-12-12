package ui

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/fosrl/newt/logger"
)

// The Omarchy bar widget (omarchy-plugin/) shows the org's exit nodes and
// selects one through UI actions (managers.UIActionExitNodeNone and
// managers.UIActionExitNodeBase + ID). It can't see the tray's state, so
// publish() also writes the exit-node part of it to widgetStateFile in the
// user's runtime directory (mode 600, rewritten only when it changes). Exit
// node names come from the server; the widget shows them as plain text.

const widgetStateFile = "exit-nodes.json"

type widgetExitNode struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type widgetExitNodes struct {
	Org string `json:"org"`
	// Running is true while the tunnel is up; the active exit node then is the
	// one olm routes through, otherwise the one the next connect will use.
	Running bool `json:"running"`
	// Changeable is false while the tray's exit node menu is disabled: the
	// server locks it, or the tunnel, account or org is switching.
	Changeable bool             `json:"changeable"`
	Locked     bool             `json:"locked"`
	Active     int              `json:"active"`
	Nodes      []widgetExitNode `json:"nodes"`
}

var (
	widgetStateMu   sync.Mutex
	widgetStateLast []byte
)

func widgetExitNodesFrom(in menuInputs) widgetExitNodes {
	w := widgetExitNodes{
		Org:     in.CurrentOrgID,
		Running: in.TunnelPhase == phaseRunning,
		Locked:  in.ExitNodeLocked,
		Nodes:   []widgetExitNode{},
	}
	signedIn := in.Authenticated && !in.LoggedOut && !in.SessionExpired && !in.Initializing
	if !signedIn {
		return w
	}
	w.Active = in.ActiveExitNodeID
	w.Changeable = !in.TunnelPhase.transitional() && !in.switching() && !in.ExitNodeLocked
	for _, n := range in.ExitNodes {
		w.Nodes = append(w.Nodes, widgetExitNode{ID: n.ID, Name: n.Name})
	}
	return w
}

// writeWidgetState saves the exit-node state for the bar widget. It does
// nothing where there is no runtime directory (Windows).
func writeWidgetState(in menuInputs) {
	data, err := json.Marshal(widgetExitNodesFrom(in))
	if err != nil {
		return
	}
	writeRuntimeFile(widgetStateFile, append(data, '\n'), &widgetStateLast)
}

// writeRuntimeFile atomically replaces name in the widget state directory
// with data (mode 600), unless data equals *last, the last content written.
// It does nothing where there is no runtime directory (Windows).
func writeRuntimeFile(name string, data []byte, last *[]byte) {
	dir := widgetStateDir()
	if dir == "" {
		return
	}
	widgetStateMu.Lock()
	defer widgetStateMu.Unlock()
	if bytes.Equal(data, *last) {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		logger.Debug("Widget state: %v", err)
		return
	}
	tmp := filepath.Join(dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		logger.Debug("Widget state: %v", err)
		return
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		logger.Debug("Widget state: %v", err)
		_ = os.Remove(tmp)
		return
	}
	*last = data
}
