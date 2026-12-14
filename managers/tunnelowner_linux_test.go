package managers

import (
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// pretendSignedIn makes tunnelOwnerSignedIn report the users in signedIn.
func pretendSignedIn(t *testing.T, signedIn ...string) {
	t.Helper()
	old := tunnelOwnerSignedIn
	tunnelOwnerSignedIn = func(key string) bool { return slices.Contains(signedIn, key) }
	t.Cleanup(func() { tunnelOwnerSignedIn = old })
}

// runTunnelOwnedBy records a running default tunnel whose config names
// owner, started from session (none when session is noSession).
func runTunnelOwnedBy(t *testing.T, owner string, session uint32) {
	t.Helper()
	name := tunnel.DefaultTunnelName
	path := t.TempDir() + "/olm.json"
	if err := os.WriteFile(path, []byte(`{"name":"olm","owner":"`+owner+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tunnelProcsLock.Lock()
	tunnelProcs[name] = &tunnelProcess{configPath: path}
	tunnelProcsLock.Unlock()
	if session != noSession {
		activeTunnelsLock.Lock()
		activeTunnels[name] = session
		activeTunnelsLock.Unlock()
	}
	t.Cleanup(func() {
		activeTunnelsLock.Lock()
		delete(activeTunnels, name)
		activeTunnelsLock.Unlock()
		tunnelProcsLock.Lock()
		delete(tunnelProcs, name)
		tunnelProcsLock.Unlock()
	})
}

// Only the owner may replace or stop their tunnel while they are signed in;
// an administrator gets no override.
func TestTunnelHeldByOtherNoAdminOverride(t *testing.T) {
	pretendSignedIn(t, "1000")
	runTunnelOwnedBy(t, "1000", 1000)
	admin := &ManagerService{session: 1002, clientUserKey: "1002", elevatedToken: 1}
	if !admin.tunnelHeldByOther(tunnel.DefaultTunnelName) {
		t.Error("an administrator may take over a signed-in user's tunnel")
	}
	if (&ManagerService{session: 1000, clientUserKey: "1000"}).tunnelHeldByOther(tunnel.DefaultTunnelName) {
		t.Error("the owner is locked out of their own tunnel")
	}
}

// A tunnel whose owner signed out is free for anyone, tracked or not.
func TestTunnelOfSignedOutOwnerIsFree(t *testing.T) {
	pretendSignedIn(t)
	for _, session := range []uint32{1000, noSession} {
		runTunnelOwnedBy(t, "1000", session)
		if (&ManagerService{session: 1001, clientUserKey: "1001"}).tunnelHeldByOther(tunnel.DefaultTunnelName) {
			t.Errorf("session %d: a signed-out user's tunnel locks the next user out", session)
		}
		if mine, other := userTunnels(1001); mine || other {
			t.Errorf("session %d: userTunnels(1001) = %v, %v; want false, false", session, mine, other)
		}
	}
}

// A standard user may not replace or stop another user's running tunnel,
// and a tunnel that is no longer running is fair game.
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
	if !admin.tunnelHeldByOther(name) {
		t.Error("an administrator may take over another user's tunnel")
	}

	tunnelProcsLock.Lock()
	delete(tunnelProcs, name)
	tunnelProcsLock.Unlock()
	if other.tunnelHeldByOther(name) {
		t.Error("a stopped tunnel still blocks other users")
	}
}

// Quit would stop the manager for everyone; no one may.
func TestQuitIsRefused(t *testing.T) {
	for _, token := range []userToken{0, 1} {
		s := &ManagerService{session: 1000, elevatedToken: token}
		if _, err := s.Quit(true); err != errQuitRefused {
			t.Errorf("Quit with token %d: %v, want errQuitRefused", token, err)
		}
	}
	select {
	case <-quitManagersChan:
		t.Error("a refused Quit still asked the manager to quit")
	default:
	}
}

// A standard user's Update installs only a staged update, taken in the same
// step as the check; with none staged it is refused and nothing is taken.
func TestUpdateByStandardUserNeedsStagedUpdate(t *testing.T) {
	updateLock.Lock()
	old := stagedUpdate
	stagedUpdate = nil
	updateLock.Unlock()
	t.Cleanup(func() {
		updateLock.Lock()
		stagedUpdate = old
		updateLock.Unlock()
	})
	(&ManagerService{session: 1000}).Update()
	if takeStagedUpdate() {
		t.Error("an update appeared staged")
	}
}

// A running tunnel the manager has no record of (as after a restart) is
// judged by the owner in its config file.
func TestTunnelHeldByOtherFromConfig(t *testing.T) {
	pretendSignedIn(t, "1000", "1001")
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

// A UID with no passwd entry is refused before its request is read, and a
// known UID is admitted within its own allowance.
func TestAcceptDaemonConnRefusesUnknownUIDs(t *testing.T) {
	old := localUIDKnown
	t.Cleanup(func() { localUIDKnown = old })
	for _, known := range []bool{false, true} {
		localUIDKnown = func(uint32) bool { return known }
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		conns := make([]net.Conn, 2)
		for i, fd := range fds {
			f := os.NewFile(uintptr(fd), "socket")
			conns[i], err = net.FileConn(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		acceptDaemonConn(conns[0].(*net.UnixConn))
		// Ask for the update status: a reply means the request was served.
		client := conns[1]
		_, _ = client.Write([]byte{daemonRequestUpdateStatus})
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		var reply [1]byte
		n, _ := client.Read(reply[:])
		client.Close()
		if served := n == 1; served != known {
			t.Errorf("known=%v: served=%v", known, served)
		}
	}
}
