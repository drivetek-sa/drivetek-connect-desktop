package managers

import (
	"errors"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"github.com/t1nk333r/drivetek-connect-desktop/updater"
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
	if takeStagedUpdate() != nil {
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
	old, oldLookup := localUIDKnown, lookupUID
	t.Cleanup(func() { localUIDKnown, lookupUID = old, oldLookup })
	useEmptyUIDCache(t)
	for _, known := range []bool{false, true} {
		uidLookupsLock.Lock()
		uidLookups = make(map[uint32]uidLookup)
		uidLookupsLock.Unlock()
		localUIDKnown = func(uint32) bool { return known }
		lookupUID = func(uint32) (bool, bool) { return known, true }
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

// useEmptyUIDCache gives the test an empty UID lookup cache and puts the
// old one back afterwards.
func useEmptyUIDCache(t *testing.T) {
	t.Helper()
	uidLookupsLock.Lock()
	saved := uidLookups
	uidLookups = make(map[uint32]uidLookup)
	uidLookupsLock.Unlock()
	t.Cleanup(func() {
		uidLookupsLock.Lock()
		uidLookups = saved
		uidLookupsLock.Unlock()
	})
}

// A UID that needs a lookup while every lookup slot is busy is turned away
// at once instead of waiting with a global slot held.
func TestAcceptDaemonConnNoLookupSlot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root needs no lookup")
	}
	useEmptyUIDCache(t)
	for range maxConcurrentUIDLookups {
		uidLookupSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentUIDLookups {
			<-uidLookupSlots
		}
	})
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
	client := conns[1]
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	var b [1]byte
	if _, err := client.Read(b[:]); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("connection was not closed at once: %v", err)
	}
	if n := len(uidLookupSlots); n != maxConcurrentUIDLookups {
		t.Errorf("%d lookup slots in use, want %d", n, maxConcurrentUIDLookups)
	}
}

// A full cache drops "no such user" answers, not known users.
func TestUIDLookupCacheKeepsKnownUsers(t *testing.T) {
	useEmptyUIDCache(t)
	now := time.Now()
	rememberUIDLookup(1000, true, now)
	for uid := uint32(100000); len(uidLookups) < maxUIDLookups; uid++ {
		rememberUIDLookup(uid, false, now)
	}
	rememberUIDLookup(1001, true, now)
	for _, uid := range []uint32{1000, 1001} {
		if known, cached := cachedUIDKnown(uid, now); !known || !cached {
			t.Errorf("uid %d: known=%v cached=%v after the cache filled", uid, known, cached)
		}
	}
	if len(uidLookups) > maxUIDLookups {
		t.Errorf("cache holds %d entries, more than %d", len(uidLookups), maxUIDLookups)
	}

	// All known: only the oldest goes.
	uidLookups = make(map[uint32]uidLookup)
	for uid := uint32(0); uid < maxUIDLookups; uid++ {
		rememberUIDLookup(uid, true, now.Add(time.Duration(uid)*time.Millisecond))
	}
	rememberUIDLookup(maxUIDLookups, true, now.Add(time.Hour/120))
	if _, cached := cachedUIDKnown(0, now); cached {
		t.Error("the oldest known user was kept in a full cache")
	}
	if len(uidLookups) != maxUIDLookups {
		t.Errorf("cache holds %d entries, want %d", len(uidLookups), maxUIDLookups)
	}
}

// Only a person's own logind session that is active or online counts; a
// lingering user's service manager doesn't.
func TestLogindSessions(t *testing.T) {
	listing := "3 1000 alice seat0 1354 user    tty1 no -\n" +
		"4 1000 alice -     1412 manager -    no -\n" +
		"c2 1001 bob - 99 manager - no -\n"
	if got := logindSessionsOf(listing, 1000); !slices.Equal(got, []string{"3", "4"}) {
		t.Errorf("sessions of 1000 = %v", got)
	}
	if got := logindSessionsOf(listing, 1002); len(got) != 0 {
		t.Errorf("sessions of 1002 = %v", got)
	}
	for _, c := range []struct {
		class, state string
		want         bool
	}{
		{"user", "active", true},
		{"user", "online", true},
		{"user", "closing", false},
		{"manager", "active", false},
		{"background", "online", false},
		{"greeter", "active", false},
	} {
		if got := logindSessionSignedIn(c.class, c.state); got != c.want {
			t.Errorf("Class=%s State=%s: %v, want %v", c.class, c.state, got, c.want)
		}
	}
}

// When logind can't be asked the owner counts as signed in, so their tunnel
// isn't freed on a guess.
func TestUserKeySessionsFailsSafe(t *testing.T) {
	old := uidSignedIn
	t.Cleanup(func() { uidSignedIn = old })
	uidSignedIn = func(uint32) (bool, bool) { return false, false }
	if !userKeySignedIn("1000") {
		t.Error("an owner logind can't be asked about counts as signed out")
	}
	uidSignedIn = func(uint32) (bool, bool) { return false, true }
	if userKeySignedIn("1000") {
		t.Error("a user with no signed-in session counts as signed in")
	}
}

// The same user in another session (on Windows) owns their tunnel too.
func TestTunnelHeldByOtherSameUserOtherSession(t *testing.T) {
	pretendSignedIn(t, "1000")
	runTunnelOwnedBy(t, "1000", 7)
	if (&ManagerService{session: 8, clientUserKey: "1000"}).tunnelHeldByOther(tunnel.DefaultTunnelName) {
		t.Error("the owner is locked out of their tunnel from another session")
	}
	if !(&ManagerService{session: 8, clientUserKey: "1001"}).tunnelHeldByOther(tunnel.DefaultTunnelName) {
		t.Error("another user may take over the tunnel")
	}
}

// While userSettingsDisabled is set, what a client sends is replaced by the
// machine's settings, with the server's on top.
func TestApplyLockedTunnelSettings(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }
	intPtr := func(i int) *int { return &i }
	strPtr := func(s string) *string { return &s }
	cfg := tunnel.Config{
		OrgID: "org1", MTU: 100, OverrideDNS: false, TunnelDNS: true,
		UpstreamDNS: []string{"6.6.6.6:53"}, MatchDomains: []string{"*.evil"},
		PreferLocalRoutes: true, ExitNodeTakesPrecedence: true,
		GatewaySiteResourceId: 5,
	}
	machine := &config.Config{
		PrimaryDNS: strPtr("10.0.0.1"), MTU: intPtr(1400),
		Orgs: map[string]config.OrgConfig{"org1": {DNSTunnel: boolPtr(false)}},
	}
	server := &config.ClientSettings{MatchDomains: []string{"*.corp"}, MTU: intPtr(100000), SecondaryDNS: "9.9.9.9"}
	applyLockedTunnelSettings(&cfg, machine, server)
	if !cfg.OverrideDNS || cfg.TunnelDNS || cfg.MTU != 1400 || cfg.PreferLocalRoutes || cfg.ExitNodeTakesPrecedence {
		t.Errorf("settings = %+v", cfg)
	}
	if !slices.Equal(cfg.UpstreamDNS, []string{"9.9.9.9:53"}) {
		// The server manages the upstream DNS, so the machine's doesn't
		// apply.
		t.Errorf("UpstreamDNS = %v", cfg.UpstreamDNS)
	}
	if !slices.Equal(cfg.MatchDomains, []string{"*.corp"}) {
		t.Errorf("MatchDomains = %v", cfg.MatchDomains)
	}
	if cfg.GatewaySiteResourceId != 5 {
		t.Error("the user's exit node was dropped")
	}

	applyLockedTunnelSettings(&cfg, machine, nil)
	if !slices.Equal(cfg.UpstreamDNS, []string{"10.0.0.1:53"}) || len(cfg.MatchDomains) != 0 {
		t.Errorf("without the server: UpstreamDNS = %v, MatchDomains = %v", cfg.UpstreamDNS, cfg.MatchDomains)
	}
}

func TestClampMTU(t *testing.T) {
	for in, want := range map[int]int{0: config.DefaultMTU, -5: config.DefaultMTU, 100: config.MinMTU, 1280: 1280, 65000: config.MaxMTU} {
		if got := clampMTU(in); got != want {
			t.Errorf("clampMTU(%d) = %d, want %d", in, got, want)
		}
	}
}

// useStagedUpdate stages a fake update for the test.
func useStagedUpdate(t *testing.T) {
	t.Helper()
	updateLock.Lock()
	old := stagedUpdate
	stagedUpdate = &updater.StagedUpdate{}
	updateLock.Unlock()
	t.Cleanup(func() {
		updateLock.Lock()
		stagedUpdate = old
		updateLock.Unlock()
	})
}

// A standard user can't install even a staged update while another user's
// UI is attached, and the staged update stays.
func TestUpdateByStandardUserRefusedWithOtherUsers(t *testing.T) {
	useStagedUpdate(t)
	other := &ManagerService{session: 1001, clientUserKey: "1001"}
	managerServicesLock.Lock()
	managerServices[other] = true
	managerServicesLock.Unlock()
	t.Cleanup(func() {
		managerServicesLock.Lock()
		delete(managerServices, other)
		managerServicesLock.Unlock()
	})
	(&ManagerService{session: 1000, clientUserKey: "1000"}).Update()
	if takeStagedUpdate() == nil {
		t.Error("the staged update was taken")
	}
}

// Another signed-in user's running tunnel blocks a standard user's Update.
func TestOtherUsersActiveTunnel(t *testing.T) {
	pretendSignedIn(t, "1001")
	runTunnelOwnedBy(t, "1001", 1001)
	if !(&ManagerService{session: 1000, clientUserKey: "1000"}).otherUsersActive() {
		t.Error("another user's tunnel doesn't count")
	}
	if (&ManagerService{session: 1001, clientUserKey: "1001"}).otherUsersActive() {
		t.Error("the user's own tunnel counts as another user's")
	}
}

// An update the updater refuses before installing (here: a build that
// can't update itself) goes back to wait as staged.
func TestUpdateRefusedByUpdaterKeepsStagedUpdate(t *testing.T) {
	if manual, _ := updater.ManualUpdate(); manual == "" {
		t.Skip("this build can install updates")
	}
	useStagedUpdate(t)
	(&ManagerService{session: 1000, clientUserKey: "1000"}).Update()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		updateLock.Lock()
		back := stagedUpdate != nil
		updateLock.Unlock()
		if back {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the refused staged update was not put back")
}
