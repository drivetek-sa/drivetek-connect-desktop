package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

// APIError represents an error from the API client
type APIError struct {
	Type    ErrorType
	Status  int
	Message string
	Err     error
}

type ErrorType int

const (
	ErrorTypeInvalidURL ErrorType = iota
	ErrorTypeInvalidResponse
	ErrorTypeHTTPError
	ErrorTypeNetworkError
	ErrorTypeDecodingError
)

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	switch e.Type {
	case ErrorTypeInvalidURL:
		return "Invalid URL"
	case ErrorTypeInvalidResponse:
		return "Invalid response from server"
	case ErrorTypeHTTPError:
		if e.Status != 0 {
			return fmt.Sprintf("HTTP error %d", e.Status)
		}
		return "HTTP error"
	case ErrorTypeNetworkError:
		if e.Err != nil {
			return e.Err.Error()
		}
		return "Network error"
	case ErrorTypeDecodingError:
		if e.Err != nil {
			return fmt.Sprintf("Failed to decode response: %v", e.Err)
		}
		return "Failed to decode response"
	default:
		return "Unknown error"
	}
}

func (e *APIError) Unwrap() error {
	return e.Err
}

// RequiresReauthentication reports whether the session is no longer accepted
// and logging in again would fix it: a 401, or the 403 an org's access policy
// sends once its maximum session length has passed. Other policy failures
// (two-factor required, password expired) need more than a new login, so they
// don't count. The server sends no code for the policy case, only this message.
func (e *APIError) RequiresReauthentication() bool {
	if e == nil || e.Type != ErrorTypeHTTPError {
		return false
	}
	if e.Status == 401 {
		return true
	}
	return e.Status == 403 &&
		(strings.HasPrefix(e.Message, "Your session has expired") || strings.HasPrefix(e.Message, "Your session is invalid"))
}

// maxResponseBytes caps how much of a response body is read. The largest
// legitimate answers (a page of site or launcher resources, the user's org
// list) are well under 1 MiB; the cap only stops a server from exhausting the
// UI's memory.
const maxResponseBytes = 4 << 20

// endpoint is the server and the session token sent to it. It is never
// changed in place: the client swaps in a new one, so a request always pairs a
// token with the server it belongs to.
type endpoint struct {
	baseURL      string
	sessionToken string
}

// APIClient handles HTTP requests to the server's API
type APIClient struct {
	ep                atomic.Pointer[endpoint]
	sessionCookieName string
	csrfToken         string
	client            *http.Client
	onUnauthorized    func(baseURL, sessionToken string)

	// launcherNoTypeFilter holds servers whose launcher rejected the
	// `resourceType` filter, so it isn't sent to them again.
	launcherMu           sync.Mutex
	launcherNoTypeFilter map[string]bool
}

// NewAPIClient creates a new API client instance
func NewAPIClient(baseURL string, sessionToken string) *APIClient {
	client := &http.Client{
		Timeout: 30 * time.Second,
		// The JSON API never redirects. Following one would resend the
		// session cookie (Go keeps it on a same-host https -> http
		// redirect), so a 3xx comes back as is and makeRequestTo fails it.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	apiClient := &APIClient{
		sessionCookieName: "p_session_token",
		csrfToken:         "x-csrf-protection",
		client:            client,
	}
	apiClient.SetEndpoint(baseURL, sessionToken)

	logger.Info("APIClient initialized with baseURL: %s", apiClient.CurrentBaseURL())
	return apiClient
}

// SetSessionCookieName overrides the cookie name the session token is sent and
// read under. An empty name keeps the default. Call it before the client is
// shared.
func (c *APIClient) SetSessionCookieName(name string) {
	if name = strings.TrimSpace(name); name != "" {
		c.sessionCookieName = name
	}
}

// SetEndpoint points the client at a server and the session token for it, both
// at once, so no request sees the new server with the old token or the reverse.
func (c *APIClient) SetEndpoint(baseURL, sessionToken string) {
	normalized := normalizeBaseURL(baseURL)
	if IsInsecureServerURL(normalized) {
		logger.Warn("API: %s uses plain http://, so the session and the tunnel's secret travel unencrypted. Sign in again with an https:// address.", normalized)
	}
	c.ep.Store(&endpoint{baseURL: normalized, sessionToken: sessionToken})
}

// Endpoint returns the current server and session token, read together.
func (c *APIClient) Endpoint() (baseURL, sessionToken string) {
	ep := c.endpoint()
	return ep.baseURL, ep.sessionToken
}

// UpdateSessionToken replaces the session token and keeps the server.
func (c *APIClient) UpdateSessionToken(token string) {
	for {
		old := c.ep.Load()
		next := &endpoint{baseURL: old.baseURL, sessionToken: token}
		if c.ep.CompareAndSwap(old, next) {
			return
		}
	}
}

// CurrentBaseURL returns the current base URL
func (c *APIClient) CurrentBaseURL() string {
	return c.endpoint().baseURL
}

func (c *APIClient) endpoint() *endpoint {
	return c.ep.Load()
}

// SetOnUnauthorized sets the callback invoked when a request sent with a session
// token returns 401. It gets the server and token the request used, so the
// receiver can check, under its own lock, that they are still the current
// ones before expiring the session.
func (c *APIClient) SetOnUnauthorized(fn func(baseURL, sessionToken string)) {
	c.onUnauthorized = fn
}

// normalizeBaseURL normalizes a base URL string
func normalizeBaseURL(urlStr string) string {
	normalized := strings.TrimSpace(urlStr)

	// If empty, use Drivetek's server
	if normalized == "" {
		return config.DefaultHostname
	}

	// Add https:// if no scheme
	if !hasHTTPScheme(normalized) {
		normalized = "https://" + normalized
	}

	// Remove trailing slashes
	normalized = strings.TrimRight(normalized, "/")

	return normalized
}

// hasHTTPScheme reports whether u starts with http:// or https://, in any case.
func hasHTTPScheme(u string) bool {
	l := strings.ToLower(u)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// ErrInsecureServerURL is returned by ValidateServerURL for a plain http://
// server that isn't on this computer.
var ErrInsecureServerURL = errors.New("Use an https:// address. With http://, your sign-in and the tunnel's secret would travel unencrypted.")

// ValidateServerURL checks a server address before signing in to it: it must
// be https://, or http:// to this computer (localhost, 127.0.0.0/8, ::1),
// where nothing crosses the network. An address without a scheme counts as
// https://.
//
// The host must be plain ASCII: an internationalized name has to be entered
// in its punycode form (xn--…). Unicode hosts can look like another server
// (p.aloqaİli.xyz) while connecting to a different domain, so they are refused
// rather than converted. User info (user@host), a query and a fragment are
// refused too.
func ValidateServerURL(serverURL string) error {
	trimmed := strings.TrimSpace(serverURL)
	if strings.Contains(trimmed, "://") && !hasHTTPScheme(trimmed) {
		return errInvalidServerURL
	}
	u, err := url.Parse(normalizeBaseURL(trimmed))
	if err != nil || u.Hostname() == "" {
		return errInvalidServerURL
	}
	if !isASCII(u.Hostname()) {
		return ErrNonASCIIServerURL
	}
	if u.User != nil || !config.IsServerAddress(trimmed) {
		return errInvalidServerURL
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
		return ErrInsecureServerURL
	default:
		return errInvalidServerURL
	}
}

var errInvalidServerURL = errors.New("Enter a valid server address, such as https://connect.example.com.")

// ErrNonASCIIServerURL is returned by ValidateServerURL for a host with
// non-ASCII characters.
var ErrNonASCIIServerURL = errors.New("Enter the server's address in plain ASCII letters. For a name with other characters, use its punycode form (xn--…).")

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// IsInsecureServerURL reports whether serverURL is plain http:// to a host
// other than this computer.
func IsInsecureServerURL(serverURL string) bool {
	return errors.Is(ValidateServerURL(serverURL), ErrInsecureServerURL)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// apiURL constructs the full API URL for a given path on baseURL
func apiURL(baseURL, path string) (string, error) {
	// Ensure path starts with /
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	// Add /api/v1 prefix
	apiPath := "/api/v1" + path

	// Construct full URL
	fullURL := baseURL + apiPath

	// Validate URL
	_, err := url.Parse(fullURL)
	if err != nil {
		logger.Error("Error: Invalid URL constructed: %s (baseURL: %s, path: %s)", fullURL, baseURL, path)
		return "", &APIError{Type: ErrorTypeInvalidURL}
	}

	return fullURL, nil
}

// devicePollPath is where a device sign-in code is polled; the code follows.
const devicePollPath = "/auth/device-web-auth/poll/"

// redactPath returns an API path fit for logs: the device code in a poll
// path is replaced, as anyone holding it before approval can take the session.
func redactPath(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if strings.HasPrefix(path, devicePollPath) {
		return devicePollPath + "<code>"
	}
	return path
}

// makeRequest makes an HTTP request to the current endpoint and returns the
// response data and status
func (c *APIClient) makeRequest(method, path string, body []byte) ([]byte, *http.Response, error) {
	return c.makeRequestTo(c.endpoint(), method, path, body)
}

// makeRequestTo makes an HTTP request to ep, which the caller read once, so
// the server and the token always come from the same endpoint.
func (c *APIClient) makeRequestTo(ep *endpoint, method, path string, body []byte) ([]byte, *http.Response, error) {
	return c.makeRequestCtx(context.Background(), ep, method, path, body)
}

// makeRequestCtx is makeRequestTo with a context that cancels the request.
func (c *APIClient) makeRequestCtx(ctx context.Context, ep *endpoint, method, path string, body []byte) ([]byte, *http.Response, error) {
	fullURL, err := apiURL(ep.baseURL, path)
	if err != nil {
		return nil, nil, err
	}
	// What logs may show of the URL: the device code in a poll path is a
	// sign-in secret until it is approved.
	logURL := ep.baseURL + "/api/v1" + redactPath(path)

	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, nil, &APIError{Type: ErrorTypeInvalidURL, Err: err}
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", version.UserAgent())
	req.Header.Set("X-CSRF-Token", c.csrfToken)

	// Add session cookie if available
	if ep.sessionToken != "" {
		req.Header.Set("Cookie", fmt.Sprintf("%s=%s", c.sessionCookieName, ep.sessionToken))
	}

	logger.Debug("Making request to: %s", logURL)

	resp, err := c.client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, nil, ctxErr
		}
		// Handle network errors with more specific messages. A *url.Error
		// prints the full URL, whose path can hold a sign-in secret (the
		// device code), so only its cause is shown, with logURL.
		if urlErr, ok := err.(*url.Error); ok {
			if urlErr.Timeout() {
				msg := fmt.Sprintf("Connection to %s timed out. Please check your network connection.", ep.baseURL)
				logger.Error("%s (%s %s)", msg, method, logURL)
				return nil, nil, &APIError{Type: ErrorTypeHTTPError, Message: msg, Err: err}
			}
			if urlErr.Temporary() {
				msg := fmt.Sprintf("Temporary network error connecting to %s: %v", ep.baseURL, urlErr.Err)
				logger.Error("%s (%s %s)", msg, method, logURL)
				return nil, nil, &APIError{Type: ErrorTypeNetworkError, Message: msg, Err: err}
			}
			msg := fmt.Sprintf("Network error connecting to %s: %v", ep.baseURL, urlErr.Err)
			logger.Error("%s (%s %s)", msg, method, logURL)
			return nil, nil, &APIError{Type: ErrorTypeNetworkError, Message: msg, Err: err}
		}

		// Generic network error
		logger.Error("Network error (%s %s): %v", method, logURL, err)
		return nil, nil, &APIError{Type: ErrorTypeNetworkError, Err: err}
	}
	defer resp.Body.Close()

	// Read response body, up to the cap
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		logger.Error("Error reading response body: %v", err)
		return nil, resp, &APIError{Type: ErrorTypeInvalidResponse, Err: err}
	}
	if len(data) > maxResponseBytes {
		logger.Error("Response from %s is larger than %d bytes, discarding it", logURL, maxResponseBytes)
		return nil, resp, &APIError{Type: ErrorTypeInvalidResponse, Message: "The server's response is too large"}
	}

	// Redirects aren't followed (see NewAPIClient), and the API has none.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		logger.Warn("API: %s answered %d, a redirect; not following it", logURL, resp.StatusCode)
		msg := "The server redirected the request to another address. Check the server address, and that it starts with https://."
		if httpsAddr, ok := httpsUpgradeRedirect(ep.baseURL, resp.Header.Get("Location")); ok {
			msg = fmt.Sprintf("This account's server address starts with http://, and the server now only answers at https://. Remove the account and add it again as %s.", httpsAddr)
		}
		return nil, resp, &APIError{
			Type:    ErrorTypeHTTPError,
			Status:  resp.StatusCode,
			Message: msg,
		}
	}

	// Notify when an authenticated request gets 401 so session-expired state can be set.
	// 403 means the token is accepted but this action is forbidden — leave the session alone.
	// A 401 for a token the client has since replaced says nothing about the current session;
	// the receiver checks that again under its own lock, as the client may switch meanwhile.
	if resp.StatusCode == 401 && ep.sessionToken != "" && c.onUnauthorized != nil && c.endpoint() == ep {
		c.onUnauthorized(ep.baseURL, ep.sessionToken)
	}

	return data, resp, nil
}

// httpsUpgradeRedirect reports whether a redirect to location, answered for
// a request to baseURL, moves a plain http:// server to https:// on the same
// host, and returns the https:// address to use instead.
func httpsUpgradeRedirect(baseURL, location string) (string, bool) {
	base, err := url.Parse(baseURL)
	if err != nil || !strings.EqualFold(base.Scheme, "http") || location == "" {
		return "", false
	}
	loc, err := base.Parse(location)
	if err != nil || !strings.EqualFold(loc.Scheme, "https") || !strings.EqualFold(loc.Hostname(), base.Hostname()) {
		return "", false
	}
	return (&url.URL{Scheme: "https", Host: loc.Host}).String(), true
}

// parseResponse parses the API response and returns the data
func (c *APIClient) parseResponse(data []byte, resp *http.Response, result interface{}) error {
	// Check HTTP status first
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Try to parse error message from response
		var errorResponse APIResponse[EmptyResponse]
		if err := json.Unmarshal(data, &errorResponse); err == nil {
			message := errorResponse.Message
			if message == "" {
				message = getDefaultHTTPErrorMessage(resp.StatusCode)
			}
			return &APIError{
				Type:    ErrorTypeHTTPError,
				Status:  resp.StatusCode,
				Message: message,
			}
		}

		// Fallback to default error message
		return &APIError{
			Type:    ErrorTypeHTTPError,
			Status:  resp.StatusCode,
			Message: getDefaultHTTPErrorMessage(resp.StatusCode),
		}
	}

	// Handle empty responses
	if len(data) == 0 || (len(data) == 2 && string(data) == "{}") {
		// Check if result is EmptyResponse
		if emptyResp, ok := result.(*EmptyResponse); ok {
			*emptyResp = EmptyResponse{}
			return nil
		}
		return &APIError{Type: ErrorTypeInvalidResponse, Message: "Empty response"}
	}

	// Parse API response wrapper
	var apiResponse APIResponse[json.RawMessage]
	if err := json.Unmarshal(data, &apiResponse); err != nil {
		logger.Error("Error parsing API response: %v", err)
		return &APIError{Type: ErrorTypeDecodingError, Err: err}
	}

	// Check API-level success/error flags
	if apiResponse.Success != nil && !*apiResponse.Success {
		message := apiResponse.Message
		if message == "" {
			message = "Request failed"
		}
		status := apiResponse.Status
		if status == 0 {
			status = resp.StatusCode
		}
		return &APIError{
			Type:    ErrorTypeHTTPError,
			Status:  status,
			Message: message,
		}
	}

	if apiResponse.Error != nil && *apiResponse.Error {
		message := apiResponse.Message
		if message == "" {
			message = "Request failed"
		}
		status := apiResponse.Status
		if status == 0 {
			status = resp.StatusCode
		}
		return &APIError{
			Type:    ErrorTypeHTTPError,
			Status:  status,
			Message: message,
		}
	}

	// Extract data from response
	if len(apiResponse.Data) > 0 {
		if err := json.Unmarshal(apiResponse.Data, result); err != nil {
			logger.Error("Error decoding response data: %v", err)
			return &APIError{Type: ErrorTypeDecodingError, Err: err}
		}
	} else {
		// If data is nil but response was successful, try to return EmptyResponse
		if emptyResp, ok := result.(*EmptyResponse); ok {
			*emptyResp = EmptyResponse{}
			return nil
		}
		return &APIError{Type: ErrorTypeInvalidResponse, Message: "No data in response"}
	}

	return nil
}

// getDefaultHTTPErrorMessage returns a default error message for HTTP status codes
func getDefaultHTTPErrorMessage(statusCode int) string {
	switch statusCode {
	case 401, 403:
		return "Unauthorized"
	case 404:
		return "Not found"
	case 429:
		return "Rate limit exceeded"
	case 500:
		return "Internal server error"
	default:
		return fmt.Sprintf("HTTP error %d", statusCode)
	}
}

// extractCookie extracts a cookie value from HTTP response headers
func extractCookie(resp *http.Response, name string) string {
	// Check Set-Cookie headers
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			return cookie.Value
		}
	}

	// Also check Set-Cookie header directly (for cases where cookies aren't parsed)
	setCookie := resp.Header.Get("Set-Cookie")
	if setCookie != "" {
		// Parse cookie string (format: "name=value; Path=/; ...")
		parts := strings.Split(setCookie, ";")
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, name+"=") {
				value := strings.TrimPrefix(part, name+"=")
				return value
			}
		}
	}

	// Check for multiple Set-Cookie headers
	for key, values := range resp.Header {
		if strings.ToLower(key) == "set-cookie" {
			for _, value := range values {
				parts := strings.Split(value, ";")
				for _, part := range parts {
					part = strings.TrimSpace(part)
					if strings.HasPrefix(part, name+"=") {
						cookieValue := strings.TrimPrefix(part, name+"=")
						return cookieValue
					}
				}
			}
		}
	}

	return ""
}
