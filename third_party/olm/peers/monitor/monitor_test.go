package monitor

import (
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/fosrl/newt/bind"
	"github.com/fosrl/olm/api"
	wgConn "golang.zx2c4.com/wireguard/conn"
)

// listenLoopback opens a UDP socket on 127.0.0.1 that is closed when the test ends.
func listenLoopback(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("failed to listen on loopback: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// startReachableEndpoint returns the address of a loopback endpoint that answers holepunch
// test requests the way a site does.
func startReachableEndpoint(t *testing.T) string {
	t.Helper()
	conn := listenLoopback(t)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < bind.MagicTestRequestLen || !bytes.HasPrefix(buf[:n], bind.MagicTestRequest) {
				continue
			}
			resp := make([]byte, bind.MagicTestResponseLen)
			copy(resp, bind.MagicTestResponse)
			copy(resp[len(bind.MagicTestResponse):], buf[len(bind.MagicTestRequest):bind.MagicTestRequestLen])
			_, _ = conn.WriteToUDP(resp, addr)
		}
	}()
	return conn.LocalAddr().String()
}

// startUnreachableEndpoint returns the address of a loopback endpoint that never answers,
// standing in for an endpoint that can't be reached from this client.
func startUnreachableEndpoint(t *testing.T) string {
	t.Helper()
	return listenLoopback(t).LocalAddr().String()
}

// newTestPeerMonitor returns a PeerMonitor whose holepunch tester sends its probes from a
// loopback SharedBind. Only the tester is started, not the monitor loops, so the test drives
// the monitor by hand.
func newTestPeerMonitor(t *testing.T) *PeerMonitor {
	t.Helper()

	sharedBind, err := bind.New(listenLoopback(t))
	if err != nil {
		t.Fatalf("failed to create SharedBind: %v", err)
	}
	t.Cleanup(func() { sharedBind.Close() })

	// SharedBind only delivers test responses to the tester from its receive path, which
	// WireGuard would normally be calling.
	recvFuncs, _, err := sharedBind.Open(0)
	if err != nil {
		t.Fatalf("failed to open SharedBind: %v", err)
	}
	go func() {
		bufs := [][]byte{make([]byte, 1500)}
		sizes := make([]int, 1)
		eps := make([]wgConn.Endpoint, 1)
		for {
			if _, err := recvFuncs[0](bufs, sizes, eps); err != nil {
				return
			}
		}
	}()

	pm := NewPeerMonitor(nil, nil, "", sharedBind, nil, nil)
	pm.rapidTestTimeout = 500 * time.Millisecond
	pm.rapidTestInterval = 10 * time.Millisecond
	pm.rapidTestMaxAttempts = 1

	if err := pm.holepunchTester.Start(); err != nil {
		t.Fatalf("failed to start holepunch tester: %v", err)
	}
	t.Cleanup(pm.holepunchTester.Stop)

	return pm
}

// A site's active local endpoint stopped answering, the public endpoint is unreachable too
// (e.g. the client is on the site's LAN and the router doesn't hairpin), but another local
// candidate answers. The WireGuard peer has to be moved to that candidate.
func TestRapidTestOnLocalFallbackSwitchesToLocalWinner(t *testing.T) {
	const siteID = 1

	pm := newTestPeerMonitor(t)

	deadLocal := startUnreachableEndpoint(t)
	liveLocal := startReachableEndpoint(t)
	public := startUnreachableEndpoint(t)

	localEndpoints := []string{deadLocal, liveLocal}
	// The monitor address is inside the tunnel; it isn't dialed since the monitor isn't started.
	if err := pm.AddPeer(siteID, "100.90.128.1:21821", public, localEndpoints); err != nil {
		t.Fatalf("AddPeer failed: %v", err)
	}

	var switchedTo []string
	pm.SetLocalConnectionCallbacks(
		func(_ int, endpoint string) { switchedTo = append(switchedTo, endpoint) },
		func(int) {},
	)

	// State right after checkLocalEndpoints gave up on deadLocal: no local endpoint active,
	// the WireGuard peer back on the public endpoint.
	pm.rapidTestOnLocalFallback(siteID, public, remainingLocalCandidates(localEndpoints, deadLocal))

	if len(switchedTo) != 1 || switchedTo[0] != liveLocal {
		t.Fatalf("local switch callback calls = %q, want [%q] (monitor's active local endpoint: %q)",
			switchedTo, liveLocal, pm.localActiveEndpoint[siteID])
	}
}

// A site on an active local endpoint is skipped by the holepunch checks, which are what
// refresh every other site's status. Each successful re-test of the local endpoint has to
// refresh it instead, or the site's lastSeen stays at the time it went local.
func TestCheckLocalEndpointsRefreshesActiveLocalPeerStatus(t *testing.T) {
	const siteID = 1

	pm := newTestPeerMonitor(t)
	pm.apiServer = api.NewAPIStub()

	liveLocal := startReachableEndpoint(t)
	public := startUnreachableEndpoint(t)
	// The monitor address is inside the tunnel; it isn't dialed since the monitor isn't started.
	if err := pm.AddPeer(siteID, "100.90.128.1:21821", public, []string{liveLocal}); err != nil {
		t.Fatalf("AddPeer failed: %v", err)
	}
	pm.running = true
	pm.wgConnectionStatus[siteID] = true

	// The first check switches the site to its local endpoint.
	if !pm.checkLocalEndpoints() {
		t.Fatalf("first check didn't switch to the local endpoint")
	}
	if got := pm.localActiveEndpoint[siteID]; got != liveLocal {
		t.Fatalf("active local endpoint = %q, want %q", got, liveLocal)
	}

	stale := time.Now().Add(-time.Hour)
	pm.apiServer.UpdatePeerLocalStatus(siteID, liveLocal, true)
	pm.apiServer.GetStatus().PeerStatuses[siteID].LastSeen = stale

	// The next check re-tests the active local endpoint; it still answers.
	if pm.checkLocalEndpoints() {
		t.Fatalf("re-test of a working local endpoint reported a status change")
	}

	status := pm.apiServer.GetStatus().PeerStatuses[siteID]
	if !status.LastSeen.After(stale) {
		t.Errorf("lastSeen = %v, want it refreshed after %v", status.LastSeen, stale)
	}
	if !status.Connected || !status.IsLocal || status.IsRelay || status.Endpoint != liveLocal {
		t.Errorf("status = connected %v, local %v, relay %v, endpoint %q; want connected local %q",
			status.Connected, status.IsLocal, status.IsRelay, status.Endpoint, liveLocal)
	}
	if status.RTT <= 0 {
		t.Errorf("rtt = %v, want the local re-test's RTT", status.RTT)
	}
}
