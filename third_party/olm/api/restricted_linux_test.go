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
	"syscall"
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

	for _, p := range []string{"/connect", "/metadata", "/switch-org", "/exit"} {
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
	// Drivetek: a non-root process can't give the socket to another UID, so
	// Start fails closed here; as root it would chown and serve only them.
	path := filepath.Join(t.TempDir(), "olm.sock")
	s := NewAPISocket(path)
	s.SetRestricted(strconv.Itoa(os.Getuid() + 1))
	if err := s.Start(); err != nil {
		return
	}
	defer s.Stop()
	if _, err := socketClient(path).Get("http://olm/status"); err == nil {
		t.Error("a non-owner was served")
	}
}

// Drivetek: a restricted socket is 0600 and belongs to its owner, so other
// users can't even connect (and fill the backlog).
func TestRestrictedSocketMode(t *testing.T) {
	path := startRestricted(t, strconv.Itoa(os.Getuid()))
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := fi.Mode().Perm(); mode != 0600 {
		t.Errorf("socket mode %o, want 600", mode)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		t.Errorf("socket owned by uid %d, want %d", st.Uid, os.Getuid())
	}
}

// Drivetek: request bodies are capped at maxRequestBody.
func TestRequestBodyLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "olm.sock")
	s := NewAPISocket(path)
	s.SetRestricted(strconv.Itoa(os.Getuid()))
	var got int
	s.SetHandlers(nil, func(req SwitchOrgRequest) error { got = len(req.OrgID); return nil },
		nil, nil, nil, nil, nil, nil, nil, nil)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	body := `{"orgId":"` + strings.Repeat("a", maxRequestBody) + `"}`
	resp, err := socketClient(path).Post("http://olm/switch-org", "application/json", strings.NewReader(body))
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Errorf("oversized body accepted (status %d, org ID %d bytes)", resp.StatusCode, got)
		}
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

// Drivetek: AllowOwnerLifecycle keeps /exit and /switch-org for the owner
// (the CLI's `down` and org switch use them) and still refuses /connect and
// /metadata.
func TestRestrictedOwnerLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "olm.sock")
	s := NewAPISocket(path)
	s.SetRestricted(strconv.Itoa(os.Getuid()))
	s.AllowOwnerLifecycle()
	var connects, metadata, switched int
	exited := make(chan struct{}, 1)
	s.SetHandlers(
		func(ConnectionRequest) error { connects++; return nil },
		func(req SwitchOrgRequest) error {
			if req.OrgID == "org2" {
				switched++
			}
			return nil
		},
		func(MetadataChangeRequest) error { metadata++; return nil },
		nil,
		func() error { exited <- struct{}{}; return nil },
		nil, nil, nil, nil, nil)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	c := socketClient(path)

	post := func(p, body string) int {
		t.Helper()
		resp, err := c.Post("http://olm"+p, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, p := range []string{"/connect", "/metadata"} {
		if code := post(p, `{"id":"x","secret":"y","endpoint":"https://evil"}`); code != http.StatusForbidden {
			t.Errorf("POST %s: %d, want 403", p, code)
		}
	}
	if code := post("/switch-org", `{"org_id":"org2"}`); code != http.StatusOK {
		t.Errorf("POST /switch-org: %d, want 200", code)
	}
	if code := post("/exit", ``); code != http.StatusOK {
		t.Errorf("POST /exit: %d, want 200", code)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Error("onExit did not run")
	}
	if switched != 1 {
		t.Errorf("onSwitchOrg ran %d times with org2, want 1", switched)
	}
	if connects != 0 || metadata != 0 {
		t.Errorf("onConnect ran %d times, onMetadataChange %d times; want 0", connects, metadata)
	}
}
