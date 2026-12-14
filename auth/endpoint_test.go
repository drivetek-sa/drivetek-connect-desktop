package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

// TestLoginFailureKeepsCurrentEndpoint: when the new server approves the code
// but GetUser then fails, the shared client still talks to the current
// account's server with its session, and the failure doesn't expire it.
func TestLoginFailureKeepsCurrentEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/auth/device-web-auth/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"code": "ABCD-1234", "expiresInSeconds": 300}, "success": true,
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/auth/device-web-auth/poll/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"verified": true, "token": "new-token"}, "success": true,
			})
		case r.URL.Path == "/api/v1/user":
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": true, "message": "nope", "status": 401})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := api.NewAPIClient("https://current.example.com", "current-token")
	var expired atomic.Bool
	client.SetOnUnauthorized(func(string, string) { expired.Store(true) })
	am := NewAuthManager(client, &config.ConfigManager{}, nil, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	host := srv.URL
	if err := am.LoginWithDeviceAuth(ctx, &host); err == nil {
		t.Fatal("login succeeded, want the GetUser failure")
	}
	base, token := client.Endpoint()
	if base != "https://current.example.com" || token != "current-token" {
		t.Fatalf("client moved to %q with %q after a failed login", base, token)
	}
	if expired.Load() {
		t.Fatal("the new server's 401 expired the current session")
	}
}

func TestLoginRefusesPlainHTTP(t *testing.T) {
	var contacted atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted.Store(true)
	}))
	defer srv.Close()

	am := NewAuthManager(api.NewAPIClient(config.DefaultHostname, ""), &config.ConfigManager{}, nil, nil)
	// A non-loopback http address: nothing listens there, and nothing may be sent.
	host := "http://192.0.2.1"
	err := am.LoginWithDeviceAuth(context.Background(), &host)
	if !errors.Is(err, api.ErrInsecureServerURL) {
		t.Fatalf("err = %v, want ErrInsecureServerURL", err)
	}
	if msg := am.ErrorMessage(); msg == nil || !strings.Contains(*msg, "https://") {
		t.Fatalf("error message = %v, want one asking for https://", msg)
	}
	if contacted.Load() {
		t.Fatal("server contacted")
	}
}

func TestSameServerOrHTTPSUpgrade(t *testing.T) {
	for _, tc := range []struct {
		saved, next string
		want        bool
	}{
		{"https://a.example.com", "https://a.example.com/", true},
		{"http://a.example.com", "https://a.example.com", true},
		{"HTTP://A.example.com:8443", "https://a.example.com:8443", true},
		{"http://a.example.com", "https://b.example.com", false},
		{"https://a.example.com", "http://a.example.com", false},
		{"http://a.example.com", "http://b.example.com", false},
	} {
		if got := sameServerOrHTTPSUpgrade(tc.saved, tc.next); got != tc.want {
			t.Errorf("sameServerOrHTTPSUpgrade(%q, %q) = %v, want %v", tc.saved, tc.next, got, tc.want)
		}
	}
}
