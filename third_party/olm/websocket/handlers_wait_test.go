package websocket

// Drivetek: WaitHandlers waits for the handler running on the read
// goroutine, and no handler starts after it. Run with -race.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWaitHandlersWaitsForRunningHandler(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for range 2 {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"olm/wg/connect","data":{}}`))
		}
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var runs, finished atomic.Int32
	c := &Client{
		handlers: map[string]MessageHandler{"olm/wg/connect": func(WSMessage) {
			if runs.Add(1) == 1 {
				close(started)
				<-release
			}
			finished.Add(1)
		}},
		done:     make(chan struct{}),
		pongWait: time.Minute,
	}
	pumpDone := make(chan struct{})
	go func() {
		c.readPumpWithDisconnectDetection(conn)
		close(pumpDone)
	}()

	<-started
	waited := make(chan struct{})
	go func() {
		c.WaitHandlers()
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("WaitHandlers returned while a handler was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitHandlers did not return after the handler did")
	}
	if finished.Load() != 1 {
		t.Errorf("%d handlers finished, want 1", finished.Load())
	}
	if c.RunHandler(func() { t.Error("RunHandler ran after WaitHandlers") }) {
		t.Error("RunHandler reported running after WaitHandlers")
	}

	close(c.done)
	conn.Close()
	<-pumpDone
	if runs.Load() != 1 {
		t.Errorf("handler ran %d times; the second message came after WaitHandlers", runs.Load())
	}
}
