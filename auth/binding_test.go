package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

func TestMarkSessionExpiredForStaleEndpoint(t *testing.T) {
	client := api.NewAPIClient("https://a.example.com", "token-a")
	am := NewAuthManager(client, &config.ConfigManager{}, &config.AccountManager{Accounts: map[string]config.Account{}}, nil)

	// The client moved on before the 401's handler ran.
	client.SetEndpoint("https://b.example.com", "token-b")
	am.MarkSessionExpiredFor("https://a.example.com", "token-a")
	if am.SessionExpired() {
		t.Fatal("a 401 for the previous session expired the current one")
	}

	am.MarkSessionExpiredFor("https://b.example.com", "token-b")
	if !am.SessionExpired() {
		t.Fatal("a 401 for the current session didn't expire it")
	}
}

func TestCheckUserMatches(t *testing.T) {
	if err := CheckUserMatches(&api.User{UserId: "u1"}, "u1"); err != nil {
		t.Errorf("same user: %v", err)
	}
	u := &api.User{Id: "u1"}
	if err := CheckUserMatches(u, "u1"); err != nil || u.UserId != "u1" {
		t.Errorf("id only: %v, UserId %q", err, u.UserId)
	}
	for _, u := range []*api.User{{UserId: "u2"}, {Id: "u2"}, {}, nil} {
		if err := CheckUserMatches(u, "u1"); !errors.Is(err, ErrUserMismatch) {
			t.Errorf("CheckUserMatches(%+v, u1) = %v, want ErrUserMismatch", u, err)
		}
	}
}

func TestEnsureOlmCredentialsNeedsAccountServer(t *testing.T) {
	accounts := &config.AccountManager{Accounts: map[string]config.Account{
		"u1": {UserID: "u1", Hostname: "https://a.example.com"},
	}}
	client := api.NewAPIClient("https://b.example.com", "token-b")
	am := NewAuthManager(client, &config.ConfigManager{}, accounts, nil)
	if err := am.EnsureOlmCredentials("u1"); err == nil {
		t.Fatal("EnsureOlmCredentials ran against another server than the account's")
	}
}

// TestCanceledAttemptKeepsNextCode: an attempt whose start request is still
// out when the sheet goes back (ClearDeviceAuth) must not show its code later.
func TestCanceledAttemptKeepsNextCode(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/device-web-auth/start" {
			http.NotFound(w, r)
			return
		}
		started <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"code": "AAAA-1111", "expiresInSeconds": 300}, "success": true,
		})
	}))
	defer srv.Close()

	am := NewAuthManager(api.NewAPIClient(srv.URL, ""), &config.ConfigManager{}, nil, nil)
	host := srv.URL
	done := make(chan error, 1)
	go func() { done <- am.LoginWithDeviceAuth(context.Background(), &host) }()

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("start request never arrived")
	}
	am.ClearDeviceAuth()
	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("superseded attempt returned %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("superseded attempt kept running")
	}
	if code := am.DeviceAuthCode(); code != nil {
		t.Fatalf("superseded attempt set its code %q", *code)
	}
	if am.IsDeviceAuthInProgress() {
		t.Fatal("still in progress after the attempt ended")
	}
}
