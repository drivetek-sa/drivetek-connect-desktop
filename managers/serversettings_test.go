package managers

import (
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

func TestFetchServerSettingsWithinReturnsAnswer(t *testing.T) {
	want := &config.ClientSettings{}
	old := fetchServerSettings
	fetchServerSettings = func(*tunnel.Config, *config.SystemConfig) *config.ClientSettings { return want }
	t.Cleanup(func() { fetchServerSettings = old })

	if got := fetchServerSettingsWithin(&tunnel.Config{}, &config.SystemConfig{}, time.Second); got != want {
		t.Fatalf("got %v, want the server's settings", got)
	}
}

// A server that doesn't answer in time leaves the machine's values: the UI
// is waiting on StartTunnel with its other IPC calls held.
func TestFetchServerSettingsWithinGivesUp(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	old := fetchServerSettings
	fetchServerSettings = func(cfg *tunnel.Config, _ *config.SystemConfig) *config.ClientSettings {
		<-release
		_ = cfg.Endpoint // the fetch's copy, safe to read after the timeout
		close(finished)
		return &config.ClientSettings{}
	}
	t.Cleanup(func() {
		close(release)
		<-finished
		fetchServerSettings = old
	})

	cfg := &tunnel.Config{Endpoint: "https://example.invalid"}
	start := time.Now()
	got := fetchServerSettingsWithin(cfg, &config.SystemConfig{}, 50*time.Millisecond)
	if got != nil {
		t.Fatalf("got %v after the timeout, want nil", got)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("waited %s, want about the timeout", elapsed)
	}
	cfg.Endpoint = "changed" // StartTunnel goes on with cfg; no race with the fetch
}
