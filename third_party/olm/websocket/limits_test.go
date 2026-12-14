package websocket

// Drivetek: tests for the size limits and the token request's redirect refusal.

import (
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
