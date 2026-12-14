package managers

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// useTempKeepAlive points the keepalive's saved state at a temporary
// directory and forgets Always-On values in memory, as after a restart.
func useTempKeepAlive(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	oldDir := keepAliveDir
	keepAliveDir = func() string { return dir }
	forgetAlwaysOn()
	t.Cleanup(func() {
		keepAliveDir = oldDir
		forgetAlwaysOn()
	})
	return dir
}

func forgetAlwaysOn() {
	alwaysOnUsersLock.Lock()
	alwaysOnUsers = make(map[string]bool)
	alwaysOnUsersLock.Unlock()
}

func TestKeepAliveBackoff(t *testing.T) {
	want := []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 32 * time.Second, 64 * time.Second, 2 * time.Minute, 2 * time.Minute}
	for failures, w := range want {
		if got := keepAliveBackoff(failures); got != w {
			t.Errorf("keepAliveBackoff(%d) = %v, want %v", failures, got, w)
		}
	}
	if got := keepAliveBackoff(1000); got != keepAliveBackoffMax {
		t.Errorf("keepAliveBackoff(1000) = %v, want the cap", got)
	}
}

func TestAlwaysOnSavedAcrossRestarts(t *testing.T) {
	dir := useTempKeepAlive(t)

	if !userAlwaysOn("1000") {
		t.Fatal("a user who never set Always-On should get the default (on)")
	}
	setUserAlwaysOn("1000", false, keepAliveSourceShell)
	forgetAlwaysOn() // daemon restart
	if userAlwaysOn("1000") {
		t.Fatal("a pause must survive a daemon restart")
	}
	rec, ok := readKeepAliveRecord("1000")
	if !ok || rec.AlwaysOn || rec.Source != keepAliveSourceShell {
		t.Fatalf("saved record = %+v, %v", rec, ok)
	}
	info, err := os.Stat(filepath.Join(dir, "1000.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("record mode %v, want 0600", info.Mode().Perm())
	}

	setUserAlwaysOn("1000", true, keepAliveSourceApp)
	forgetAlwaysOn()
	if !userAlwaysOn("1000") {
		t.Fatal("resume must survive a daemon restart")
	}

	// Another user is separate.
	setUserAlwaysOn("1001", false, keepAliveSourceApp)
	forgetAlwaysOn()
	if !userAlwaysOn("1000") || userAlwaysOn("1001") {
		t.Fatal("users' Always-On values leaked into each other")
	}
}

func TestKeepAliveRecordRejectsBadKeys(t *testing.T) {
	useTempKeepAlive(t)
	for _, key := range []string{"", "../1000", "1000/../../etc", "abc", "-1", "99999999999"} {
		if _, err := keepAlivePath(key); err == nil {
			t.Errorf("keepAlivePath(%q) accepted", key)
		}
		if err := writeKeepAliveRecord(key, keepAliveRecord{}); err == nil {
			t.Errorf("writeKeepAliveRecord(%q) accepted", key)
		}
	}
}

func TestKeepAliveNoteAttachedSavesDefaultOnce(t *testing.T) {
	useTempKeepAlive(t)
	keepAliveNoteAttached(1000)
	rec, ok := readKeepAliveRecord("1000")
	if !ok || !rec.AlwaysOn || rec.Source != keepAliveSourceDefault {
		t.Fatalf("first attach saved %+v, %v", rec, ok)
	}
	setUserAlwaysOn("1000", false, keepAliveSourceApp)
	keepAliveNoteAttached(1000)
	if rec, _ := readKeepAliveRecord("1000"); rec.AlwaysOn {
		t.Fatal("a later attach overwrote the user's pause")
	}
}

func graphical(v bool) func() bool { return func() bool { return v } }

func TestKeepAliveStartsTheAppAfterLoginGrace(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	obs := keepAliveObservation{alwaysOn: true, graphical: graphical(true)}

	if a, _ := tr.decide(obs, now); a != keepAliveDoNothing {
		t.Fatal("started the app before the login grace")
	}
	now = now.Add(keepAliveLoginGrace)
	if a, _ := tr.decide(obs, now); a != keepAliveDoLaunchUI {
		t.Fatal("did not start the app after the login grace")
	}
	// Waiting for it to attach.
	if a, _ := tr.decide(obs, now.Add(time.Second)); a != keepAliveDoNothing {
		t.Fatal("started the app twice while the first was starting")
	}
	// It never attached.
	now = now.Add(keepAliveLaunchTimeout)
	a, note := tr.decide(obs, now)
	if a != keepAliveDoNothing || !strings.Contains(note, "did not attach") {
		t.Fatalf("launch timeout: %v %q", a, note)
	}
	now = now.Add(keepAliveBackoff(1))
	if a, _ := tr.decide(obs, now); a != keepAliveDoLaunchUI {
		t.Fatal("did not try again after the backoff")
	}
}

func TestKeepAliveWaitsForAGraphicalSession(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	obs := keepAliveObservation{alwaysOn: true, graphical: graphical(false)}
	_, note := tr.decide(obs, now)
	if note == "" {
		t.Fatal("expected a note the first time")
	}
	for i := 0; i < 100; i++ {
		now = now.Add(keepAliveTick)
		a, note := tr.decide(obs, now)
		if a != keepAliveDoNothing || note != "" {
			t.Fatalf("tick %d: %v %q", i, a, note)
		}
	}
	// Signs in: the login grace starts then.
	obs.graphical = graphical(true)
	if a, _ := tr.decide(obs, now); a != keepAliveDoNothing {
		t.Fatal("started the app the moment the session appeared")
	}
	if a, _ := tr.decide(obs, now.Add(keepAliveLoginGrace)); a != keepAliveDoLaunchUI {
		t.Fatal("did not start the app after signing in")
	}
}

func TestKeepAliveRestartsACrashedAppWithoutLoginGrace(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	attached := keepAliveObservation{alwaysOn: true, uiAttached: true, tunnelMine: true, graphical: graphical(true)}
	tr.decide(attached, now)
	gone := attached
	gone.uiAttached, gone.tunnelMine = false, false
	if a, _ := tr.decide(gone, now.Add(time.Second)); a != keepAliveDoLaunchUI {
		t.Fatal("a crashed app was not restarted at once")
	}
}

func TestKeepAliveAsksTheAppToReconnectForever(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	obs := keepAliveObservation{alwaysOn: true, uiAttached: true, graphical: graphical(true)}

	if a, _ := tr.decide(obs, now); a != keepAliveDoNothing {
		t.Fatal("asked to connect before the grace")
	}
	var asks []time.Time
	end := now.Add(6 * time.Hour)
	for ; now.Before(end); now = now.Add(keepAliveTick) {
		if a, _ := tr.decide(obs, now); a == keepAliveDoAskConnect {
			asks = append(asks, now)
		}
	}
	if len(asks) < 6*30 {
		t.Fatalf("only %d asks in 6 hours; the keepalive gave up", len(asks))
	}
	for i := 1; i < len(asks); i++ {
		if gap := asks[i].Sub(asks[i-1]); gap > keepAliveBackoffMax+keepAliveTick {
			t.Fatalf("gap %v between asks %d and %d exceeds the cap", gap, i-1, i)
		}
	}
	if tr.failures == 0 {
		t.Fatal("failures not counted")
	}

	// The tunnel comes back and stays up: the count starts again.
	obs.tunnelMine = true
	tr.decide(obs, now)
	tr.decide(obs, now.Add(keepAliveHealthyAfter))
	if tr.failures != 0 {
		t.Fatalf("failures = %d after a healthy minute", tr.failures)
	}
}

func TestKeepAliveLeavesAnotherUsersTunnelAlone(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	obs := keepAliveObservation{alwaysOn: true, uiAttached: true, tunnelOther: true, graphical: graphical(true)}
	for i := 0; i < 50; i++ {
		if a, _ := tr.decide(obs, now.Add(time.Duration(i)*keepAliveTick)); a != keepAliveDoNothing {
			t.Fatal("acted while another user's tunnel runs")
		}
	}
}

func TestKeepAlivePausedOrBusyDoesNothing(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	for _, obs := range []keepAliveObservation{
		{alwaysOn: false, graphical: graphical(true)},
		{alwaysOn: false, uiAttached: true, graphical: graphical(true)},
		{alwaysOn: true, busy: true, graphical: graphical(true)},
	} {
		for i := 0; i < 50; i++ {
			if a, _ := tr.decide(obs, now.Add(time.Duration(i)*time.Minute)); a != keepAliveDoNothing {
				t.Fatalf("%+v: acted", obs)
			}
		}
	}
}

func TestKeepAliveResumeActsAtOnce(t *testing.T) {
	var tr keepAliveTracker
	now := time.Unix(1_000_000, 0)
	obs := keepAliveObservation{alwaysOn: true, uiAttached: true, graphical: graphical(true)}
	tr.failures, tr.nextTry = 9, now.Add(time.Hour)
	tr.resume(now)
	if a, _ := tr.decide(obs, now); a != keepAliveDoAskConnect {
		t.Fatal("resume did not ask the app to connect at once")
	}
}

// fakeKeepAliveHooks replaces the daemon hooks for a supervisor test.
type fakeKeepAliveHooks struct {
	attached  bool
	launchErr error
	launches  []time.Time
	asks      int
	now       *time.Time
}

func (f *fakeKeepAliveHooks) install(t *testing.T) {
	t.Helper()
	oldLaunch, oldAsk, oldGraphical := keepAliveLaunchUI, keepAliveAskConnect, keepAliveGraphical
	oldAttached, oldTunnels, oldBusy, oldUIDs := keepAliveUIAttached, keepAliveTunnels, keepAliveBusy, keepAliveAttachedUIDs
	keepAliveLaunchUI = func(uint32) error { f.launches = append(f.launches, *f.now); return f.launchErr }
	keepAliveAskConnect = func(uint32) { f.asks++ }
	keepAliveGraphical = func(uint32) bool { return true }
	keepAliveUIAttached = func(uint32) bool { return f.attached }
	keepAliveTunnels = func(uint32) (bool, bool) { return false, false }
	keepAliveBusy = func() bool { return false }
	keepAliveAttachedUIDs = func() []uint32 { return nil }
	t.Cleanup(func() {
		keepAliveLaunchUI, keepAliveAskConnect, keepAliveGraphical = oldLaunch, oldAsk, oldGraphical
		keepAliveUIAttached, keepAliveTunnels, keepAliveBusy, keepAliveAttachedUIDs = oldAttached, oldTunnels, oldBusy, oldUIDs
	})
}

// The 2026-12-12 failure: the daemon restarted, the app never came back.
// With a saved Always-On the new daemon starts the app, and when starting it
// keeps failing it keeps trying instead of giving up.
func TestKeepAliveNeverGivesUpStartingTheApp(t *testing.T) {
	useTempKeepAlive(t)
	keepAliveNoteAttached(1000) // the user used the app before
	forgetAlwaysOn()            // daemon restart

	now := time.Unix(1_000_000, 0)
	f := &fakeKeepAliveHooks{launchErr: errors.New("systemd-run: no session bus"), now: &now}
	f.install(t)
	k := newKeepAlive()
	end := now.Add(3 * time.Hour)
	for ; now.Before(end); now = now.Add(keepAliveTick) {
		k.tick(now)
	}
	if len(f.launches) < 3*25 {
		t.Fatalf("only %d launch attempts in 3 hours", len(f.launches))
	}
	for i := 1; i < len(f.launches); i++ {
		if gap := f.launches[i].Sub(f.launches[i-1]); gap > keepAliveBackoffMax+keepAliveTick {
			t.Fatalf("gap %v between launches exceeds the cap", gap)
		}
	}
	if !userAlwaysOn("1000") {
		t.Fatal("launch failures turned Always-On off")
	}

	// Starting works now: one launch, then nothing while it is attached.
	f.launchErr = nil
	before := len(f.launches)
	for i := 0; i < 60 && len(f.launches) == before; i++ {
		k.tick(now)
		now = now.Add(keepAliveTick)
	}
	if len(f.launches) != before+1 {
		t.Fatal("did not start the app once it could")
	}
	f.attached = true
	before = len(f.launches)
	for i := 0; i < 100; i++ {
		k.tick(now)
		now = now.Add(keepAliveTick)
	}
	if len(f.launches) != before {
		t.Fatal("started the app while it was attached")
	}
	if f.asks == 0 {
		t.Fatal("the app's tunnel is down but it was never asked to connect")
	}
}

func TestKeepAliveIgnoresUsersWithoutARecord(t *testing.T) {
	useTempKeepAlive(t)
	now := time.Unix(1_000_000, 0)
	f := &fakeKeepAliveHooks{now: &now}
	f.install(t)
	k := newKeepAlive()
	for i := 0; i < 100; i++ {
		k.tick(now)
		now = now.Add(keepAliveTick)
	}
	if len(f.launches) != 0 {
		t.Fatal("started the app for a user who never used it")
	}
}

func TestKeepAliveShellRequests(t *testing.T) {
	useTempKeepAlive(t)
	now := time.Now()
	f := &fakeKeepAliveHooks{now: &now}
	f.install(t)

	request := func(op byte) (KeepAliveStatus, error) {
		client, server := net.Pipe()
		defer client.Close()
		go func() {
			defer server.Close()
			var head [6]byte
			if _, err := server.Read(head[:]); err != nil {
				return
			}
			serveKeepAlive(server, 1000, head[5])
		}()
		return keepAliveRequest(client, 1000, op)
	}

	st, err := request(keepAliveOpStatus)
	if err != nil || !st.AlwaysOn || st.Source != keepAliveSourceDefault {
		t.Fatalf("status: %+v, %v", st, err)
	}
	st, err = request(keepAliveOpPause)
	if err != nil || st.AlwaysOn || st.Source != keepAliveSourceShell || st.State != "paused" {
		t.Fatalf("pause: %+v, %v", st, err)
	}
	forgetAlwaysOn()
	if userAlwaysOn("1000") {
		t.Fatal("pause from the shell was not saved")
	}
	st, err = request(keepAliveOpResume)
	if err != nil || !st.AlwaysOn || st.Source != keepAliveSourceShell {
		t.Fatalf("resume: %+v, %v", st, err)
	}
	if _, err := request('x'); err == nil {
		t.Fatal("unknown request accepted")
	}
	text := st.text(time.Now())
	if !strings.Contains(text, "Always-On: on (set from the shell") {
		t.Fatalf("status text:\n%s", text)
	}
}

// Saved Always-On values of a user namespace's subordinate UIDs (in
// /etc/subuid, no passwd entry) are removed when the keepalive starts. A UID
// outside every subordinate range is kept even without a passwd entry: it
// may be a directory user NSS can't see yet.
func TestPruneKeepAliveRecordsOfSubordinateUIDs(t *testing.T) {
	dir := useTempKeepAlive(t)
	old := localUIDKnown
	localUIDKnown = func(uid uint32) bool { return uid == 1000 || uid == 100001 }
	t.Cleanup(func() { localUIDKnown = old })
	subuid := filepath.Join(t.TempDir(), "subuid")
	if err := os.WriteFile(subuid, []byte("# comment\nalice:100000:65536\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldPath := subuidPath
	subuidPath = subuid
	t.Cleanup(func() { subuidPath = oldPath })

	keys := []string{"1000", "100000", "100001", "1500000000"}
	for _, key := range keys {
		if err := writeKeepAliveRecord(key, keepAliveRecord{AlwaysOn: true}); err != nil {
			t.Fatal(err)
		}
	}
	pruneKeepAliveRecords()
	want := map[string]bool{
		"1000":       true,  // a real user
		"100000":     false, // subordinate, no passwd entry
		"100001":     true,  // inside the range, but a passwd entry
		"1500000000": true,  // no passwd entry yet, outside every range (LDAP)
	}
	for _, key := range keys {
		_, err := os.Stat(filepath.Join(dir, key+".json"))
		if kept := err == nil; kept != want[key] {
			t.Errorf("uid %s: kept = %v, want %v", key, kept, want[key])
		}
	}

	// Without /etc/subuid nothing is removed.
	subuidPath = filepath.Join(t.TempDir(), "missing")
	if err := writeKeepAliveRecord("100002", keepAliveRecord{AlwaysOn: true}); err != nil {
		t.Fatal(err)
	}
	pruneKeepAliveRecords()
	if _, err := os.Stat(filepath.Join(dir, "100002.json")); err != nil {
		t.Errorf("removed a record without /etc/subuid: %v", err)
	}
}

func TestParseSubordinateRanges(t *testing.T) {
	in := "alice:100000:65536\n\n# note\nbob:165536:65536\nbad line\ncarol:x:10\ndave:300000:0\n:400000:5\n  erin:500000:1  \n"
	got := parseSubordinateRanges(strings.NewReader(in))
	want := []uidRange{{100000, 65536}, {165536, 65536}, {500000, 1}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	for uid, in := range map[uint32]bool{
		99999: false, 100000: true, 165535: true, 165536: true, 231071: true,
		231072: false, 500000: true, 500001: false, 1000: false, 4294967295: false,
	} {
		if inSubordinateRange(uid, got) != in {
			t.Errorf("inSubordinateRange(%d) = %v, want %v", uid, !in, in)
		}
	}
}

// A known UID is remembered for a minute, an unknown one only for a few
// seconds, since NSS may not have been ready when it was asked.
func TestUIDLookupCacheTTL(t *testing.T) {
	uidLookupsLock.Lock()
	saved := uidLookups
	uidLookups = make(map[uint32]uidLookup)
	uidLookupsLock.Unlock()
	t.Cleanup(func() {
		uidLookupsLock.Lock()
		uidLookups = saved
		uidLookupsLock.Unlock()
	})
	now := time.Now()
	rememberUIDLookup(1000, true, now)
	rememberUIDLookup(100000, false, now)
	check := func(uid uint32, after time.Duration, wantKnown, wantCached bool) {
		t.Helper()
		known, cached := cachedUIDKnown(uid, now.Add(after))
		if known != wantKnown || cached != wantCached {
			t.Errorf("uid %d after %v: known=%v cached=%v, want %v %v", uid, after, known, cached, wantKnown, wantCached)
		}
	}
	check(1000, 30*time.Second, true, true)
	check(1000, uidKnownTTL, false, false)
	check(100000, time.Second, false, true)
	check(100000, uidUnknownTTL, false, false)
	check(4242, 0, false, false)
}
