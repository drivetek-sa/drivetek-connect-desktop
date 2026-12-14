package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/managers/secretstore"
	"github.com/t1nk333r/drivetek-connect-desktop/secrets"
)

// fakeSecretsIPC is an in-memory manager secrets store.
type fakeSecretsIPC struct {
	mu       sync.Mutex
	notReady bool
	users    map[string]secretstore.UserSecrets
}

func (f *fakeSecretsIPC) Ready() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.notReady
}

func (f *fakeSecretsIPC) GetUserSecrets(userID string) (secretstore.UserSecrets, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[userID], nil
}

func (f *fakeSecretsIPC) SaveUserSecrets(userID string, u secretstore.SecretsUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.users[userID]
	if u.SetSessionToken {
		s.SessionToken = u.Secrets.SessionToken
	}
	if u.SetOlmId {
		s.OlmId = u.Secrets.OlmId
	}
	if u.SetOlmSecret {
		s.OlmSecret = u.Secrets.OlmSecret
	}
	if u.SetOlmHost {
		s.OlmHost = u.Secrets.OlmHost
	}
	f.users[userID] = s
	return nil
}

func (f *fakeSecretsIPC) DeleteUserSecrets(userID string, flags secretstore.DeleteSecretsFlags) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.users[userID]
	if flags.SessionToken {
		s.SessionToken = ""
	}
	if flags.OlmCredentials {
		s.OlmId, s.OlmSecret, s.OlmHost = "", "", ""
	}
	f.users[userID] = s
	return nil
}

func (f *fakeSecretsIPC) get(userID string) secretstore.UserSecrets {
	s, _ := f.GetUserSecrets(userID)
	return s
}

func useFakeSecrets(t *testing.T, users map[string]secretstore.UserSecrets) *fakeSecretsIPC {
	t.Helper()
	f := &fakeSecretsIPC{users: users}
	secrets.SetIPCAPI(f)
	t.Cleanup(func() { secrets.SetIPCAPI(nil) })
	return f
}

func useMarker(t *testing.T) string {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "olm-host-migrated")
	prev := legacyOlmMigrationMarker
	legacyOlmMigrationMarker = func() string { return marker }
	t.Cleanup(func() { legacyOlmMigrationMarker = prev })
	return marker
}

// TestLegacyOlmBindingRunsOnce: unbound credentials are bound to their saved
// account's server once; an account added later under a signed-out user ID
// doesn't get them bound to its server.
func TestLegacyOlmBindingRunsOnce(t *testing.T) {
	marker := useMarker(t)
	fake := useFakeSecrets(t, map[string]secretstore.UserSecrets{
		"u1": {OlmId: "o1", OlmSecret: "s1"},
		"u2": {OlmId: "o2", OlmSecret: "s2"}, // its account was signed out
	})
	accounts := &config.AccountManager{Accounts: map[string]config.Account{
		"u1": {UserID: "u1", Hostname: "https://a.example.com"},
	}}
	am := NewAuthManager(api.NewAPIClient("https://a.example.com", ""), &config.ConfigManager{}, accounts, secrets.NewSecretManager())

	// The manager isn't reachable: nothing is recorded, so it runs again.
	fake.notReady = true
	am.bindLegacyOlmCredentials()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("migration recorded as done although the secrets couldn't be read")
	}
	fake.notReady = false

	am.bindLegacyOlmCredentials()
	if got := fake.get("u1").OlmHost; got != "https://a.example.com" {
		t.Fatalf("u1 OlmHost = %q, want its account's server", got)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("migration not recorded: %v", err)
	}

	// Another server later signs in under the signed-out user ID.
	accounts.Accounts["u2"] = config.Account{UserID: "u2", Hostname: "https://evil.example.com"}
	am.bindLegacyOlmCredentials()
	if got := fake.get("u2").OlmHost; got != "" {
		t.Fatalf("u2's credentials were bound to %q after the migration ran", got)
	}
}

func jsonOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "success": true})
}

// TestSignInDeletesUnboundCredentialsOfNewID: a sign-in under a user ID with
// no account drops credentials with no server recorded; an existing
// account's are kept.
func TestSignInDeletesUnboundCredentialsOfNewID(t *testing.T) {
	useMarker(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	fake := useFakeSecrets(t, map[string]secretstore.UserSecrets{
		"u1": {OlmId: "o1", OlmSecret: "s1"},
		"u2": {OlmId: "o2", OlmSecret: "s2"},
	})
	accounts := &config.AccountManager{Accounts: map[string]config.Account{
		"u1": {UserID: "u1", Hostname: srv.URL},
	}, ActiveUserID: "u1"}
	client := api.NewAPIClient(srv.URL, "t1")
	sm := secrets.NewSecretManager()
	am := NewAuthManager(client, &config.ConfigManager{}, accounts, sm)

	if err := am.handleSuccessfulAuth(&api.User{UserId: "u2"}, srv.URL, "t2"); err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if s := fake.get("u2"); s.OlmId != "" || s.OlmSecret != "" {
		t.Fatalf("unbound credentials of a new user ID kept: %+v", s)
	}
	if base, token := client.Endpoint(); base != srv.URL || token != "t2" || accounts.GetActiveUserID() != "u2" {
		t.Fatalf("client %q/%q, active %q after sign-in", base, token, accounts.GetActiveUserID())
	}

	if err := am.handleSuccessfulAuth(&api.User{UserId: "u1"}, srv.URL, "t1b"); err != nil {
		t.Fatalf("sign-in again: %v", err)
	}
	if s := fake.get("u1"); s.OlmId != "o1" {
		t.Fatalf("an existing account's credentials were deleted: %+v", s)
	}

	// The built-in server is trusted with unbound credentials anyway.
	fake.users["u3"] = secretstore.UserSecrets{OlmId: "o3", OlmSecret: "s3"}
	if sm.DeleteUnboundOlmCredentials("u3", config.DefaultHostname) {
		t.Fatal("unbound credentials deleted for the built-in server")
	}
}

// TestStaleSwitchCheckKeepsNewSession: a switch whose user check answers
// after the user moved on to another account doesn't expire that account.
func TestStaleSwitchCheckKeepsNewSession(t *testing.T) {
	useFakeSecrets(t, map[string]secretstore.UserSecrets{
		"u1": {SessionToken: "t1"},
		"u2": {SessionToken: "t2"},
	})
	userAsked := make(chan struct{}, 1)
	release := make(chan struct{})
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1", "/api/v1/":
			jsonOK(w, map[string]any{})
		case "/api/v1/user":
			userAsked <- struct{}{}
			<-release
			jsonOK(w, map[string]any{"userId": "someone-else"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1", "/api/v1/":
			jsonOK(w, map[string]any{})
		case "/api/v1/user":
			jsonOK(w, map[string]any{"userId": "u2"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srvB.Close()

	accounts := &config.AccountManager{Accounts: map[string]config.Account{
		"u1": {UserID: "u1", Hostname: srvA.URL},
		"u2": {UserID: "u2", Hostname: srvB.URL},
	}}
	am := NewAuthManager(api.NewAPIClient(srvB.URL, "t2"), &config.ConfigManager{}, accounts, secrets.NewSecretManager())

	done := make(chan error, 1)
	go func() { done <- am.SwitchAccount("u1") }()
	select {
	case <-userAsked:
	case <-time.After(10 * time.Second):
		t.Fatal("u1's user was never fetched")
	}
	if err := am.SwitchAccount("u2"); err != nil {
		t.Fatalf("switch to u2: %v", err)
	}
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, ErrUserMismatch) {
			t.Fatalf("stale switch returned %v, want ErrUserMismatch", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stale switch never finished")
	}
	if am.SessionExpired() || am.ErrorMessage() != nil {
		t.Fatal("u1's mismatched answer expired u2's session")
	}

	// The same answer for the current account does expire it.
	am.MarkSessionExpiredForAccount("u1", srvB.URL, "t2")
	if am.SessionExpired() {
		t.Fatal("expired although u1 is not the active account")
	}
	base, token := am.APIClient().Endpoint()
	am.MarkSessionExpiredForAccount("u2", base, token)
	if !am.SessionExpired() {
		t.Fatal("the current account's refused session didn't expire")
	}
}
