package managers

import "testing"

// A UI launch or quit installs a staged update only when that disconnects
// no other signed-in user's tunnel (installStagedUpdate).
func TestOtherUsersActiveForSessionTunnel(t *testing.T) {
	pretendSignedIn(t, "1001")
	runTunnelOwnedBy(t, "1001", 1001)
	if !otherUsersActiveForSession(1000) {
		t.Error("another user's tunnel doesn't hold back uid 1000's install")
	}
	if otherUsersActiveForSession(1001) {
		t.Error("the tunnel's own user is held back")
	}
}
