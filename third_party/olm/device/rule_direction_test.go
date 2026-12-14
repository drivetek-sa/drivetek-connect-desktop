package device

// Drivetek: tests for per-rule directions (AddDirectedRule).

import (
	"net/netip"
	"os"
	"sync"
	"testing"

	"github.com/fosrl/newt/logger"
	"golang.zx2c4.com/wireguard/tun"
)

// newTestDevice returns a MiddleDevice on a fakeTun. newt's logger
// initializes itself lazily without a lock, so do that here first, before the
// device's pump goroutine logs.
func newTestDevice(t *testing.T) (*MiddleDevice, *fakeTun) {
	logger.Init(nil)
	ft := newFakeTun()
	d := NewMiddleDevice(ft)
	t.Cleanup(func() { d.Close() })
	return d, ft
}

// fakeTun is a tun.Device whose Read blocks until Close and whose Write
// records the packets the host would receive.
type fakeTun struct {
	mu      sync.Mutex
	written [][]byte
	closed  chan struct{}
	once    sync.Once
	events  chan tun.Event
}

func newFakeTun() *fakeTun {
	return &fakeTun{closed: make(chan struct{}), events: make(chan tun.Event)}
}

func (f *fakeTun) File() *os.File { return nil }
func (f *fakeTun) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	<-f.closed
	return 0, os.ErrClosed
}
func (f *fakeTun) Write(bufs [][]byte, offset int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range bufs {
		f.written = append(f.written, append([]byte(nil), b[offset:]...))
	}
	return len(bufs), nil
}
func (f *fakeTun) MTU() (int, error)        { return 1420, nil }
func (f *fakeTun) Name() (string, error)    { return "fake", nil }
func (f *fakeTun) Events() <-chan tun.Event { return f.events }
func (f *fakeTun) BatchSize() int           { return 1 }
func (f *fakeTun) Close() error             { f.once.Do(func() { close(f.closed) }); return nil }
func (f *fakeTun) writtenCount() int        { f.mu.Lock(); defer f.mu.Unlock(); return len(f.written) }

// udpTo builds an IPv4/UDP packet addressed to dst.
func udpTo(dst netip.Addr) []byte {
	p := buildIPv4UDPPacket([]byte("query"))
	a := dst.As4()
	copy(p[16:20], a[:])
	return p
}

// countingHandler counts the packets it sees and drops them.
type countingHandler struct {
	mu sync.Mutex
	n  int
}

func (h *countingHandler) handle([]byte) bool { h.mu.Lock(); h.n++; h.mu.Unlock(); return true }
func (h *countingHandler) count() int         { h.mu.Lock(); defer h.mu.Unlock(); return h.n }

func TestRuleDirections(t *testing.T) {
	addr := netip.MustParseAddr("100.96.128.1")
	other := netip.MustParseAddr("100.96.128.2")

	for _, tc := range []struct {
		name               string
		dir                RuleDirection
		wantUp, wantDown   int
		wantHostReceivesDn bool
	}{
		{"both", RuleBothDirections, 1, 1, false},
		{"upstream", RuleUpstream, 1, 0, true},
		{"downstream", RuleDownstream, 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ft := newTestDevice(t)

			h := &countingHandler{}
			d.AddDirectedRule(addr, tc.dir, h.handle)

			// Up: a packet from the host (InjectOutbound goes through Read).
			d.InjectOutbound(udpTo(addr))
			bufs := [][]byte{make([]byte, 2048)}
			sizes := []int{0}
			n, err := d.Read(bufs, sizes, 0)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if h.count() != tc.wantUp {
				t.Errorf("upstream: handler saw %d packets, want %d", h.count(), tc.wantUp)
			}
			if wantN := 1 - tc.wantUp; n != wantN {
				t.Errorf("upstream: Read returned %d packets, want %d", n, wantN)
			}

			// Down: a packet from a WireGuard peer (Write).
			if _, err := d.Write([][]byte{udpTo(addr)}, 0); err != nil {
				t.Fatalf("Write: %v", err)
			}
			if got := h.count() - tc.wantUp; got != tc.wantDown {
				t.Errorf("downstream: handler saw %d packets, want %d", got, tc.wantDown)
			}
			if got := ft.writtenCount() == 1; got != tc.wantHostReceivesDn {
				t.Errorf("downstream: host received packet = %v, want %v", got, tc.wantHostReceivesDn)
			}

			// A rule never sees packets for another address.
			before := h.count()
			d.InjectOutbound(udpTo(other))
			if n, _ := d.Read(bufs, sizes, 0); n != 1 {
				t.Errorf("Read for other address returned %d packets, want 1", n)
			}
			if _, err := d.Write([][]byte{udpTo(other)}, 0); err != nil {
				t.Fatalf("Write: %v", err)
			}
			if h.count() != before {
				t.Errorf("handler saw a packet for another address")
			}

			// RemoveRule removes directed rules too.
			d.RemoveRule(addr)
			d.InjectOutbound(udpTo(addr))
			if n, _ := d.Read(bufs, sizes, 0); n != 1 {
				t.Errorf("after RemoveRule, Read returned %d packets, want 1", n)
			}
		})
	}
}

// AddRule keeps upstream's behavior: the rule sees both directions. The peer
// monitor relies on this to receive replies from the tunnel.
func TestAddRuleSeesBothDirections(t *testing.T) {
	addr := netip.MustParseAddr("100.96.128.1")
	h := &countingHandler{}
	d, _ := newTestDevice(t)
	d.AddRule(addr, h.handle)

	d.InjectOutbound(udpTo(addr))
	bufs := [][]byte{make([]byte, 2048)}
	if _, err := d.Read(bufs, []int{0}, 0); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if _, err := d.Write([][]byte{udpTo(addr)}, 0); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if h.count() != 2 {
		t.Errorf("handler saw %d packets, want 2", h.count())
	}
}

// An upstream rule plus a downstream drop rule (the DNS proxy's setup) keeps
// peer packets away from both the handler and the host.
func TestUpstreamRuleWithDownstreamDrop(t *testing.T) {
	addr := netip.MustParseAddr("100.96.128.1")
	h := &countingHandler{}
	rules := []FilterRule{
		{DestIP: addr, Handler: h.handle, Direction: RuleUpstream},
		{DestIP: addr, Handler: func([]byte) bool { return true }, Direction: RuleDownstream},
	}
	out := filterDownstreamBufs([][]byte{udpTo(addr)}, rules, 0)
	if len(out) != 0 {
		t.Errorf("peer packet passed to the host")
	}
	if h.count() != 0 {
		t.Errorf("upstream handler saw a peer packet")
	}
}
