package olm

// Drivetek: the exit node ping run before registration, in place of newt's
// exitnode.PingExitNodes. The server sends the candidate exit nodes in
// olm/ping/exitNodes (up to 20,000 under the websocket limits), and newt
// HTTP-GETs each in turn from this root/SYSTEM process (three tries, 5 s
// each, following redirects) on the websocket read goroutine, then sends
// each error's text back: a server could use it to scan the client's LAN
// and loopback services and read the results, and stall the read loop for
// hours. Here at most maxPingExitNodes are pinged, concurrently, under one
// deadline, off the read goroutine; an endpoint must resolve to public
// addresses only (checked on the address actually dialed, so a DNS answer
// can't switch it after the check); redirects are not followed; and a
// failure is reported as a generic error.
//
// Private (RFC 1918, ULA) addresses are pinged too when the tunnel's own
// server resolves to one: a LAN-only deployment, whose exit nodes are on
// the same network as the server it already trusts. Otherwise a node at a
// private address is not contacted but left unmeasured: it is dropped from
// the results when another node answered, and when none did, the first
// one is reported alone and unpinged, as newt reports a single node, so
// the server still registers the client. Loopback, link-local, multicast
// and unspecified addresses are never contacted.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/exitnode"
	"github.com/fosrl/newt/logger"
)

const (
	// maxPingExitNodes is the most exit nodes pinged; the rest are left
	// out of the results. Real deployments offer a handful.
	maxPingExitNodes = 16
	// exitNodePingDeadline bounds the whole ping, all nodes and tries.
	exitNodePingDeadline = 10 * time.Second
	// exitNodePingTimeout bounds one try, as newt did.
	exitNodePingTimeout  = 5 * time.Second
	exitNodePingAttempts = 3
	// exitNodePingError is the error sent to the server for a node that
	// could not be pinged, instead of the local error text.
	exitNodePingError = "ping failed"
)

// errNonPublicAddress refuses an exit node that resolves to an address on
// this host (loopback, unspecified), a link-local or multicast address.
var errNonPublicAddress = errors.New("exit node endpoint is not a public address")

// errPrivateAddress refuses an exit node that resolves to a private (RFC
// 1918 or ULA) address while the tunnel's server isn't on one; the node is
// reported unmeasured, not failed.
var errPrivateAddress = errors.New("exit node endpoint is a private address")

// publicAddr reports whether a is an address an exit node may have: not
// private, loopback, link-local, multicast or unspecified.
func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && !a.IsPrivate() && !a.IsLoopback() && !a.IsLinkLocalUnicast() &&
		!a.IsLinkLocalMulticast() && !a.IsInterfaceLocalMulticast() && !a.IsMulticast() &&
		!a.IsUnspecified()
}

// privateAddr reports whether a is a private (RFC 1918 or ULA) address.
func privateAddr(a netip.Addr) bool { return a.Unmap().IsPrivate() }

// lookupNetIP resolves a host name; a variable so tests can fake it.
var lookupNetIP = net.DefaultResolver.LookupNetIP

// dialCheckedAddr dials an address dialExitNode checked; a variable so
// tests can point it at a local server.
var dialCheckedAddr = (&net.Dialer{}).DialContext

// resolveHost returns host's addresses: itself when it is an IP literal.
func resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	addrs, err := lookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	return addrs, nil
}

// serverOnPrivateNetwork reports whether the tunnel's server (its endpoint
// URL, as in TunnelConfig.Endpoint) resolves to private addresses only, so
// its exit nodes may be on the same private network.
func serverOnPrivateNetwork(ctx context.Context, endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return false
	}
	addrs, err := resolveHost(ctx, u.Hostname())
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if !privateAddr(a) {
			return false
		}
	}
	return true
}

// dialExitNode dials addr only if every address its host resolves to is
// public, or private when allowPrivate, and dials one of those checked
// addresses.
func dialExitNode(ctx context.Context, network, addr string, allowPrivate bool) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	addrs, err := resolveHost(ctx, host)
	if err != nil {
		return nil, err
	}
	var private netip.Addr
	for _, a := range addrs {
		switch {
		case publicAddr(a):
		case privateAddr(a):
			private = a
		default:
			return nil, fmt.Errorf("%w: %s", errNonPublicAddress, a)
		}
	}
	if private.IsValid() && !allowPrivate {
		return nil, fmt.Errorf("%w: %s", errPrivateAddress, private)
	}
	var lastErr error
	for _, a := range addrs {
		conn, err := dialCheckedAddr(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// exitNodePingURL is newt's URL for a node's endpoint: http unless it
// names a scheme, with /ping appended.
func exitNodePingURL(endpoint string) string {
	url := endpoint
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		url = "http://" + url
	}
	if !strings.HasSuffix(url, "/ping") {
		url = strings.TrimRight(url, "/") + "/ping"
	}
	return url
}

// newExitNodePingClient is the HTTP client for one node: public addresses
// only (and private ones when allowPrivate), no redirects, no proxy.
func newExitNodePingClient(allowPrivate bool) *http.Client {
	return &http.Client{
		Timeout: exitNodePingTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialExitNode(ctx, network, addr, allowPrivate)
			},
			TLSHandshakeTimeout: exitNodePingTimeout,
			MaxIdleConns:        1,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// pingExitNode returns a node's average latency over the tries that got a
// response, or the last error.
func pingExitNode(ctx context.Context, node exitnode.ExitNode, allowPrivate bool) (time.Duration, error) {
	client := newExitNodePingClient(allowPrivate)
	defer client.CloseIdleConnections()
	pingURL := exitNodePingURL(node.Endpoint)
	var total time.Duration
	var lastErr error
	successes := 0
	for range exitNodePingAttempts {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, pingURL, nil)
		if err != nil {
			return 0, err
		}
		start := time.Now()
		resp, err := client.Do(req)
		latency := time.Since(start)
		if err != nil {
			lastErr = err
			if errors.Is(err, errNonPublicAddress) || errors.Is(err, errPrivateAddress) || ctx.Err() != nil {
				break
			}
			continue
		}
		resp.Body.Close()
		total += latency
		successes++
	}
	if successes == 0 {
		return 0, lastErr
	}
	return total / time.Duration(successes), nil
}

// pingExitNodes is exitnode.PingExitNodes(nodes, "", false) with the limits
// above. A single node is returned unpinged, as newt does. serverEndpoint is
// the tunnel's server URL, which decides whether private addresses may be
// pinged (see the top of this file).
func pingExitNodes(nodes []exitnode.ExitNode, serverEndpoint string) []exitnode.ExitNodePingResult {
	if len(nodes) == 0 {
		return nil
	}
	result := func(node exitnode.ExitNode, latency time.Duration, errMsg string) exitnode.ExitNodePingResult {
		return exitnode.ExitNodePingResult{
			ExitNodeID:             node.ID,
			LatencyMs:              latency.Milliseconds(),
			Weight:                 node.Weight,
			Error:                  errMsg,
			Name:                   node.Name,
			Endpoint:               node.Endpoint,
			WasPreviouslyConnected: node.WasPreviouslyConnected,
		}
	}
	if len(nodes) == 1 {
		return []exitnode.ExitNodePingResult{result(nodes[0], 0, "")}
	}
	if len(nodes) > maxPingExitNodes {
		logger.Warn("Server offered %d exit nodes; pinging the first %d", len(nodes), maxPingExitNodes)
		nodes = nodes[:maxPingExitNodes]
	}

	ctx, cancel := context.WithTimeout(context.Background(), exitNodePingDeadline)
	defer cancel()
	allowPrivate := serverOnPrivateNetwork(ctx, serverEndpoint)
	results := make([]exitnode.ExitNodePingResult, len(nodes))
	unmeasured := make([]bool, len(nodes))
	var wg sync.WaitGroup
	for i, node := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			latency, err := pingExitNode(ctx, node, allowPrivate)
			switch {
			case errors.Is(err, errPrivateAddress):
				logger.Info("Not pinging exit node %d (%s): %v", node.ID, node.Endpoint, err)
				unmeasured[i] = true
			case err != nil:
				logger.Warn("Failed to ping exit node %d (%s): %v", node.ID, node.Endpoint, err)
				results[i] = result(node, 0, exitNodePingError)
			default:
				results[i] = result(node, latency, "")
			}
		}()
	}
	wg.Wait()

	// Unmeasured nodes are left out. When no node answered, the first
	// unmeasured one (the one connected before, if any) goes alone and
	// unpinged, as newt sends a single node, so registration goes on.
	var measured []exitnode.ExitNodePingResult
	answered := false
	pick := -1
	for i := range nodes {
		if unmeasured[i] {
			if pick < 0 || (nodes[i].WasPreviouslyConnected && !nodes[pick].WasPreviouslyConnected) {
				pick = i
			}
			continue
		}
		measured = append(measured, results[i])
		answered = answered || results[i].Error == ""
	}
	if !answered && pick >= 0 {
		logger.Info("No exit node could be pinged; sending exit node %d unpinged", nodes[pick].ID)
		return []exitnode.ExitNodePingResult{result(nodes[pick], 0, "")}
	}
	return measured
}
