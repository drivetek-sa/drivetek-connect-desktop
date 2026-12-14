package managers

import (
	"os"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// A standard user may not replace or stop another user's running tunnel; an
// administrator may, and a tunnel that is no longer running is fair game.
func TestTunnelHeldByOther(t *testing.T) {
	name := tunnel.DefaultTunnelName
	activeTunnelsLock.Lock()
	activeTunnels[name] = 1000
	activeTunnelsLock.Unlock()
	tunnelProcsLock.Lock()
	tunnelProcs[name] = &tunnelProcess{}
	tunnelProcsLock.Unlock()
	t.Cleanup(func() {
		activeTunnelsLock.Lock()
		delete(activeTunnels, name)
		activeTunnelsLock.Unlock()
		tunnelProcsLock.Lock()
		delete(tunnelProcs, name)
		tunnelProcsLock.Unlock()
	})

	owner := &ManagerService{session: 1000}
	other := &ManagerService{session: 1001}
	admin := &ManagerService{session: 1002, elevatedToken: 1}

	if owner.tunnelHeldByOther(name) {
		t.Error("the owner is locked out of their own tunnel")
	}
	if !other.tunnelHeldByOther(name) {
		t.Error("another user may take over the tunnel")
	}
	if admin.tunnelHeldByOther(name) {
		t.Error("an administrator is locked out")
	}

	tunnelProcsLock.Lock()
	delete(tunnelProcs, name)
	tunnelProcsLock.Unlock()
	if other.tunnelHeldByOther(name) {
		t.Error("a stopped tunnel still blocks other users")
	}
}

// Quit stops the manager for everyone, so a standard user may not.
func TestQuitNeedsAdmin(t *testing.T) {
	s := &ManagerService{session: 1000}
	if _, err := s.Quit(false); err != errNotAdmin {
		t.Errorf("Quit by a standard user: %v, want errNotAdmin", err)
	}
}

// A running tunnel the manager has no record of (as after a restart) is
// judged by the owner in its config file.
func TestTunnelHeldByOtherFromConfig(t *testing.T) {
	name := tunnel.DefaultTunnelName
	path := t.TempDir() + "/olm.json"
	if err := os.WriteFile(path, []byte(`{"name":"olm","owner":"1000"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tunnelProcsLock.Lock()
	tunnelProcs[name] = &tunnelProcess{configPath: path}
	tunnelProcsLock.Unlock()
	t.Cleanup(func() {
		tunnelProcsLock.Lock()
		delete(tunnelProcs, name)
		tunnelProcsLock.Unlock()
	})

	if (&ManagerService{session: 1000, clientUserKey: "1000"}).tunnelHeldByOther(name) {
		t.Error("the owner is locked out after a restart")
	}
	if !(&ManagerService{session: 1001, clientUserKey: "1001"}).tunnelHeldByOther(name) {
		t.Error("another user may take over after a restart")
	}
}

func TestTunnelEnvDropsSkipTLSVerify(t *testing.T) {
	got := tunnelEnv([]string{"PATH=/usr/bin", "SKIP_TLS_VERIFY=true", "skip_tls_verify=1", "LANG=C"})
	if len(got) != 2 || got[0] != "PATH=/usr/bin" || got[1] != "LANG=C" {
		t.Errorf("tunnelEnv = %v", got)
	}
}
