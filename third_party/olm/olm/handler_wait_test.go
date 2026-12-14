package olm

// Drivetek: a stop or Close waits for the message handler running on the
// tunnel's websocket before tearing down, and no handler of that websocket
// runs after. Run with -race: the handler and the teardown touch the same
// fields.

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fosrl/olm/websocket"
)

func TestCloseWaitsForRunningHandler(t *testing.T) {
	for range 20 {
		o := newCloseTestOlm(t)
		ws := newTestClient(t, "http://127.0.0.1:1")
		o.websocket = ws
		o.tunnelRunning.Store(true)
		o.stopRegister = func() {}

		started := make(chan struct{})
		var handlerDone atomic.Bool
		go ws.RunHandler(func() {
			close(started)
			time.Sleep(5 * time.Millisecond)
			// What a handler does mid-connect: state the teardown clears.
			o.stopRegister = func() {}
			o.primaryTunnelIP = o.primaryTunnelIP.Next()
			handlerDone.Store(true)
		})
		<-started

		if err := o.StopTunnel(); err != nil {
			t.Fatal(err)
		}
		if !handlerDone.Load() {
			t.Fatal("StopTunnel tore down before the running handler finished")
		}
		if o.stopRegister != nil {
			t.Fatal("the handler's state outlived the teardown")
		}
		if ws.RunHandler(func() { t.Error("a handler ran after the stop") }) {
			t.Fatal("RunHandler ran after the stop")
		}
	}
}

// olm/terminate takes lifecycleMu, which a stop holds while it waits for
// handlers, so it runs on its own goroutine: a terminate racing a stop
// must not deadlock.
func TestTerminateDuringStopDoesNotDeadlock(t *testing.T) {
	o := newCloseTestOlm(t)
	ws := newTestClient(t, "http://127.0.0.1:1")
	o.websocket = ws
	o.tunnelRunning.Store(true)

	inHandler := make(chan struct{})
	go ws.RunHandler(func() {
		close(inHandler)
		// The olm/terminate registration in startTunnel: handed off.
		go o.handleTerminate(ws, websocketMessage(`{"code":"X","message":"bye"}`))
		time.Sleep(5 * time.Millisecond)
	})
	<-inHandler

	done := make(chan struct{})
	go func() {
		_ = o.StopTunnel()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("StopTunnel deadlocked with a terminate")
	}
}

func websocketMessage(data string) websocket.WSMessage {
	return websocket.WSMessage{Type: "olm/terminate", Data: json.RawMessage(data)}
}
