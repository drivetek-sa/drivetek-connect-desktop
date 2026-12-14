package olm

// Drivetek: tests for pingExitNodes (exitnode_ping.go).

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fosrl/newt/exitnode"
)

func TestPublicAddr(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.1", "172.16.0.1", "169.254.1.1", "::1", "fe80::1", "fd00::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "::ffff:10.0.0.1"} {
		if publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s counted as public", s)
		}
	}
	for _, s := range []string{"203.0.113.7", "2001:db8::7", "8.8.8.8"} {
		if !publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s counted as not public", s)
		}
	}
}

// Nodes on this host are never contacted, at most maxPingExitNodes are
// reported, and errors go back as a generic string.
func TestPingExitNodesRefusesLocalTargets(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	var nodes []exitnode.ExitNode
	for i := range 40 {
		nodes = append(nodes, exitnode.ExitNode{ID: i, Endpoint: host})
	}
	start := time.Now()
	// Even with the server on loopback, loopback nodes are refused.
	results := pingExitNodes(nodes, "http://127.0.0.1:8080")
	if d := time.Since(start); d > exitNodePingDeadline {
		t.Errorf("took %v", d)
	}
	if len(results) != maxPingExitNodes {
		t.Fatalf("%d results, want %d", len(results), maxPingExitNodes)
	}
	for i, r := range results {
		if r.ExitNodeID != i || r.Error != exitNodePingError || r.LatencyMs != 0 {
			t.Errorf("result %d: %+v", i, r)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the local server got %d requests", n)
	}
}

// fakeExitNodeNetwork resolves names from addrs and sends every dial to
// srv, counting the dials per checked address.
func fakeExitNodeNetwork(t *testing.T, srv *httptest.Server, addrs map[string]string) map[string]*atomic.Int32 {
	t.Helper()
	savedLookup, savedDial := lookupNetIP, dialCheckedAddr
	t.Cleanup(func() { lookupNetIP, dialCheckedAddr = savedLookup, savedDial })
	lookupNetIP = func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
		a, ok := addrs[host]
		if !ok {
			return nil, errors.New("no such host")
		}
		return []netip.Addr{netip.MustParseAddr(a)}, nil
	}
	dials := map[string]*atomic.Int32{}
	for _, a := range addrs {
		dials[a] = new(atomic.Int32)
	}
	target := strings.TrimPrefix(srv.URL, "http://")
	dialCheckedAddr = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if c, ok := dials[host]; ok {
			c.Add(1)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, target)
	}
	return dials
}

// With a public server, a node at a private address isn't contacted: it is
// left out when another node answered, and sent alone, unpinged, when none
// did, so registration goes on.
func TestPingExitNodesPrivateUnmeasured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	dials := fakeExitNodeNetwork(t, srv, map[string]string{
		"server.example": "203.0.113.1",
		"public.example": "203.0.113.7",
		"lan1.example":   "192.168.1.10",
		"lan2.example":   "fd00::10",
	})

	results := pingExitNodes([]exitnode.ExitNode{
		{ID: 1, Endpoint: "lan1.example:80"},
		{ID: 2, Endpoint: "public.example:80"},
		{ID: 3, Endpoint: "lan2.example:80"},
	}, "https://server.example")
	if len(results) != 1 || results[0].ExitNodeID != 2 || results[0].Error != "" {
		t.Errorf("with a public node answering: %+v", results)
	}

	results = pingExitNodes([]exitnode.ExitNode{
		{ID: 1, Endpoint: "lan1.example:80"},
		{ID: 4, Endpoint: "127.0.0.1:80"},
		{ID: 3, Endpoint: "lan2.example:80", WasPreviouslyConnected: true},
	}, "https://server.example")
	if len(results) != 1 || results[0].ExitNodeID != 3 || results[0].Error != "" || results[0].LatencyMs != 0 {
		t.Errorf("with no node answering: %+v", results)
	}
	if n := dials["192.168.1.10"].Load() + dials["fd00::10"].Load(); n != 0 {
		t.Errorf("private nodes dialed %d times", n)
	}
}

// With the server on a private network (a LAN-only deployment), nodes at
// private addresses are pinged.
func TestPingExitNodesPrivateServerAllowsPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	dials := fakeExitNodeNetwork(t, srv, map[string]string{
		"server.lan": "10.0.0.2",
		"lan1.lan":   "10.0.0.3",
		"lan2.lan":   "fd00::3",
	})
	results := pingExitNodes([]exitnode.ExitNode{
		{ID: 1, Endpoint: "lan1.lan:80"},
		{ID: 2, Endpoint: "lan2.lan:80"},
		{ID: 3, Endpoint: "[::1]:80"},
	}, "https://server.lan")
	if len(results) != 3 || results[0].Error != "" || results[1].Error != "" || results[2].Error != exitNodePingError {
		t.Errorf("results: %+v", results)
	}
	if dials["10.0.0.3"].Load() == 0 || dials["fd00::3"].Load() == 0 {
		t.Error("private nodes not pinged with a private server")
	}
}

func TestServerOnPrivateNetwork(t *testing.T) {
	saved := lookupNetIP
	t.Cleanup(func() { lookupNetIP = saved })
	lookupNetIP = func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
		switch host {
		case "lan.example":
			return []netip.Addr{netip.MustParseAddr("10.1.1.1"), netip.MustParseAddr("fd00::1")}, nil
		case "mixed.example":
			return []netip.Addr{netip.MustParseAddr("10.1.1.1"), netip.MustParseAddr("203.0.113.1")}, nil
		}
		return nil, errors.New("no such host")
	}
	for endpoint, want := range map[string]bool{
		"https://10.0.0.5:8443": true,
		"https://lan.example":   true,
		"https://mixed.example": false,
		"https://203.0.113.1":   false,
		"https://127.0.0.1":     false,
		"https://[fe80::1]":     false,
		"https://nowhere.test":  false,
		"":                      false,
		"not a url\x00":         false,
	} {
		if got := serverOnPrivateNetwork(context.Background(), endpoint); got != want {
			t.Errorf("%q: %v, want %v", endpoint, got, want)
		}
	}
}

func TestPingExitNodesSingleUnpinged(t *testing.T) {
	r := pingExitNodes([]exitnode.ExitNode{{ID: 3, Endpoint: "127.0.0.1:1"}}, "")
	if len(r) != 1 || r[0].ExitNodeID != 3 || r[0].Error != "" {
		t.Errorf("single node: %+v", r)
	}
}

func TestExitNodePingClientNoRedirect(t *testing.T) {
	c := newExitNodePingClient(false)
	if c.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Error("the ping client follows redirects")
	}
}
