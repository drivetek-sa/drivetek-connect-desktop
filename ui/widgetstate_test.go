package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/managers"
)

func TestWidgetExitNodesFrom(t *testing.T) {
	in := menuInputs{
		Authenticated:    true,
		CurrentOrgID:     "org1",
		TunnelPhase:      phaseRunning,
		ExitNodes:        []menuExitNode{{ID: 11, Name: "mullvad-exit"}, {ID: 12, Name: "home"}},
		ActiveExitNodeID: 11,
	}
	w := widgetExitNodesFrom(in)
	if !w.Running || !w.Changeable || w.Active != 11 || len(w.Nodes) != 2 || w.Nodes[1].Name != "home" || w.Org != "org1" {
		t.Fatalf("signed in, running: %+v", w)
	}

	in.TunnelPhase = phaseStarting
	if widgetExitNodesFrom(in).Changeable {
		t.Fatal("changeable while the tunnel is starting")
	}
	in.TunnelPhase = phaseRunning
	in.SwitchingOrgID = "org2"
	if widgetExitNodesFrom(in).Changeable {
		t.Fatal("changeable while switching orgs")
	}
	in.SwitchingOrgID = ""
	in.ExitNodeLocked = true
	if w := widgetExitNodesFrom(in); w.Changeable || !w.Locked {
		t.Fatalf("locked: %+v", w)
	}
	in.ExitNodeLocked = false

	in.SessionExpired = true
	if w := widgetExitNodesFrom(in); len(w.Nodes) != 0 || w.Active != 0 || w.Changeable {
		t.Fatalf("session expired should list nothing: %+v", w)
	}
	in.SessionExpired = false
	in.Authenticated = false
	w = widgetExitNodesFrom(in)
	if w.Nodes == nil {
		t.Fatal("nodes must encode as [], not null")
	}
	if len(w.Nodes) != 0 {
		t.Fatalf("signed out should list nothing: %+v", w)
	}
}

func TestWriteWidgetState(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the widget state is Linux-only")
	}
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	widgetStateLast = nil

	writeWidgetState(menuInputs{Authenticated: true, CurrentOrgID: "o", TunnelPhase: phaseRunning,
		ExitNodes: []menuExitNode{{ID: 7, Name: "x"}}, ActiveExitNodeID: 7})

	path := filepath.Join(widgetStateDir(), widgetStateFile)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	var got widgetExitNodes
	if err := json.Unmarshal(raw, &got); err != nil || got.Active != 7 || len(got.Nodes) != 1 {
		t.Fatalf("%s: %v", raw, err)
	}

	// Unchanged state is not rewritten.
	_ = os.Remove(path)
	writeWidgetState(menuInputs{Authenticated: true, CurrentOrgID: "o", TunnelPhase: phaseRunning,
		ExitNodes: []menuExitNode{{ID: 7, Name: "x"}}, ActiveExitNodeID: 7})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("rewrote unchanged state")
	}
}

func TestUIActionExitNodeID(t *testing.T) {
	cases := []struct {
		action managers.UIAction
		id     int
		ok     bool
	}{
		{managers.UIActionConnect, 0, false},
		{managers.UIActionExitNodeNone, 0, false},
		{managers.UIActionExitNodeBase, 0, false},
		{managers.UIActionExitNodeBase + 11, 11, true},
	}
	for _, c := range cases {
		id, ok := c.action.ExitNodeID()
		if id != c.id || ok != c.ok {
			t.Errorf("%d: got %d %v, want %d %v", c.action, id, ok, c.id, c.ok)
		}
	}
	if managers.UIActionExitNodeNone != 5 || managers.UIActionRefreshExitNodes != 6 {
		t.Fatal("the bar widget sends 5 and 6; keep these values")
	}
}
