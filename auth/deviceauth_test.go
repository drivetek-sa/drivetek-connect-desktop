package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

func TestPollOutcome(t *testing.T) {
	cases := []struct {
		message     string
		seenPending bool
		want        devicePollOutcome
	}{
		{"Code not yet verified", false, pollPending},
		{"", false, pollPending},
		{"Code expired", true, pollExpired},
		{"Code not found", false, pollUnknown},
		{"Code not found", true, pollClaimed},
	}
	for _, c := range cases {
		if got := pollOutcome(c.message, c.seenPending); got != c.want {
			t.Errorf("pollOutcome(%q, %v) = %v, want %v", c.message, c.seenPending, got, c.want)
		}
	}
}

// pollReply is one canned answer to GET /auth/device-web-auth/poll/:code.
type pollReply struct {
	status  int
	message string
}

// deviceAuthServer answers start with a fresh code and each poll with the
// next reply, repeating the last one.
func deviceAuthServer(t *testing.T, replies []pollReply) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	next := 0
	write := func(w http.ResponseWriter, status int, message string, data any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		ok := status < 300
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": data, "success": ok, "error": !ok, "message": message, "status": status,
		})
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/device-web-auth/start":
			write(w, 200, "Device web auth code generated", map[string]any{"code": "ABCD-1234", "expiresInSeconds": 300})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/auth/device-web-auth/poll/"):
			mu.Lock()
			reply := replies[min(next, len(replies)-1)]
			next++
			mu.Unlock()
			if reply.status >= 300 {
				write(w, reply.status, reply.message, nil)
				return
			}
			write(w, 200, reply.message, map[string]any{"verified": false})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

func loginAgainst(t *testing.T, srv *httptest.Server) (*AuthManager, error) {
	t.Helper()
	am := NewAuthManager(api.NewAPIClient(srv.URL, ""), &config.ConfigManager{}, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	host := srv.URL
	return am, am.LoginWithDeviceAuth(ctx, &host)
}

func TestDeviceAuthClaimedByAnotherPoller(t *testing.T) {
	// The first "not found" (a replica behind the new code) must not stop the
	// login; "not found" after the code was seen waiting means it was claimed.
	srv := deviceAuthServer(t, []pollReply{
		{200, "Code not found"},
		{200, "Code not yet verified"},
		{200, "Code not found"},
	})
	defer srv.Close()

	am, err := loginAgainst(t, srv)
	var authErr *AuthError
	if !errors.As(err, &authErr) || authErr.Type != AuthErrorDeviceCodeClaimed {
		t.Fatalf("err = %v, want AuthErrorDeviceCodeClaimed", err)
	}
	if am.DeviceAuthCode() != nil || am.DeviceAuthLoginURL() != nil {
		t.Error("device code still shown after the login stopped")
	}
}

func TestDeviceAuthExpiredByServer(t *testing.T) {
	srv := deviceAuthServer(t, []pollReply{{200, "Code expired"}})
	defer srv.Close()

	_, err := loginAgainst(t, srv)
	var authErr *AuthError
	if !errors.As(err, &authErr) || authErr.Type != AuthErrorDeviceCodeExpired {
		t.Fatalf("err = %v, want AuthErrorDeviceCodeExpired", err)
	}
}

func TestDeviceAuthApprovingLoginInvalid(t *testing.T) {
	const message = "The login that approved this device is no longer valid"
	srv := deviceAuthServer(t, []pollReply{{401, message}})
	defer srv.Close()

	_, err := loginAgainst(t, srv)
	if err == nil || err.Error() != message {
		t.Fatalf("err = %v, want %q", err, message)
	}
}
