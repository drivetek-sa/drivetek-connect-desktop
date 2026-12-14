package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestValidateServerURL(t *testing.T) {
	for _, tc := range []struct {
		url      string
		ok       bool
		insecure bool
	}{
		{"https://connect.example.com", true, false},
		{"connect.example.com", true, false},
		{"HTTPS://Connect.Example.com/", true, false},
		{"http://connect.example.com", false, true},
		{"HTTP://connect.example.com", false, true},
		{"http://10.0.0.5:3000", false, true},
		{"http://localhost:3000", true, false},
		{"http://LOCALHOST", true, false},
		{"http://127.0.0.1:8080", true, false},
		{"http://127.9.9.9", true, false},
		{"http://[::1]:3000", true, false},
		{"http://localhost.example.com", false, true},
		{"ftp://connect.example.com", false, false},
		{"https://", false, false},
	} {
		err := ValidateServerURL(tc.url)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateServerURL(%q) = %v, want ok=%v", tc.url, err, tc.ok)
		}
		if got := IsInsecureServerURL(tc.url); got != tc.insecure {
			t.Errorf("IsInsecureServerURL(%q) = %v, want %v", tc.url, got, tc.insecure)
		}
	}
}

func TestNormalizeBaseURLSchemeCase(t *testing.T) {
	if got := normalizeBaseURL("HTTPS://example.com/"); got != "HTTPS://example.com" {
		t.Errorf("normalizeBaseURL kept no scheme: %q", got)
	}
	if got := normalizeBaseURL("example.com"); got != "https://example.com" {
		t.Errorf("normalizeBaseURL(example.com) = %q", got)
	}
}

// userServer answers GET /api/v1/user, failing the test when the session
// cookie is not token.
func userServer(t *testing.T, token string, mismatches *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("p_session_token")
		if err != nil || c.Value != token {
			mismatches.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":{"userId":%q,"email":"x@example.com"},"success":true}`, token)
	}))
}

func TestEndpointNeverPairsTokenWithOtherServer(t *testing.T) {
	var mismatches atomic.Int32
	a := userServer(t, "token-a", &mismatches)
	defer a.Close()
	b := userServer(t, "token-b", &mismatches)
	defer b.Close()

	c := NewAPIClient(a.URL, "token-a")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				c.SetEndpoint(b.URL, "token-b")
			} else {
				c.SetEndpoint(a.URL, "token-a")
			}
		}
	}()
	for i := 0; i < 200; i++ {
		if _, err := c.GetUser(); err != nil {
			t.Fatalf("GetUser: %v", err)
		}
	}
	close(stop)
	wg.Wait()
	if n := mismatches.Load(); n != 0 {
		t.Fatalf("%d requests sent a session token to the wrong server", n)
	}
}

func TestUpdateSessionTokenKeepsServer(t *testing.T) {
	c := NewAPIClient("https://a.example.com", "old")
	c.UpdateSessionToken("new")
	base, token := c.Endpoint()
	if base != "https://a.example.com" || token != "new" {
		t.Fatalf("Endpoint() = %q, %q", base, token)
	}
}

func TestStaleUnauthorizedIgnored(t *testing.T) {
	// A 401 for a session the client no longer uses must not expire the
	// current one.
	var client atomic.Pointer[APIClient]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client.Load().SetEndpoint("https://b.example.com", "token-b")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := NewAPIClient(srv.URL, "token-a")
	client.Store(c)
	var called atomic.Bool
	c.SetOnUnauthorized(func(string, string) { called.Store(true) })
	_, _ = c.GetUser()
	if called.Load() {
		t.Fatal("onUnauthorized ran for a replaced session")
	}
}

func TestUnauthorizedPassesEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := NewAPIClient(srv.URL, "token-a")
	var gotBase, gotToken string
	c.SetOnUnauthorized(func(base, token string) { gotBase, gotToken = base, token })
	_, _ = c.GetUser()
	if gotBase != srv.URL || gotToken != "token-a" {
		t.Fatalf("onUnauthorized got %q, %q", gotBase, gotToken)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	// A same-host redirect would carry the session cookie along (to http://
	// here); the client must stop at the 3xx and report it.
	var followed atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, srv.URL+"/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	c := NewAPIClient(srv.URL, "token-a")
	_, err := c.GetUser()
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusFound {
		t.Fatalf("GetUser after a redirect = %v, want a 302 APIError", err)
	}
	if followed.Load() {
		t.Fatal("the redirect was followed")
	}
	if ok, _ := c.CheckHealth(); !ok {
		t.Error("a redirecting server counted as down")
	}
}

func TestValidateServerURLLookalikes(t *testing.T) {
	for _, u := range []string{
		"https://p.aloqaİli.xyz",
		"https://p.аloqaili.xyz",
		"p.aloqaİli.xyz",
	} {
		if err := ValidateServerURL(u); !errors.Is(err, ErrNonASCIIServerURL) {
			t.Errorf("ValidateServerURL(%q) = %v, want ErrNonASCIIServerURL", u, err)
		}
	}
	for _, u := range []string{
		"https://p.aloqaili.xyz@evil.example.com",
		"https://user:pass@vpn.example.com",
		"https://vpn.example.com/?a=1",
		"https://vpn.example.com/#x",
		"https://vpn..example.com",
	} {
		if err := ValidateServerURL(u); err == nil {
			t.Errorf("ValidateServerURL(%q) = nil, want an error", u)
		}
	}
	for _, u := range []string{
		"https://xn--mnchen-3ya.example",
		"https://vpn.example.com.",
		"https://vpn.example.com:8443/base",
	} {
		if err := ValidateServerURL(u); err != nil {
			t.Errorf("ValidateServerURL(%q) = %v, want ok", u, err)
		}
	}
}

func TestDeviceCode(t *testing.T) {
	for _, code := range []string{"ABCD-EF23", "abcd1234", "WXYZ"} {
		if !ValidDeviceCode(code) {
			t.Errorf("ValidDeviceCode(%q) = false", code)
		}
	}
	for _, code := range []string{"", "ABC", "AB\x00CD", "ABCD/../x", "ABCD?x=1", "ABCD&user=x", "ABCD EF", "ÄBCD-1234", strings.Repeat("A", 33)} {
		if ValidDeviceCode(code) {
			t.Errorf("ValidDeviceCode(%q) = true", code)
		}
	}
	if got := redactPath("/auth/device-web-auth/poll/ABCD-EF23"); strings.Contains(got, "ABCD") {
		t.Errorf("redactPath kept the code: %q", got)
	}
	if got := redactPath("/user"); got != "/user" {
		t.Errorf("redactPath(/user) = %q", got)
	}
}

func TestStartDeviceAuthRefusesBadCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"code":"AB\u0000CD/x","expiresInSeconds":300},"success":true}`)
	}))
	defer srv.Close()
	c := NewAPIClient(srv.URL, "")
	if _, err := c.StartDeviceAuth(context.Background(), "app", nil); err == nil {
		t.Fatal("StartDeviceAuth accepted a code with a NUL and a slash")
	}
}

func TestStartDeviceAuthCanceled(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)
	c := NewAPIClient(srv.URL, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.StartDeviceAuth(ctx, "app", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("StartDeviceAuth with a canceled context = %v, want context.Canceled", err)
	}
}

func TestResponseSizeCap(t *testing.T) {
	var size atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pad := strings.Repeat("x", int(size.Load()))
		fmt.Fprintf(w, `{"data":{"userId":"u","email":%q},"success":true}`, pad)
	}))
	defer srv.Close()
	c := NewAPIClient(srv.URL, "t")

	size.Store(1 << 20)
	if _, err := c.GetUser(); err != nil {
		t.Fatalf("1 MiB response refused: %v", err)
	}

	size.Store(maxResponseBytes + 1)
	_, err := c.GetUser()
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Type != ErrorTypeInvalidResponse {
		t.Fatalf("oversized response: err = %v, want ErrorTypeInvalidResponse", err)
	}
}

// A plain-http account whose server moved to https is told to add the
// account again with https://.
func TestHTTPSUpgradeRedirect(t *testing.T) {
	for _, c := range []struct {
		base, location, want string
		ok                   bool
	}{
		{"http://connect.example.com", "https://connect.example.com/api/v1/user", "https://connect.example.com", true},
		{"http://connect.example.com:8080", "https://connect.example.com:8443/x", "https://connect.example.com:8443", true},
		{"http://connect.example.com", "https://evil.example.com/", "", false},
		{"https://connect.example.com", "https://connect.example.com/x", "", false},
		{"http://connect.example.com", "/login", "", false},
		{"http://connect.example.com", "", "", false},
	} {
		got, ok := httpsUpgradeRedirect(c.base, c.location)
		if got != c.want || ok != c.ok {
			t.Errorf("httpsUpgradeRedirect(%q, %q) = %q, %v; want %q, %v", c.base, c.location, got, ok, c.want, c.ok)
		}
	}
}
