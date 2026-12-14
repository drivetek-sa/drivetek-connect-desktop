package websocket

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/fosrl/newt/logger"
	"github.com/fosrl/newt/util"
	"github.com/gorilla/websocket"
)

// writeDeadline bounds how long a websocket write may block before it is
// treated as a failure. Without this, a write to a TCP connection whose
// underlying network interface has disappeared (e.g. laptop sleep/resume,
// Wi-Fi roam) can sit buffered in the kernel for minutes without erroring,
// which prevents the ping monitor from ever detecting the dead connection
// and reconnecting.
const writeDeadline = 10 * time.Second

// Drivetek: size limits on what the server sends, so a malicious or
// compromised server can't exhaust the privileged process's memory.
const (
	// maxMessageSize bounds one websocket message, both as read off the wire
	// (SetReadLimit) and after gunzipping a binary frame. The largest
	// legitimate message is olm/dns/blocklist: up to three domain lists, each
	// zlib-compressed and base64-encoded inside the JSON. A list of a million
	// domains comes to about 9 MiB that way, and connect and sync messages
	// for a big org can pass 4 MiB, so 32 MiB leaves room for them while
	// bounding a single frame or a gzip bomb.
	maxMessageSize = 32 << 20
	// maxFullSetDataSize bounds the "data" of olm/wg/connect and olm/sync,
	// which carry the org's whole site set. checkJSONShape caps a message at
	// maxJSONValues values; real values average well under 32 bytes of JSON
	// (a 5,000-site org with ten aliases a site is about 5.5 MiB for some
	// 250,000 values), so anything within that cap fits in 16 MiB, and the
	// cap keeps the copies a message makes on its way to a handler smaller.
	maxFullSetDataSize = 16 << 20
	// defaultMaxDataSize bounds the "data" field of every other message type
	// (see maxDataSize).
	defaultMaxDataSize = 4 << 20
	// maxTokenResponseSize bounds the get-token response (a token, the exit
	// node list and a version) and the error body logged when it fails.
	maxTokenResponseSize = 1 << 20
)

// AuthError represents an authentication/authorization error (401/403)
type AuthError struct {
	StatusCode int
	Message    string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("authentication error (status %d): %s", e.StatusCode, e.Message)
}

// IsAuthError checks if an error is an authentication error
func IsAuthError(err error) bool {
	_, ok := err.(*AuthError)
	return ok
}

type TokenResponse struct {
	Data struct {
		Token         string     `json:"token"`
		ExitNodes     []ExitNode `json:"exitNodes"`
		ServerVersion string     `json:"serverVersion"`
	} `json:"data"`
	Success bool   `json:"success"`
	Message string `json:"message"`
}

type ExitNode struct {
	Endpoint  string `json:"endpoint"`
	RelayPort uint16 `json:"relayPort"`
	PublicKey string `json:"publicKey"`
	SiteIds   []int  `json:"siteIds"`
}

// WSMessage is a message received from the server.
//
// Drivetek: Data stays raw JSON that each handler decodes into its own type.
// Upstream decoded it into interface{} first, which costs about 40 bytes of
// heap per byte of input (a 32 MiB message took about 1.3 GiB), and every
// handler then re-marshaled it to decode it again.
type WSMessage struct {
	Type          string          `json:"type"`
	Data          json.RawMessage `json:"data"`
	ConfigVersion int             `json:"configVersion,omitempty"`
}

// outgoingMessage is a message sent to the server (Drivetek: WSMessage now
// carries raw JSON, which senders don't have).
type outgoingMessage struct {
	Type          string      `json:"type"`
	Data          interface{} `json:"data"`
	ConfigVersion int         `json:"configVersion,omitempty"`
}

// maxDataSize returns the largest "data" field accepted for a message type
// (Drivetek). The blocklist (compressed domain lists) may use the whole
// maxMessageSize. The messages that carry the org's whole site and peer set
// (olm/wg/connect, olm/sync) get maxFullSetDataSize: a big org can push
// those past 4 MiB, and a dropped connect would leave the client never
// connecting. Every other message carries one site, peer or exit node and
// stays under defaultMaxDataSize. checkJSONShape then bounds what any of
// them decodes to.
func maxDataSize(messageType string) int {
	switch messageType {
	case "olm/dns/blocklist":
		return maxMessageSize
	case "olm/wg/connect", "olm/sync":
		return maxFullSetDataSize
	}
	return defaultMaxDataSize
}

// normalizeData gives a message with no "data" key the JSON null that
// upstream's interface{} decode produced (Drivetek). An empty RawMessage
// makes json.Unmarshal fail ("unexpected end of JSON input"), so handlers
// such as olm/error and olm/terminate would ignore a data-less message.
func normalizeData(msg *WSMessage) {
	if len(msg.Data) == 0 {
		msg.Data = json.RawMessage("null")
	}
}

// this is not json anymore
type Config struct {
	ID            string
	Secret        string
	Endpoint      string
	TlsClientCert string // legacy PKCS12 file path
	UserToken     string // optional user token for websocket authentication
	OrgID         string // optional organization ID for websocket authentication
}

type Client struct {
	config            *Config
	conn              *websocket.Conn
	connMux           sync.Mutex // protects conn: reads, writes, and the reconnect compare-and-clear
	baseURL           string
	handlers          map[string]MessageHandler
	done              chan struct{}
	handlersMux       sync.RWMutex
	reconnectInterval time.Duration
	isConnected       bool
	isDisconnected    bool // Flag to track if client is intentionally disconnected
	reconnectMux      sync.RWMutex
	pingInterval      time.Duration
	pongWait          time.Duration // read deadline window; if no pong/message arrives within it, the connection is considered dead
	onConnect         func() error
	onTokenUpdate     func(token string, exitNodes []ExitNode)
	onAuthError       func(statusCode int, message string) // Callback for auth errors
	onMessageRejected func(messageType, reason string)     // Drivetek: a connect or sync dropped by the limits, see OnMessageRejected
	onDialTargets     func(ips []string)                   // Callback with the server IPs about to be dialed, see dialContext
	publicDNS         func() []string                      // Provides the DNS servers used to resolve the server host, see dialContext
	writeMux          sync.Mutex
	clientType        string // Type of client (e.g., "newt", "olm")
	tlsConfig         TLSConfig
	configNeedsSave   bool // Flag to track if config needs to be saved
	configVersion     int  // Latest config version received from server
	configVersionMux  sync.RWMutex
	token             string                // Cached authentication token
	exitNodes         []ExitNode            // Cached exit nodes from token response
	serverVersion     string                // Server version from the last token response
	tokenMux          sync.RWMutex          // Protects token, exitNodes and serverVersion
	forceNewToken     bool                  // Flag to force fetching a new token on next connection
	processingMessage bool                  // Flag to track if a message is currently being processed
	processingMux     sync.RWMutex          // Protects processingMessage
	processingWg      sync.WaitGroup        // WaitGroup to wait for message processing to complete
	getPingData       func() map[string]any // Callback to get additional ping data
	pingStarted       bool                  // Flag to track if ping monitor has been started
	pingStartedMux    sync.Mutex            // Protects pingStarted
	pingDone          chan struct{}         // Channel to stop the ping monitor independently

	// Drivetek: see WaitHandlers. handlerMu guards handlersStopped and
	// every handlerWg.Add, so no handler starts once WaitHandlers has.
	handlerMu       sync.Mutex
	handlersStopped bool
	handlerWg       sync.WaitGroup
}

type ClientOption func(*Client)

type MessageHandler func(message WSMessage)

// TLSConfig holds TLS configuration options
type TLSConfig struct {
	// New separate certificate support
	ClientCertFile string
	ClientKeyFile  string
	CAFiles        []string

	// Existing PKCS12 support (deprecated)
	PKCS12File string
}

// WithBaseURL sets the base URL for the client
func WithBaseURL(url string) ClientOption {
	return func(c *Client) {
		c.baseURL = url
	}
}

// WithTLSConfig sets the TLS configuration for the client
func WithTLSConfig(config TLSConfig) ClientOption {
	return func(c *Client) {
		c.tlsConfig = config
		// For backward compatibility, also set the legacy field
		if config.PKCS12File != "" {
			c.config.TlsClientCert = config.PKCS12File
		}
	}
}

// WithPingDataProvider sets a callback to provide additional data for ping messages
func WithPingDataProvider(fn func() map[string]any) ClientOption {
	return func(c *Client) {
		c.getPingData = fn
	}
}

// WithPublicDNSProvider sets a callback returning the DNS servers ("ip:port")
// used to resolve the server host when dialing (see dialContext). Called on
// every dial, so it may return a value that changes over time. If unset, or
// if every server fails, the platform resolver is used.
func WithPublicDNSProvider(fn func() []string) ClientOption {
	return func(c *Client) {
		c.publicDNS = fn
	}
}

func (c *Client) OnConnect(callback func() error) {
	c.onConnect = callback
}

func (c *Client) OnTokenUpdate(callback func(token string, exitNodes []ExitNode)) {
	c.onTokenUpdate = callback
}

func (c *Client) OnAuthError(callback func(statusCode int, message string)) {
	c.onAuthError = callback
}

// OnMessageRejected sets a callback invoked, on the read pump, when an
// olm/wg/connect or olm/sync message is dropped for exceeding the size or
// shape limits (Drivetek). Without the connect message the client never
// registers, and without a sync it keeps stale sites, so the caller can
// report why instead of leaving only a log line. reason is
// human-readable.
func (c *Client) OnMessageRejected(callback func(messageType, reason string)) {
	c.onMessageRejected = callback
}

// rejectMessage logs a dropped message and reports a dropped connect or
// sync through onMessageRejected (Drivetek).
func (c *Client) rejectMessage(messageType, reason string) {
	logger.Error("websocket: dropping %s message: %s", messageType, reason)
	switch messageType {
	case "olm/wg/connect", "olm/sync":
		if c.onMessageRejected != nil {
			c.onMessageRejected(messageType, reason)
		}
	}
}

// OnDialTargets sets a callback invoked synchronously with every IP address
// the server host resolved to, immediately before each dial (token fetch and
// websocket). The callback runs before any packet is sent to those addresses,
// so it can install routes for them - see dialContext.
func (c *Client) OnDialTargets(callback func(ips []string)) {
	c.onDialTargets = callback
}

// dialContext is the dial function for every connection to the server (token
// fetch and websocket, including through a proxy). It resolves the host
// itself rather than leaving it to net.Dialer, reports the resulting IPs via
// onDialTargets, and then dials only those IPs - so the caller knows exactly
// which addresses the connection can use and can keep them off the gateway
// (full-tunnel) default route before the first packet is sent. Each dial
// resolves again, so DNS changes are picked up on the next (re)connect; the
// address of a connection that is already established never changes.
func (c *Client) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}

	var publicDNS []string
	if c.publicDNS != nil {
		publicDNS = c.publicDNS()
	}
	ips, err := util.ResolveDomainAllUpstream(host, publicDNS)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve %s: %w", host, err)
	}

	if c.onDialTargets != nil {
		c.onDialTargets(ips)
	}

	dialer := net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// NewClient creates a new websocket client
func NewClient(ID, secret, userToken, orgId, endpoint string, pingInterval time.Duration, opts ...ClientOption) (*Client, error) {
	config := &Config{
		ID:        ID,
		Secret:    secret,
		Endpoint:  endpoint,
		UserToken: userToken,
		OrgID:     orgId,
	}

	// Read deadline window: must exceed pingInterval so a healthy connection
	// (which gets a pong/message at least every pingInterval) is never torn
	// down, but a dead/half-open one — including one where writes keep
	// "succeeding" because small pings fit in the kernel send buffer even
	// under total packet loss — is detected within ~2 ping cycles.
	pongWait := pingInterval * 2
	if pongWait < 20*time.Second {
		pongWait = 20 * time.Second
	}

	client := &Client{
		config:            config,
		baseURL:           endpoint, // default value
		handlers:          make(map[string]MessageHandler),
		done:              make(chan struct{}),
		reconnectInterval: 3 * time.Second,
		isConnected:       false,
		pingInterval:      pingInterval,
		pongWait:          pongWait,
		clientType:        "olm",
		pingDone:          make(chan struct{}),
	}

	// Apply options before loading config
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		opt(client)
	}

	return client, nil
}

func (c *Client) GetConfig() *Config {
	return c.config
}

// getConn returns the current connection, or nil if not connected.
func (c *Client) getConn() *websocket.Conn {
	c.connMux.Lock()
	defer c.connMux.Unlock()
	return c.conn
}

// setConn replaces the current connection.
func (c *Client) setConn(conn *websocket.Conn) {
	c.connMux.Lock()
	c.conn = conn
	c.connMux.Unlock()
}

// clearConnIfCurrent nils out c.conn only if it is still set to old, and
// reports whether it did so. Reconnects are triggered independently by the
// read pump (on a read error) and by sendPing (on a write error), and both
// can fire for the same dead connection at once.
func (c *Client) clearConnIfCurrent(old *websocket.Conn) bool {
	c.connMux.Lock()
	defer c.connMux.Unlock()
	if c.conn != old {
		return false
	}
	c.conn = nil
	return true
}

// Connect establishes the WebSocket connection
func (c *Client) Connect() error {
	if c.isDisconnected {
		c.isDisconnected = false
	}
	go c.connectWithRetry()
	return nil
}

// Close closes the WebSocket connection gracefully
func (c *Client) Close() error {
	if c == nil {
		return nil
	}

	// Signal shutdown to all goroutines first
	select {
	case <-c.done:
		// Already closed
		return nil
	default:
		close(c.done)
	}

	// Set connection status to false
	c.setConnected(false)

	// Close the WebSocket connection gracefully
	if conn := c.getConn(); conn != nil {
		// Send close message
		c.writeMux.Lock()
		conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		c.writeMux.Unlock()

		// Close the connection
		return conn.Close()
	}

	return nil
}

// beginHandler reports whether a message handler or the OnConnect or
// OnTokenUpdate callback may run, and counts it as running (Drivetek, see
// WaitHandlers). Each true must be followed by endHandler.
func (c *Client) beginHandler() bool {
	c.handlerMu.Lock()
	defer c.handlerMu.Unlock()
	if c.handlersStopped {
		return false
	}
	c.handlerWg.Add(1)
	return true
}

func (c *Client) endHandler() { c.handlerWg.Done() }

// WaitHandlers stops this client running message handlers and the
// OnConnect and OnTokenUpdate callbacks, and waits for any already running
// (Drivetek). Upstream's stop tore the tunnel down while a handler on the
// read goroutine (a connect, say) was still building it, so a stop right
// after a connect could panic on a field the teardown had set to nil, or
// leave behind state the handler created after the teardown. Call it after
// Close and before the teardown, never from a handler or those callbacks
// (it would wait for itself); a handler that needs the caller's lock must
// hand the work to its own goroutine. OnAuthError and OnMessageRejected are
// not waited for.
func (c *Client) WaitHandlers() {
	if c == nil {
		return
	}
	c.handlerMu.Lock()
	c.handlersStopped = true
	c.handlerMu.Unlock()
	c.handlerWg.Wait()
}

// RunHandler runs fn now, on the caller's goroutine, as if it were a message
// handler (Drivetek): it returns false without running fn once WaitHandlers
// has started, and WaitHandlers waits for it. For work a handler moved off
// the read goroutine that then changes tunnel state.
func (c *Client) RunHandler(fn func()) bool {
	if c == nil || !c.beginHandler() {
		return false
	}
	defer c.endHandler()
	fn()
	return true
}

// Disconnect cleanly closes the websocket connection and suspends message intervals, but allows reconnecting later.
func (c *Client) Disconnect() error {
	if c == nil {
		return nil
	}

	c.isDisconnected = true
	c.setConnected(false)

	// Stop the ping monitor
	c.stopPingMonitor()

	// Wait for any message currently being processed to complete
	c.processingWg.Wait()

	if conn := c.getConn(); conn != nil {
		c.writeMux.Lock()
		conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		c.writeMux.Unlock()
		err := conn.Close()
		c.clearConnIfCurrent(conn)
		return err
	}
	return nil
}

// SendMessage sends a message through the WebSocket connection
func (c *Client) SendMessage(messageType string, data interface{}) error {
	if c == nil {
		return fmt.Errorf("client is nil")
	}
	conn := c.getConn()
	if c.isDisconnected || conn == nil {
		return fmt.Errorf("not connected")
	}

	msg := outgoingMessage{
		Type: messageType,
		Data: data,
	}

	// Drivetek: not the data, which can carry the user token (olm/wg/register).
	logger.Debug("websocket: Sending message: %s", messageType)

	c.writeMux.Lock()
	defer c.writeMux.Unlock()
	if err := conn.SetWriteDeadline(time.Now().Add(writeDeadline)); err != nil {
		return err
	}
	return conn.WriteJSON(msg)
}

// SendMessageNoLog is SendMessage without the debug log of the payload. Use it
// for large messages such as batched logs.
func (c *Client) SendMessageNoLog(messageType string, data interface{}) error {
	if c == nil {
		return fmt.Errorf("client is nil")
	}
	conn := c.getConn()
	if c.isDisconnected || conn == nil {
		return fmt.Errorf("not connected")
	}

	msg := outgoingMessage{
		Type: messageType,
		Data: data,
	}

	c.writeMux.Lock()
	defer c.writeMux.Unlock()
	if err := conn.SetWriteDeadline(time.Now().Add(writeDeadline)); err != nil {
		return err
	}
	return conn.WriteJSON(msg)
}

func (c *Client) SendMessageInterval(messageType string, data interface{}, interval time.Duration, maxAttempts int) (stop func(), update func(newData interface{})) {
	if c == nil {
		return func() {}, func(interface{}) {}
	}

	stopChan := make(chan struct{})
	updateChan := make(chan interface{})
	var dataMux sync.Mutex
	currentData := data

	go func() {
		count := 0

		send := func() {
			if c.isDisconnected || c.getConn() == nil {
				return
			}
			err := c.SendMessage(messageType, currentData)
			if err != nil {
				logger.Error("websocket: Failed to send message: %v", err)
			}
			count++
		}

		send() // Send immediately

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if maxAttempts != -1 && count >= maxAttempts {
					logger.Info("websocket: SendMessageInterval timed out after %d attempts for message type: %s", maxAttempts, messageType)
					return
				}
				dataMux.Lock()
				send()
				dataMux.Unlock()
			case newData := <-updateChan:
				dataMux.Lock()
				// Merge newData into currentData if both are maps
				if currentMap, ok := currentData.(map[string]interface{}); ok {
					if newMap, ok := newData.(map[string]interface{}); ok {
						// Update or add keys from newData
						for key, value := range newMap {
							currentMap[key] = value
						}
						currentData = currentMap
					} else {
						// If newData is not a map, replace entirely
						currentData = newData
					}
				} else {
					// If currentData is not a map, replace entirely
					currentData = newData
				}
				dataMux.Unlock()
			case <-stopChan:
				return
			}
			// Suspend sending if disconnected
			for c.isDisconnected {
				select {
				case <-stopChan:
					return
				case <-time.After(500 * time.Millisecond):
				}
			}
		}
	}()
	return func() {
			close(stopChan)
		}, func(newData interface{}) {
			select {
			case updateChan <- newData:
			case <-stopChan:
				// Channel is closed, ignore update
			}
		}
}

// RegisterHandler registers a handler for a specific message type
func (c *Client) RegisterHandler(messageType string, handler MessageHandler) {
	c.handlersMux.Lock()
	defer c.handlersMux.Unlock()
	c.handlers[messageType] = handler
}

func (c *Client) getToken() (string, []ExitNode, string, error) {
	// Parse the base URL to ensure we have the correct hostname
	baseURL, err := url.Parse(c.baseURL)
	if err != nil {
		return "", nil, "", fmt.Errorf("failed to parse base URL: %w", err)
	}

	// Ensure we have the base URL without trailing slashes
	baseEndpoint := strings.TrimRight(baseURL.String(), "/")

	var tlsConfig *tls.Config = nil

	// Use new TLS configuration method
	if c.tlsConfig.ClientCertFile != "" || c.tlsConfig.ClientKeyFile != "" || len(c.tlsConfig.CAFiles) > 0 || c.tlsConfig.PKCS12File != "" {
		tlsConfig, err = c.setupTLS()
		if err != nil {
			return "", nil, "", fmt.Errorf("failed to setup TLS configuration: %w", err)
		}
	}

	// Check for environment variable to skip TLS verification
	if os.Getenv("SKIP_TLS_VERIFY") == "true" {
		if tlsConfig == nil {
			tlsConfig = &tls.Config{}
		}
		tlsConfig.InsecureSkipVerify = true
		logger.Debug("websocket: TLS certificate verification disabled via SKIP_TLS_VERIFY environment variable")
	}

	tokenData := map[string]interface{}{
		"olmId":     c.config.ID,
		"secret":    c.config.Secret,
		"userToken": c.config.UserToken,
		"orgId":     c.config.OrgID,
	}
	jsonData, err := json.Marshal(tokenData)

	if err != nil {
		return "", nil, "", fmt.Errorf("failed to marshal token request data: %w", err)
	}

	// Create a new request
	req, err := http.NewRequest(
		"POST",
		baseEndpoint+"/api/v1/auth/"+c.clientType+"/get-token",
		bytes.NewBuffer(jsonData),
	)
	if err != nil {
		return "", nil, "", fmt.Errorf("failed to create request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "x-csrf-protection")

	// print out the request for debugging
	logger.Debug("websocket: Requesting token from %s", req.URL.String()) // Drivetek: the body holds the secret and user token

	// Make the request
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = c.dialContext
	if tlsConfig != nil {
		transport.TLSClientConfig = tlsConfig
	}
	client := &http.Client{
		Transport: transport,
		// Drivetek: never follow redirects. A 307/308 would resend the body
		// (olm ID, secret, user token) to wherever the response points,
		// including another host or plain http. A 3xx fails below instead.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, "", fmt.Errorf("failed to request new token: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Drivetek: bounded, a server could otherwise stream an endless body.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseSize))
		logger.Error("websocket: Failed to get token with status code: %d, body: %s", resp.StatusCode, string(body))

		// Return AuthError for 401/403 status codes
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return "", nil, "", &AuthError{
				StatusCode: resp.StatusCode,
				Message:    string(body),
			}
		}

		// For other errors (5xx, network issues, etc.), return regular error
		return "", nil, "", fmt.Errorf("failed to get token with status code: %d, body: %s", resp.StatusCode, string(body))
	}

	var tokenResp TokenResponse
	// Drivetek: bounded like the error body above.
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenResponseSize)).Decode(&tokenResp); err != nil {
		logger.Error("websocket: Failed to decode token response.")
		return "", nil, "", fmt.Errorf("failed to decode token response: %w", err)
	}

	if !tokenResp.Success {
		return "", nil, "", fmt.Errorf("failed to get token: %s", tokenResp.Message)
	}

	if tokenResp.Data.Token == "" {
		return "", nil, "", fmt.Errorf("received empty token from server")
	}

	logger.Debug("websocket: Received token") // Drivetek: don't log the token

	return tokenResp.Data.Token, tokenResp.Data.ExitNodes, tokenResp.Data.ServerVersion, nil
}

func (c *Client) connectWithRetry() {
	for {
		select {
		case <-c.done:
			return
		default:
			err := c.establishConnection()
			if err != nil {
				// Check if this is an auth error (401/403)
				var authErr *AuthError
				if errors.As(err, &authErr) {
					logger.Error("Authentication failed: %v. Terminating tunnel and retrying...", authErr)
					// Trigger auth error callback if set (this should terminate the tunnel)
					if c.onAuthError != nil {
						c.onAuthError(authErr.StatusCode, authErr.Message)
					}
					// Continue retrying after auth error
					time.Sleep(c.reconnectInterval)
					continue
				}
				// For other errors (5xx, network issues), continue retrying
				logger.Error("websocket: Failed to connect: %v. Retrying in %v...", err, c.reconnectInterval)
				time.Sleep(c.reconnectInterval)
				continue
			}
			return
		}
	}
}

func (c *Client) establishConnection() error {
	// Get token for authentication - reuse cached token unless forced to get new one
	c.tokenMux.Lock()
	needNewToken := c.token == "" || c.forceNewToken
	if needNewToken {
		token, exitNodes, serverVersion, err := c.getToken()
		if err != nil {
			c.tokenMux.Unlock()
			return fmt.Errorf("failed to get token: %w", err)
		}
		c.token = token
		c.exitNodes = exitNodes
		c.serverVersion = serverVersion
		c.forceNewToken = false

		if c.onTokenUpdate != nil && c.beginHandler() { // Drivetek: see WaitHandlers
			c.onTokenUpdate(token, exitNodes)
			c.endHandler()
		}
	}
	token := c.token
	c.tokenMux.Unlock()

	// Parse the base URL to determine protocol and hostname
	baseURL, err := url.Parse(c.baseURL)
	if err != nil {
		return fmt.Errorf("failed to parse base URL: %w", err)
	}

	// Determine WebSocket protocol based on HTTP protocol
	wsProtocol := "wss"
	if baseURL.Scheme == "http" {
		wsProtocol = "ws"
	}

	// Create WebSocket URL
	wsURL := fmt.Sprintf("%s://%s/api/v1/ws", wsProtocol, baseURL.Host)
	u, err := url.Parse(wsURL)
	if err != nil {
		return fmt.Errorf("failed to parse WebSocket URL: %w", err)
	}

	// Add token to query parameters
	q := u.Query()
	q.Set("token", token)
	q.Set("clientType", c.clientType)
	if c.config.UserToken != "" {
		q.Set("userToken", c.config.UserToken)
	}
	u.RawQuery = q.Encode()

	// Connect to WebSocket. Copy DefaultDialer rather than mutating the
	// shared global.
	dialerCopy := *websocket.DefaultDialer
	dialer := &dialerCopy
	dialer.NetDialContext = c.dialContext

	// Use new TLS configuration method
	if c.tlsConfig.ClientCertFile != "" || c.tlsConfig.ClientKeyFile != "" || len(c.tlsConfig.CAFiles) > 0 || c.tlsConfig.PKCS12File != "" {
		logger.Info("websocket: Setting up TLS configuration for WebSocket connection")
		tlsConfig, err := c.setupTLS()
		if err != nil {
			return fmt.Errorf("failed to setup TLS configuration: %w", err)
		}
		dialer.TLSClientConfig = tlsConfig
	}

	// Check for environment variable to skip TLS verification for WebSocket connection
	if os.Getenv("SKIP_TLS_VERIFY") == "true" {
		if dialer.TLSClientConfig == nil {
			dialer.TLSClientConfig = &tls.Config{}
		}
		dialer.TLSClientConfig.InsecureSkipVerify = true
		logger.Debug("websocket: WebSocket TLS certificate verification disabled via SKIP_TLS_VERIFY environment variable")
	}

	conn, resp, err := dialer.Dial(u.String(), nil)
	if err != nil {
		// Check if this is an unauthorized error (401)
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			logger.Error("websocket: WebSocket connection rejected with 401 Unauthorized")
			// Force getting a new token on next reconnect attempt
			c.tokenMux.Lock()
			c.forceNewToken = true
			c.tokenMux.Unlock()
			return &AuthError{
				StatusCode: http.StatusUnauthorized,
				Message:    "WebSocket connection unauthorized",
			}
		}
		return fmt.Errorf("failed to connect to WebSocket: %w", err)
	}

	// Drivetek: a larger message fails the read (gorilla closes with 1009
	// "message too big") and the client reconnects, instead of buffering an
	// unbounded frame. Set before the read pump starts.
	conn.SetReadLimit(maxMessageSize)

	c.setConn(conn)
	c.setConnected(true)

	// Arm a read deadline and refresh it whenever a pong arrives. Combined with
	// the protocol-level ping sent alongside the app-level one in sendPing,
	// this detects a dead or half-open connection (e.g. the route disappearing
	// on sleep/resume, or total packet loss) that a write-side check alone
	// misses: small periodic pings fit in the kernel send buffer and keep
	// "succeeding" even when nothing is actually reaching the peer.
	_ = conn.SetReadDeadline(time.Now().Add(c.pongWait))
	conn.SetPongHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(c.pongWait))
		return nil
	})

	// Note: ping monitor is NOT started here - it will be started when
	// StartPingMonitor() is called after registration completes

	// Start the read pump with disconnect detection, bound to this specific
	// connection instance (not the mutable c.conn field) so it can never be
	// made to read a connection other than the one it was spawned for.
	go c.readPumpWithDisconnectDetection(conn)

	if c.onConnect != nil && c.beginHandler() { // Drivetek: see WaitHandlers
		if err := c.onConnect(); err != nil {
			logger.Error("websocket: OnConnect callback failed: %v", err)
		}
		c.endHandler()
	}

	return nil
}

// setupTLS configures TLS based on the TLS configuration
func (c *Client) setupTLS() (*tls.Config, error) {
	tlsConfig := &tls.Config{}

	// Handle new separate certificate configuration
	if c.tlsConfig.ClientCertFile != "" && c.tlsConfig.ClientKeyFile != "" {
		logger.Info("websocket: Loading separate certificate files for mTLS")
		logger.Debug("websocket: Client cert: %s", c.tlsConfig.ClientCertFile)
		logger.Debug("websocket: Client key: %s", c.tlsConfig.ClientKeyFile)

		// Load client certificate and key
		cert, err := tls.LoadX509KeyPair(c.tlsConfig.ClientCertFile, c.tlsConfig.ClientKeyFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load client certificate pair: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}

		// Load CA certificates for remote validation if specified
		if len(c.tlsConfig.CAFiles) > 0 {
			logger.Debug("websocket: Loading CA certificates: %v", c.tlsConfig.CAFiles)
			caCertPool := x509.NewCertPool()
			for _, caFile := range c.tlsConfig.CAFiles {
				caCert, err := os.ReadFile(caFile)
				if err != nil {
					return nil, fmt.Errorf("failed to read CA file %s: %w", caFile, err)
				}

				// Try to parse as PEM first, then DER
				if !caCertPool.AppendCertsFromPEM(caCert) {
					// If PEM parsing failed, try DER
					cert, err := x509.ParseCertificate(caCert)
					if err != nil {
						return nil, fmt.Errorf("failed to parse CA certificate from %s: %w", caFile, err)
					}
					caCertPool.AddCert(cert)
				}
			}
			tlsConfig.RootCAs = caCertPool
		}

		return tlsConfig, nil
	}

	// Fallback to existing PKCS12 implementation for backward compatibility
	if c.tlsConfig.PKCS12File != "" {
		logger.Info("websocket: Loading PKCS12 certificate for mTLS (deprecated)")
		return c.setupPKCS12TLS()
	}

	// Legacy fallback using config.TlsClientCert
	if c.config.TlsClientCert != "" {
		logger.Info("websocket: Loading legacy PKCS12 certificate for mTLS (deprecated)")
		return loadClientCertificate(c.config.TlsClientCert)
	}

	return nil, nil
}

// setupPKCS12TLS loads TLS configuration from PKCS12 file
func (c *Client) setupPKCS12TLS() (*tls.Config, error) {
	return loadClientCertificate(c.tlsConfig.PKCS12File)
}

// sendPing sends a single ping message
func (c *Client) sendPing() {
	conn := c.getConn()
	if c.isDisconnected || conn == nil {
		return
	}
	// Skip ping if a message is currently being processed
	c.processingMux.RLock()
	isProcessing := c.processingMessage
	c.processingMux.RUnlock()
	if isProcessing {
		logger.Debug("websocket: Skipping ping, message is being processed")
		return
	}
	// Send application-level ping with config version
	c.configVersionMux.RLock()
	configVersion := c.configVersion
	c.configVersionMux.RUnlock()

	pingData := map[string]any{
		"timestamp": time.Now().Unix(),
		"userToken": c.config.UserToken,
	}
	if c.getPingData != nil {
		for k, v := range c.getPingData() {
			pingData[k] = v
		}
	}

	pingMsg := outgoingMessage{
		Type:          "olm/ping",
		Data:          pingData,
		ConfigVersion: configVersion,
	}

	logger.Debug("websocket: Sending ping (config version %d)", configVersion) // Drivetek: the data carries the user token

	c.writeMux.Lock()
	err := conn.SetWriteDeadline(time.Now().Add(writeDeadline))
	if err == nil {
		err = conn.WriteJSON(pingMsg)
	}
	if err == nil {
		// Protocol-level ping: a standards-compliant server replies with a
		// PONG, which refreshes the read deadline via SetPongHandler. This is
		// what actually detects a half-open connection where writes still
		// "succeed" (buffered by the kernel) but nothing is reaching the peer.
		_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeDeadline))
	}
	c.writeMux.Unlock()
	if err != nil {
		// Check if we're shutting down before logging error and reconnecting
		select {
		case <-c.done:
			// Expected during shutdown
			return
		default:
			logger.Error("websocket: Ping failed: %v", err)
			c.reconnect(conn)
			return
		}
	}
}

// PingNow sends a single ping immediately instead of waiting for the next
// scheduled tick of pingMonitor - useful as a fast liveness probe (e.g. right
// after a host wake from sleep) so a live connection confirms itself in one
// round trip and a dead one starts reconnecting immediately, rather than
// waiting for the earlier of the next scheduled ping or the read deadline to
// expire. Safe to call at any time, including before the ping monitor has
// started or while disconnected (sendPing is a no-op in that case). Runs
// asynchronously since sendPing can block up to writeDeadline.
func (c *Client) PingNow() {
	if c == nil {
		return
	}
	go c.sendPing()
}

// pingMonitor sends pings at a short interval and triggers reconnect on failure
func (c *Client) pingMonitor() {
	ticker := time.NewTicker(c.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case <-c.pingDone:
			return
		case <-ticker.C:
			c.sendPing()
		}
	}
}

// StartPingMonitor starts the ping monitor goroutine.
// This should be called after the client is registered and connected.
// It is safe to call multiple times - only the first call will start the monitor.
func (c *Client) StartPingMonitor() {
	if c == nil {
		return
	}

	c.pingStartedMux.Lock()
	defer c.pingStartedMux.Unlock()

	if c.pingStarted {
		return
	}
	c.pingStarted = true

	// Create a new pingDone channel for this ping monitor instance
	c.pingDone = make(chan struct{})

	// Send an initial ping immediately
	go func() {
		c.sendPing()
		c.pingMonitor()
	}()
}

// stopPingMonitor stops the ping monitor goroutine if it's running.
func (c *Client) stopPingMonitor() {
	c.pingStartedMux.Lock()
	defer c.pingStartedMux.Unlock()

	if !c.pingStarted {
		return
	}

	// Close the pingDone channel to stop the monitor
	close(c.pingDone)
	c.pingStarted = false
}

// GetConfigVersion returns the current config version
func (c *Client) GetConfigVersion() int {
	c.configVersionMux.RLock()
	defer c.configVersionMux.RUnlock()
	return c.configVersion
}

// setConfigVersion updates the config version if the new version is higher
func (c *Client) setConfigVersion(version int) {
	c.configVersionMux.Lock()
	defer c.configVersionMux.Unlock()
	logger.Debug("websocket: setting config version to %d", version)
	c.configVersion = version
}

// readPumpWithDisconnectDetection reads messages and triggers reconnect on
// error. conn is the specific connection instance this pump was spawned for
// (captured at spawn time, not re-read from c.conn) so that a concurrent
// reconnect swapping or clearing c.conn can never cause this loop to read
// through a nil or unrelated connection.
func (c *Client) readPumpWithDisconnectDetection(conn *websocket.Conn) {
	defer func() {
		conn.Close()
		// Only attempt reconnect if we're not shutting down
		select {
		case <-c.done:
			// Shutting down, don't reconnect
			return
		default:
			c.reconnect(conn)
		}
	}()

	for {
		select {
		case <-c.done:
			return
		default:
			messageType, p, err := conn.ReadMessage()
			if err == nil {
				// Any inbound traffic means the peer is alive — extend the
				// read deadline (also covers servers that answer the
				// app-level "olm/ping" with a message rather than a
				// protocol pong).
				_ = conn.SetReadDeadline(time.Now().Add(c.pongWait))
			}
			if err != nil {
				// Check if we're shutting down or explicitly disconnected before logging error
				select {
				case <-c.done:
					// Expected during shutdown, don't log as error
					logger.Debug("websocket: connection closed during shutdown")
					return
				default:
					// Check if explicitly disconnected
					if c.isDisconnected {
						logger.Debug("websocket:  connection closed: client was explicitly disconnected")
						return
					}

					// Unexpected error during normal operation
					if errors.Is(err, websocket.ErrReadLimit) {
						// Drivetek: say so, or the reconnect loop that follows is silent.
						logger.Error("websocket: server sent a message over %d bytes; reconnecting", maxMessageSize)
					} else if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure) {
						logger.Error("websocket: read error: %v", err)
					} else {
						logger.Debug("websocket: connection closed: %v", err)
					}
					return // triggers reconnect via defer
				}
			}

			// Decompress binary frames (gzip-compressed JSON)
			var data []byte
			if messageType == websocket.BinaryMessage {
				var gzErr error
				data, gzErr = gunzipMessage(p)
				if gzErr != nil {
					logger.Error("websocket: failed to decompress message: %v", gzErr)
					continue
				}
			} else {
				data = p
			}

			var msg WSMessage
			if err = json.Unmarshal(data, &msg); err != nil {
				logger.Error("websocket: failed to parse message: %v", err)
				continue
			}
			// Drivetek: only the blocklist, connect and sync may be large (see
			// maxDataSize).
			// A dropped connect or sync is also reported (rejectMessage).
			if limit := maxDataSize(msg.Type); len(msg.Data) > limit {
				c.rejectMessage(msg.Type, fmt.Sprintf("data is %d bytes, over the %d byte limit", len(msg.Data), limit))
				continue
			}
			// Drivetek: bound what the handler's decode can build (see
			// checkJSONShape) before any handler sees the data.
			if err := checkJSONShape(msg.Data); err != nil {
				c.rejectMessage(msg.Type, err.Error())
				continue
			}
			normalizeData(&msg)

			// Update config version from incoming message
			c.setConfigVersion(msg.ConfigVersion)

			c.handlersMux.RLock()
			// Drivetek: not once WaitHandlers has started (see there).
			if handler, ok := c.handlers[msg.Type]; ok && c.beginHandler() {
				// Mark that we're processing a message
				c.processingMux.Lock()
				c.processingMessage = true
				c.processingMux.Unlock()
				c.processingWg.Add(1)

				handler(msg)

				// Mark that we're done processing
				c.processingWg.Done()
				c.endHandler()
				c.processingMux.Lock()
				c.processingMessage = false
				c.processingMux.Unlock()
			}
			c.handlersMux.RUnlock()
		}
	}
}

// errMessageTooLarge reports a binary frame that inflates past maxMessageSize.
var errMessageTooLarge = fmt.Errorf("decompressed message exceeds %d bytes", maxMessageSize)

// gunzipMessage inflates a gzip-compressed binary frame.
// Drivetek: capped at maxMessageSize, so a small frame that inflates to
// gigabytes (a gzip bomb) is dropped instead of filling memory.
func gunzipMessage(p []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(p))
	if err != nil {
		return nil, fmt.Errorf("gzip header: %w", err)
	}
	defer gr.Close()
	data, err := io.ReadAll(io.LimitReader(gr, maxMessageSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxMessageSize {
		return nil, errMessageTooLarge
	}
	return data, nil
}

// reconnect tears down old and starts a fresh connectWithRetry loop
func (c *Client) reconnect(old *websocket.Conn) {
	if !c.clearConnIfCurrent(old) {
		return
	}

	c.setConnected(false)
	if old != nil {
		old.Close()
	}

	// Don't reconnect if explicitly disconnected
	if c.isDisconnected {
		logger.Debug("websocket: websocket: Not reconnecting: client was explicitly disconnected")
		return
	}

	// Only reconnect if we're not shutting down
	select {
	case <-c.done:
		return
	default:
		go c.connectWithRetry()
	}
}

func (c *Client) setConnected(status bool) {
	c.reconnectMux.Lock()
	defer c.reconnectMux.Unlock()
	c.isConnected = status
}

// LoadClientCertificate Helper method to load client certificates (PKCS12 format)
func loadClientCertificate(p12Path string) (*tls.Config, error) {
	logger.Info("websocket: Loading tls-client-cert %s", p12Path)
	// Read the PKCS12 file
	p12Data, err := os.ReadFile(p12Path)
	if err != nil {
		return nil, fmt.Errorf("failed to read PKCS12 file: %w", err)
	}

	// Parse PKCS12 with empty password for non-encrypted files
	privateKey, certificate, caCerts, err := pkcs12.DecodeChain(p12Data, "")
	if err != nil {
		return nil, fmt.Errorf("failed to decode PKCS12: %w", err)
	}

	// Create certificate
	cert := tls.Certificate{
		Certificate: [][]byte{certificate.Raw},
		PrivateKey:  privateKey,
	}

	// Optional: Add CA certificates if present
	rootCAs, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("failed to load system cert pool: %w", err)
	}
	if len(caCerts) > 0 {
		for _, caCert := range caCerts {
			rootCAs.AddCert(caCert)
		}
	}

	// Create TLS configuration
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      rootCAs,
	}, nil
}
