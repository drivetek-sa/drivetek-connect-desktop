package managers

import "testing"

// The bar widget sends these numbers; they must not move.
func TestUIActionValues(t *testing.T) {
	fixed := map[UIAction]uint32{
		UIActionConnect:          3,
		UIActionDisconnect:       4,
		UIActionExitNodeNone:     5,
		UIActionRefreshExitNodes: 6,
		UIActionDropReceiveNow:   7,
		UIActionKeepAliveConnect: 8,
		UIActionDropSendBase:     32768,
		UIActionExitNodeBase:     65536,
	}
	for a, want := range fixed {
		if uint32(a) != want {
			t.Errorf("action %d, want %d", a, want)
		}
	}
}

func TestUIActionRanges(t *testing.T) {
	cases := []struct {
		a        UIAction
		drop     int
		dropOK   bool
		exitNode int
		exitOK   bool
	}{
		{UIActionDropReceiveNow, 0, false, 0, false},
		{UIActionDropSendBase, 0, true, 0, false},
		{UIActionDropSendBase + 3, 3, true, 0, false},
		{UIActionExitNodeBase - 1, 32767, true, 0, false},
		{UIActionExitNodeBase, 0, false, 0, false},
		{UIActionExitNodeBase + 42, 0, false, 42, true},
		{UIActionExitNodeBase + 40000, 0, false, 40000, true},
	}
	for _, c := range cases {
		d, dok := c.a.DropSendIndex()
		e, eok := c.a.ExitNodeID()
		if d != c.drop || dok != c.dropOK || e != c.exitNode || eok != c.exitOK {
			t.Errorf("action %d: drop (%d, %v), exit node (%d, %v)", c.a, d, dok, e, eok)
		}
	}
}
