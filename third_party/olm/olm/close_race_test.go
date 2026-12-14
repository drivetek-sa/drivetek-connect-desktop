package olm

// Drivetek: Close runs under lifecycleMu and once per tunnel, so the
// teardowns that upstream ran unlocked (/exit, olm/terminate, an auth error)
// can't interleave with a start or with each other. Run with -race.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/fosrl/olm/api"
	"github.com/fosrl/olm/websocket"
)

// newCloseTestOlm is an Olm with just what Close and startTunnel need, and
// nothing that touches the host's DNS.
func newCloseTestOlm(t *testing.T) *Olm {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	o := &Olm{
		apiServer:       api.NewAPIStub(),
		olmCtx:          ctx,
		stopPeerInits:   make(map[string]func()),
		stopPeerSends:   make(map[string]peerSender),
		olmConfig:       OlmConfig{DisableBlockPage: true},
		tunnelConfig:    TunnelConfig{NativeDNSManaged: true},
		jitPendingSites: make(map[int]string),
	}
	return o
}

func newTestClient(t *testing.T, endpoint string) *websocket.Client {
	t.Helper()
	ws, err := websocket.NewClient("olm-id", "secret", "", "org", endpoint, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestConcurrentCloseRunsOnce(t *testing.T) {
	o := newCloseTestOlm(t)
	o.websocket = newTestClient(t, "http://127.0.0.1:1")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o.Close()
		}()
	}
	wg.Wait()
	if o.websocket != nil || !o.closed {
		t.Fatalf("after Close: websocket %v, closed %v", o.websocket, o.closed)
	}
}

// A handler of a client that is no longer the tunnel's (a stop and a new
// start ran while it waited for the lock) closes nothing.
func TestCloseForStaleClient(t *testing.T) {
	o := newCloseTestOlm(t)
	old := newTestClient(t, "http://127.0.0.1:1")
	cur := newTestClient(t, "http://127.0.0.1:1")
	o.websocket = cur
	if o.closeFor(old) || o.websocket != cur || o.closed {
		t.Fatal("a stale client's close tore down the current tunnel")
	}
	if !o.closeFor(cur) || o.websocket != nil {
		t.Fatal("the current client's close did nothing")
	}
	if o.closeFor(cur) {
		t.Fatal("a second close for the same client ran")
	}
}

// A Close (as /exit or olm/terminate run it) racing a start must neither
// panic nor leave the start using a nil websocket, and StopTunnel after it
// still ends the tunnel.
func TestCloseDuringStart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	for range 10 {
		o := newCloseTestOlm(t)
		started := make(chan struct{})
		go func() {
			defer close(started)
			o.StartTunnel(TunnelConfig{ID: "olm-id", Secret: "secret", Endpoint: srv.URL, OrgID: "org", NativeDNSManaged: true})
		}()
		o.Close()
		// Wait until the start is running (then stop it) or has returned.
		deadline := time.Now().Add(10 * time.Second)
	wait:
		for {
			select {
			case <-started:
				break wait
			default:
			}
			o.lifecycleMu.Lock()
			running := o.tunnelRunning.Load()
			o.lifecycleMu.Unlock()
			if running {
				if err := o.StopTunnel(); err != nil {
					t.Fatal(err)
				}
				<-started
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("StartTunnel neither ran nor returned")
			}
			time.Sleep(time.Millisecond)
		}
		if o.tunnelRunning.Load() {
			t.Fatal("tunnel still running")
		}
	}
}
