package olm

// Drivetek: tests for the tunnel lifecycle ordering (lifecycleMu, stopGen).

import "testing"

// A stop that takes lifecycleMu before SwitchOrg's queued start cancels the
// start, even though no tunnel was running when the stop ran.
func TestStopCancelsPendingSwitchOrgStart(t *testing.T) {
	o := &Olm{}
	gen := o.stopGen // what SwitchOrg hands its start goroutine
	if err := o.StopTunnel(); err != nil {
		t.Fatal(err)
	}
	o.startTunnel(TunnelConfig{OrgID: "org"}, gen, true)
	if o.tunnelRunning.Load() {
		t.Fatal("the switch's start ran after a later stop")
	}
	if !o.lifecycleMu.TryLock() {
		t.Fatal("startTunnel left lifecycleMu held")
	}
	o.lifecycleMu.Unlock()
}
