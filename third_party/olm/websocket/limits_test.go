package websocket

// Drivetek: tests for the size limits and the token request's redirect refusal.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestGunzipMessage(t *testing.T) {
	msg := []byte(`{"type":"olm/sync","data":{}}`)
	got, err := gunzipMessage(gzipBytes(t, msg))
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("gunzipMessage() = %q, %v; want %q", got, err, msg)
	}

	exact, err := gunzipMessage(gzipBytes(t, make([]byte, maxMessageSize)))
	if err != nil || len(exact) != maxMessageSize {
		t.Fatalf("message of exactly maxMessageSize: len %d, err %v", len(exact), err)
	}

	// A gzip bomb: a frame of a few KB that inflates past the limit.
	bomb := gzipBytes(t, make([]byte, maxMessageSize+1))
	if len(bomb) > 1<<20 {
		t.Fatalf("test bomb is %d bytes, expected a small frame", len(bomb))
	}
	if _, err := gunzipMessage(bomb); !errors.Is(err, errMessageTooLarge) {
		t.Fatalf("gunzipMessage(bomb) error = %v, want errMessageTooLarge", err)
	}

	if _, err := gunzipMessage([]byte("not gzip")); err == nil {
		t.Fatal("gunzipMessage(garbage) succeeded")
	}
}

func TestGetTokenRefusesRedirect(t *testing.T) {
	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		var hits atomic.Int32
		var gotBody atomic.Value
		elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var b bytes.Buffer
			_, _ = b.ReadFrom(r.Body)
			gotBody.Store(b.String())
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"token":"t"}}`))
		}))
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL+r.URL.Path, code)
		}))

		c, err := NewClient("olm-id", "the-secret", "user-token", "org", origin.URL, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, _, _, err = c.getToken()
		origin.Close()
		elsewhere.Close()

		if err == nil {
			t.Errorf("%d: getToken followed the redirect and succeeded", code)
		}
		if hits.Load() != 0 {
			body, _ := gotBody.Load().(string)
			t.Errorf("%d: redirect target was requested (body %q)", code, body)
		}
	}
}

func TestGetTokenBoundsErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		chunk := []byte(strings.Repeat("x", 64<<10))
		for i := 0; i < (4*maxTokenResponseSize)/len(chunk); i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	c, err := NewClient("olm-id", "the-secret", "", "org", srv.URL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = c.getToken()
	if err == nil {
		t.Fatal("getToken succeeded on a 500")
	}
	if len(err.Error()) > maxTokenResponseSize+256 {
		t.Fatalf("error holds %d bytes of body, want at most %d", len(err.Error()), maxTokenResponseSize)
	}
}

// Drivetek: data stays raw JSON, and other messages get the smaller limit.
func TestMessageDataLimits(t *testing.T) {
	var msg WSMessage
	if err := json.Unmarshal([]byte(`{"type":"olm/wg/sync","data":{"sites":[1,2]},"configVersion":3}`), &msg); err != nil {
		t.Fatal(err)
	}
	if string(msg.Data) != `{"sites":[1,2]}` || msg.ConfigVersion != 3 {
		t.Errorf("decoded %q, version %d", msg.Data, msg.ConfigVersion)
	}
	if maxDataSize("olm/dns/blocklist") != maxMessageSize {
		t.Error("the blocklist must keep the whole message limit")
	}
	if got := maxDataSize("olm/wg/sync"); got != defaultMaxDataSize || got >= maxMessageSize {
		t.Errorf("sync limit %d, want %d", got, defaultMaxDataSize)
	}
}

// Drivetek: the whole site and peer set gets a larger limit than other
// messages, so a big org's connect or sync isn't dropped.
func TestFullSetMessagesKeepMessageLimit(t *testing.T) {
	for _, typ := range []string{"olm/wg/connect", "olm/sync"} {
		if got := maxDataSize(typ); got != maxFullSetDataSize || got <= defaultMaxDataSize {
			t.Errorf("%s limit %d, want %d", typ, got, maxFullSetDataSize)
		}
	}
	if got := maxDataSize("olm/wg/peer/add"); got != defaultMaxDataSize {
		t.Errorf("peer add limit %d, want %d", got, defaultMaxDataSize)
	}
}

// Drivetek: a message without "data" reaches its handler as JSON null, which
// decodes into a struct without error (an empty RawMessage would not).
func TestReadPumpMessageWithoutData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"olm/error"}`))
		// Wait for the client to close.
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan json.RawMessage, 1)
	c := &Client{
		handlers: map[string]MessageHandler{"olm/error": func(msg WSMessage) { got <- msg.Data }},
		done:     make(chan struct{}),
		pongWait: time.Minute,
	}
	pumpDone := make(chan struct{})
	go func() {
		c.readPumpWithDisconnectDetection(conn)
		close(pumpDone)
	}()

	select {
	case data := <-got:
		if string(data) != "null" {
			t.Errorf("data = %q, want null", data)
		}
		var v struct{ Code string }
		if err := json.Unmarshal(data, &v); err != nil {
			t.Errorf("decoding a data-less message: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler not called")
	}
	close(c.done)
	conn.Close()
	<-pumpDone
}
