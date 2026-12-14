//go:build linux

package api

// Drivetek: tests for SetRestricted.

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func socketClient(path string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", path)
			},
		},
	}
}

func startRestricted(t *testing.T, owner string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "olm.sock")
	s := NewAPISocket(path)
	s.SetRestricted(owner)
	connects := 0
	s.SetHandlers(func(ConnectionRequest) error { connects++; return nil },
		nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Stop()
		if connects != 0 {
			t.Errorf("onConnect ran %d times on a restricted API", connects)
		}
	})
	return path
}

func TestRestrictedRefusesConnectAndMetadata(t *testing.T) {
	path := startRestricted(t, strconv.Itoa(os.Getuid()))
	c := socketClient(path)

	resp, err := c.Get("http://olm/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("owner GET /status: %d, want 200", resp.StatusCode)
	}

	for _, p := range []string{"/connect", "/metadata"} {
		resp, err := c.Post("http://olm"+p, "application/json", strings.NewReader(`{"id":"x","secret":"y","endpoint":"https://evil","subnetRouter":true}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: %d, want 403", p, resp.StatusCode)
		}
	}
}

func TestRestrictedRefusesOtherUsers(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is always allowed")
	}
	// Owned by some other UID: this (non-root) process must be turned away.
	path := startRestricted(t, strconv.Itoa(os.Getuid()+1))
	if _, err := socketClient(path).Get("http://olm/status"); err == nil {
		t.Error("a non-owner was served")
	}
}

func TestRestrictedRejectsBadOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "olm.sock")
	s := NewAPISocket(path)
	s.SetRestricted("S-1-5-18")
	if err := s.Start(); err == nil {
		_ = s.Stop()
		t.Error("a SID owner on Linux was accepted")
	}
}
