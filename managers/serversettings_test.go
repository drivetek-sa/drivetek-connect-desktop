package managers

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/fingerprint"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

func TestFetchServerSettingsWithinReturnsAnswer(t *testing.T) {
	want := &lockedServerSettings{settings: &config.ClientSettings{}}
	old := fetchServerSettings
	fetchServerSettings = func(*tunnel.Config, *config.SystemConfig) (*lockedServerSettings, error) { return want, nil }
	t.Cleanup(func() { fetchServerSettings = old })

	if got, err := fetchServerSettingsWithin(&tunnel.Config{}, &config.SystemConfig{}, time.Second); got != want || err != nil {
		t.Fatalf("got %v, %v, want the server's settings", got, err)
	}
}

// A failed fetch refuses the tunnel while settings are locked: a client
// could make it fail on purpose to connect with only the machine's values.
func TestFetchServerSettingsWithinFailureRefuses(t *testing.T) {
	old := fetchServerSettings
	fetchServerSettings = func(*tunnel.Config, *config.SystemConfig) (*lockedServerSettings, error) {
		return nil, errLockedSettingsUnavailable
	}
	t.Cleanup(func() { fetchServerSettings = old })
	if _, err := fetchServerSettingsWithin(&tunnel.Config{}, &config.SystemConfig{}, time.Second); err == nil {
		t.Fatal("a failed fetch was accepted")
	}
}

// The real fetch refuses without a session token rather than asking.
func TestFetchServerSettingsNeedsToken(t *testing.T) {
	cfg := &tunnel.Config{Endpoint: "https://connect.example.com", OrgID: "org1"}
	if _, err := fetchServerSettings(cfg, &config.SystemConfig{}); err == nil {
		t.Fatal("a fetch without a session token was accepted")
	}
}

// A server that doesn't answer in time refuses the tunnel: the UI is
// waiting on StartTunnel with its other IPC calls held.
func TestFetchServerSettingsWithinGivesUp(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	old := fetchServerSettings
	fetchServerSettings = func(cfg *tunnel.Config, _ *config.SystemConfig) (*lockedServerSettings, error) {
		<-release
		_ = cfg.Endpoint // the fetch's copy, safe to read after the timeout
		close(finished)
		return &lockedServerSettings{}, nil
	}
	t.Cleanup(func() {
		close(release)
		<-finished
		fetchServerSettings = old
	})

	cfg := &tunnel.Config{Endpoint: "https://example.invalid"}
	start := time.Now()
	got, err := fetchServerSettingsWithin(cfg, &config.SystemConfig{}, 50*time.Millisecond)
	if got != nil || err == nil {
		t.Fatalf("got %v, %v after the timeout, want an error", got, err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("waited %s, want about the timeout", elapsed)
	}
	cfg.Endpoint = "changed" // StartTunnel goes on with cfg; no race with the fetch
}

func TestValidateLockedEndpoint(t *testing.T) {
	for endpoint, ok := range map[string]bool{
		"https://connect.example.com":        true,
		"https://connect.example.com/":       true,
		"https://connect.example.com:8443":   true,
		"http://localhost:3000":              true,
		"":                                   false,
		"https://real.example.com#":          false,
		"https://real.example.com#x":         false,
		"https://real.example.com?x=1":       false,
		"https://real.example.com?":          false,
		"https://real.example.com/api":       false,
		"https://user@real.example.com":      false,
		"https://real.example.com\n":         false,
		"https://real.example.com\r\nX: y":   false,
		" https://real.example.com":          false,
		"http://connect.example.com":         false,
		"ftp://connect.example.com":          false,
		"connect.example.com":                false,
		"https://real.example.com\\@evil":    false,
		"https://réal.example.com":           false,
		"https://real.example.com/%2e%2e/x":  false,
		"https://real.example.com/ ":         false,
		"https://evil.example.com:443@real/": false,
	} {
		if err := validateLockedEndpoint(endpoint); (err == nil) != ok {
			t.Errorf("validateLockedEndpoint(%q) = %v, want ok=%v", endpoint, err, ok)
		}
	}
}

func TestLogSafeEscapesLineBreaks(t *testing.T) {
	got := logSafe("https://x\n2026/01/01 INFO forged")
	if slices.Contains([]byte(got), '\n') {
		t.Errorf("logSafe kept a line break: %s", got)
	}
}

// The server's locked exit node replaces the client's; without a lock the
// user's own choice stays.
func TestApplyLockedExitNode(t *testing.T) {
	cfg := tunnel.Config{GatewaySiteResourceId: 5, GatewaySiteIds: []int{1}}
	applyLockedExitNode(&cfg, &lockedServerSettings{settings: &config.ClientSettings{}})
	if cfg.GatewaySiteResourceId != 5 || !slices.Equal(cfg.GatewaySiteIds, []int{1}) {
		t.Errorf("without a lock the exit node changed: %+v", cfg)
	}

	locked := &lockedServerSettings{
		settings:           &config.ClientSettings{ExitNodeLocked: true, ExitNodeSiteResourceID: 9},
		exitNodeResourceID: 9, exitNodeSiteIDs: []int{3, 4},
	}
	applyLockedExitNode(&cfg, locked)
	if cfg.GatewaySiteResourceId != 9 || !slices.Equal(cfg.GatewaySiteIds, []int{3, 4}) {
		t.Errorf("locked exit node not applied: %+v", cfg)
	}

	// A locked node that can't be used: none, not the client's.
	cfg = tunnel.Config{GatewaySiteResourceId: 5, GatewaySiteIds: []int{1}}
	applyLockedExitNode(&cfg, &lockedServerSettings{settings: locked.settings})
	if cfg.GatewaySiteResourceId != 0 || len(cfg.GatewaySiteIds) != 0 {
		t.Errorf("the client's exit node stayed under a lock: %+v", cfg)
	}
}

// Concurrent posture refreshes share one gathering.
func TestPostureRefreshSingleFlight(t *testing.T) {
	var runs atomic.Int32
	release := make(chan struct{})
	old := refreshPostureMemory
	refreshPostureMemory = func() {
		runs.Add(1)
		<-release
	}
	t.Cleanup(func() { refreshPostureMemory = old })

	first := startPostureRefresh()
	second := startPostureRefresh()
	if first != second {
		t.Error("a second refresh started while one was running")
	}
	close(release)
	<-first
	if n := runs.Load(); n != 1 {
		t.Errorf("gathered %d times, want 1", n)
	}
}

// A slow refresh doesn't hold StartTunnel: with a posture cached it waits
// only the short wait and sends the cached one, and with none it gives up
// after the long one instead of waiting for the refresh.
func TestCurrentDevicePostureBoundedWait(t *testing.T) {
	release := make(chan struct{})
	oldRefresh, oldCached := refreshPostureMemory, cachedDevicePosture
	refreshPostureMemory = func() { <-release }
	postureRefreshLock.Lock()
	oldAt := postureRefreshedAt
	postureRefreshedAt = time.Time{}
	postureRefreshLock.Unlock()
	t.Cleanup(func() {
		close(release)
		refreshPosture()
		refreshPostureMemory, cachedDevicePosture = oldRefresh, oldCached
		postureRefreshLock.Lock()
		postureRefreshedAt = oldAt
		postureRefreshLock.Unlock()
	})

	cached := fingerprint.DevicePostureSnapshot{Fingerprint: map[string]any{"a": 1}, Postures: map[string]any{"b": 2}}
	cachedDevicePosture = func() (fingerprint.DevicePostureSnapshot, bool) { return cached, true }
	start := time.Now()
	got, ok := currentDevicePosture(20*time.Millisecond, time.Hour)
	if !ok || got.Fingerprint["a"] != 1 {
		t.Errorf("with a cached posture got %v, %v", got, ok)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %s with a cached posture", d)
	}

	cachedDevicePosture = func() (fingerprint.DevicePostureSnapshot, bool) { return fingerprint.DevicePostureSnapshot{}, false }
	if _, ok := currentDevicePosture(time.Hour, 20*time.Millisecond); ok {
		t.Error("reported a posture with none cached and the refresh still running")
	}
}
