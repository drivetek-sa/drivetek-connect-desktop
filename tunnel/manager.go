package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/auth"
	"github.com/t1nk333r/drivetek-connect-desktop/secrets"

	"github.com/fosrl/newt/logger"
)

// IPCClient provides an interface for IPC operations needed by the tunnel manager
// This avoids circular dependencies between tunnel and managers packages
type IPCClient interface {
	StartTunnel(config Config) error
	StopTunnel() error
	RegisterStateChangeCallback(cb func(State)) func() // Returns unregister function
}

// StopReason records why the tunnel last became Stopped.
type StopReason int

const (
	StopReasonNone StopReason = iota
	StopReasonUser
	StopReasonError
	StopReasonLost
)

// Manager manages tunnel connection state and operations
// It provides a simplified API for the UI layer, abstracting away IPC details
type Manager struct {
	mu             sync.RWMutex
	currentState   State
	stopReason     StopReason
	isConnected    bool
	stateCallback  func(State)
	errorCallback  func(*OLMStatusError)
	unregisterCb   func()
	ipcClient      IPCClient
	authManager    *auth.AuthManager
	configManager  *config.ConfigManager
	accountManager *config.AccountManager
	secretManager  *secrets.SecretManager
	// gatewayResolver looks up the exit node (gateway) to establish when the
	// tunnel connects; nil or a 0 resource ID means connect without one.
	gatewayResolver func(orgID string) (siteResourceID int, siteIDs []int)
	// serverSettingsFetcher fetches the settings the org's server manages.
	serverSettingsFetcher func(orgID string) *config.ClientSettings
	// The account and session the running tunnel was started (or adopted)
	// with, so an olm error that the session expired expires only that
	// session, not one the user has switched to since.
	sessionUserID, sessionBaseURL, sessionToken string
	// Status polling fields
	pollCtx       context.Context
	pollCancel    context.CancelFunc
	pollingActive bool
}

// NewManager creates a new Manager instance
func NewManager(
	authManager *auth.AuthManager,
	configManager *config.ConfigManager,
	accountManager *config.AccountManager,
	secretManager *secrets.SecretManager,
	ipcClient IPCClient,
) *Manager {
	tm := &Manager{
		currentState:   StateStopped,
		isConnected:    false,
		authManager:    authManager,
		configManager:  configManager,
		accountManager: accountManager,
		secretManager:  secretManager,
		ipcClient:      ipcClient,
	}

	// Register for tunnel state change notifications
	if ipcClient != nil {
		tm.unregisterCb = ipcClient.RegisterStateChangeCallback(func(state State) {
			if isTransitionalConnectState(state) {
				return
			}

			tm.mu.Lock()
			tm.currentState = state
			tm.isConnected = (state == StateRunning)
			tm.mu.Unlock()

			// Call user-provided callback if set
			if tm.stateCallback != nil {
				tm.stateCallback(state)
			}
		})
	}

	// Get initial state
	go func() {
		// Initial state will be updated when the first state change notification arrives
		// For now, we assume stopped
	}()

	return tm
}

// SetGatewayResolver sets the function used at connect time to resolve the
// saved exit node into the resource and site IDs olm needs.
func (tm *Manager) SetGatewayResolver(fn func(orgID string) (siteResourceID int, siteIDs []int)) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.gatewayResolver = fn
}

// SetServerSettingsFetcher sets the function used at connect time to fetch the
// settings the org's server manages.
func (tm *Manager) SetServerSettingsFetcher(fn func(orgID string) *config.ClientSettings) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.serverSettingsFetcher = fn
}

// Close cleans up resources used by the Manager
func (tm *Manager) Close() {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	// Stop status polling if active
	if tm.pollingActive && tm.pollCancel != nil {
		tm.pollCancel()
		tm.pollingActive = false
		tm.pollCancel = nil
		tm.pollCtx = nil
	}

	if tm.unregisterCb != nil {
		tm.unregisterCb()
		tm.unregisterCb = nil
	}
}

// State returns the current tunnel state
func (tm *Manager) State() State {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.currentState
}

// IsConnected returns whether the tunnel is currently connected
func (tm *Manager) IsConnected() bool {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.isConnected
}

// RegisterStateChangeCallback registers a callback that will be called when tunnel state changes
func (tm *Manager) RegisterStateChangeCallback(cb func(State)) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.stateCallback = cb
}

// RegisterErrorCallback registers a callback that will be called when an error is detected in OLM status
func (tm *Manager) RegisterErrorCallback(cb func(*OLMStatusError)) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.errorCallback = cb
}

func isTransitionalConnectState(state State) bool {
	return state == StateStarting || state == StateRegistering || state == StateRegistered
}

func (tm *Manager) setLocalState(state State) {
	tm.mu.Lock()
	tm.currentState = state
	tm.isConnected = (state == StateRunning)
	callback := tm.stateCallback
	tm.mu.Unlock()

	if callback != nil {
		callback(state)
	}
}

func (tm *Manager) noteStop(reason StopReason) {
	tm.mu.Lock()
	tm.stopReason = reason
	tm.mu.Unlock()
}

// TakeStopReason returns the reason for the most recent stop and clears it,
// so a later stop notification is not attributed to the same event.
func (tm *Manager) TakeStopReason() StopReason {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	reason := tm.stopReason
	tm.stopReason = StopReasonNone
	return reason
}

func (tm *Manager) stopAfterConnectFailure() {
	tm.noteStop(StopReasonError)
	tm.setLocalState(StateStopped)
}

// buildConfig builds the tunnel configuration from auth manager, config manager, and secret manager
func (tm *Manager) buildConfig() (Config, error) {
	activeAccount, err := tm.accountManager.ActiveAccount()
	if err != nil {
		return Config{}, err
	}

	userToken, found := tm.secretManager.GetSessionToken(activeAccount.UserID)
	if !found || userToken == "" {
		return Config{}, fmt.Errorf("session token not found")
	}

	currentOrg := tm.authManager.CurrentOrg()
	if currentOrg == nil {
		return Config{}, fmt.Errorf("no organization selected")
	}

	currentUser := tm.authManager.CurrentUser()
	if currentUser == nil {
		return Config{}, fmt.Errorf("not signed in")
	}
	userId := currentUser.UserId
	// Only credentials the account's own server issued (see
	// secrets.GetOlmCredentialsFor).
	olmId, olmSecret, found := tm.secretManager.GetOlmCredentialsFor(userId, activeAccount.Hostname)
	if !found {
		return Config{}, fmt.Errorf("OLM credentials for %s not found", activeAccount.Hostname)
	}

	// The server's settings are fetched on every connect; the gateway resolver
	// below relies on them being recorded by now.
	tm.mu.RLock()
	fetchServerSettings := tm.serverSettingsFetcher
	tm.mu.RUnlock()
	var serverSettings *config.ClientSettings
	if fetchServerSettings != nil {
		serverSettings = fetchServerSettings(currentOrg.Id)
	}

	settings := tm.configManager.EffectiveSettings(currentOrg.Id, serverSettings)
	primaryDNS := settings.PrimaryDNS
	secondaryDNS := settings.SecondaryDNS
	dnsOverride := settings.DNSOverride
	dnsTunnel := settings.DNSTunnel
	preferLocalRoutes := settings.PreferLocalRoutes
	exitNodeTakesPrecedence := settings.ExitNodeTakesPrecedence

	// Build UpstreamDNS array with :53 appended to each. If no DNS servers are
	// configured, this stays empty, telling olm to use the system DNS.
	upstreamDNS := []string{}
	if primaryDNS != "" {
		upstreamDNS = append(upstreamDNS, primaryDNS+":53")
	}
	if secondaryDNS != "" {
		upstreamDNS = append(upstreamDNS, secondaryDNS+":53")
	}

	config := Config{
		Name:                DefaultTunnelName,
		ID:                  olmId,
		Secret:              olmSecret,
		UserToken:           userToken,
		MTU:                 settings.MTU,
		Holepunch:           true,
		PingIntervalSeconds: 5,
		PingTimeoutSeconds:  5,
		Endpoint:            activeAccount.Hostname,
		//  DNS:                 "1.1.1.1", // this gets pulled dynamically from the host system now
		OrgID:                   currentOrg.Id,
		InterfaceName:           DefaultInterfaceName,
		UpstreamDNS:             upstreamDNS, // Each value has :53 appended
		MatchDomains:            settings.MatchDomains,
		OverrideDNS:             dnsOverride,
		TunnelDNS:               dnsTunnel,
		PreferLocalRoutes:       preferLocalRoutes,
		ExitNodeTakesPrecedence: exitNodeTakesPrecedence,
	}

	tm.mu.RLock()
	resolveGateway := tm.gatewayResolver
	tm.mu.RUnlock()
	if resolveGateway != nil {
		config.GatewaySiteResourceId, config.GatewaySiteIds = resolveGateway(currentOrg.Id)
	}

	return config, nil
}

// ConnectionError represents a connection error with a user-friendly message
type ConnectionError struct {
	Title   string
	Message string
	Err     error
}

func (e *ConnectionError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Message
}

// formatConnectionError creates a user-friendly error message
func formatConnectionError(title, message string, err error) *ConnectionError {
	return &ConnectionError{
		Title:   title,
		Message: message,
		Err:     err,
	}
}

// Connect starts the tunnel, building the configuration internally
func (tm *Manager) Connect() error {
	tm.mu.RLock()
	currentState := tm.currentState
	tm.mu.RUnlock()

	// Check if already connected or connecting
	if currentState == StateRunning {
		logger.Info("Tunnel is already running")
		return formatConnectionError(
			"Tunnel Already Running",
			"The tunnel is already running. Please disconnect it before connecting again.",
			nil,
		)
	}
	if currentState == StateStarting || currentState == StateRegistering || currentState == StateRegistered {
		logger.Info("Tunnel is already starting/connecting")
		return formatConnectionError(
			"Tunnel Already Starting",
			"The tunnel is already starting. Please wait for it to complete.",
			nil,
		)
	}

	// Require an organization to be selected before connecting
	currentOrg := tm.authManager.CurrentOrg()
	if currentOrg == nil {
		logger.Error("No organization selected, aborting connection")
		return formatConnectionError(
			"No Organization Selected",
			"Please select an organization before connecting.",
			nil,
		)
	}

	tm.noteStop(StopReasonNone)
	tm.setLocalState(StateStarting)

	// Ensure OLM credentials exist before connecting
	currentUser := tm.authManager.CurrentUser()
	if currentUser != nil && currentUser.UserId != "" {
		if err := tm.authManager.EnsureOlmCredentials(currentUser.UserId); err != nil {
			logger.Error("Failed to ensure OLM credentials: %v", err)
			tm.stopAfterConnectFailure()
			return formatConnectionError(
				"OLM Credentials Error",
				fmt.Sprintf("Failed to set up device credentials: %v", err),
				err,
			)
		}
	} else {
		activeAccount, err := tm.accountManager.ActiveAccount()
		if err != nil {
			logger.Error("Failed to get active account: %v", err)
			tm.stopAfterConnectFailure()
			return formatConnectionError(
				"Authentication Error",
				"No user ID available. Please log in again.",
				err,
			)
		}

		if err := tm.authManager.EnsureOlmCredentials(activeAccount.UserID); err != nil {
			logger.Error("Failed to ensure OLM credentials: %v", err)
			tm.stopAfterConnectFailure()
			return formatConnectionError(
				"OLM Credentials Error",
				fmt.Sprintf("Failed to set up device credentials: %v", err),
				err,
			)
		}
	}

	// Build config from dependencies
	config, err := tm.buildConfig()
	if err != nil {
		logger.Error("Failed to build tunnel config: %v", err)
		tm.stopAfterConnectFailure()
		// Format config build errors
		if err.Error() == "session token not found" {
			return formatConnectionError(
				"Authentication Error",
				"Session token not found. Please log in again.",
				err,
			)
		}
		return formatConnectionError(
			"Configuration Error",
			fmt.Sprintf("Failed to build tunnel configuration: %v", err),
			err,
		)
	}

	tm.recordSession()
	logger.Info("Connecting tunnel with config: Name=%s, Endpoint=%s", config.Name, config.Endpoint)
	if tm.ipcClient == nil {
		tm.stopAfterConnectFailure()
		return formatConnectionError(
			"Connection Error",
			"IPC client not initialized. Please restart the application.",
			nil,
		)
	}
	err = tm.ipcClient.StartTunnel(config)
	if err != nil {
		logger.Error("Failed to start tunnel: %v", err)
		tm.stopAfterConnectFailure()
		return formatConnectionError(
			"Connection Failed",
			fmt.Sprintf("Failed to start the tunnel: %v", err),
			err,
		)
	}

	logger.Info("Starting status polling")
	tm.StartStatusPolling()

	return nil
}

// recordSession notes the current account and session as the tunnel's.
func (tm *Manager) recordSession() {
	if tm.authManager == nil {
		return
	}
	userID, baseURL, token := tm.authManager.CurrentSession()
	tm.mu.Lock()
	tm.sessionUserID, tm.sessionBaseURL, tm.sessionToken = userID, baseURL, token
	tm.mu.Unlock()
}

// AdoptRunningTunnel picks up a tunnel that is already running when the UI
// starts, such as one left up when a previous UI exited, so the UI shows it
// instead of replacing it. A tunnel for a different organization than orgID
// is left alone. It reports whether the tunnel was adopted.
func (tm *Manager) AdoptRunningTunnel(orgID string) bool {
	if tm.State() != StateStopped {
		return false
	}
	status, err := tm.GetOLMStatus()
	if err != nil {
		// No tunnel is running, so its API pipe does not exist.
		return false
	}
	if status.Terminated || status.Error != nil {
		return false
	}
	if orgID != "" && status.OrgID != "" && status.OrgID != orgID {
		logger.Info("Running tunnel is for organization %s, not %s; not adopting it", status.OrgID, orgID)
		return false
	}

	state := StateRegistering
	if status.Connected && status.Registered {
		state = StateRunning
	} else if status.Registered {
		state = StateRegistered
	}
	logger.Info("Adopting tunnel that is already running (state %s)", state)
	tm.recordSession()
	SetState(state)
	tm.setLocalState(state)
	tm.StartStatusPolling()
	return true
}

// StopIfTunnelGone stops a tunnel this UI shows as starting or up when the
// tunnel process has gone (its API doesn't answer), as a lost connection, so
// Always-On reconnects it. Status polling only notices a dead tunnel once it
// was running, so one that died while starting would otherwise show as
// starting for good. A connect that hasn't started the tunnel process yet
// (no status polling) is left alone. It reports whether it stopped the tunnel.
// (Drivetek: used by the daemon's keepalive.)
func (tm *Manager) StopIfTunnelGone() bool {
	tm.mu.RLock()
	state, polling := tm.currentState, tm.pollingActive
	tm.mu.RUnlock()
	if state == StateStopped || state == StateStopping || !polling {
		return false
	}
	if _, err := tm.GetOLMStatus(); err == nil {
		return false
	}
	logger.Info("Tunnel shows as %s but its process is gone; stopping it as lost", state)
	if err := tm.disconnect(StopReasonLost); err != nil {
		logger.Error("Failed to stop the lost tunnel: %v", err)
	}
	return true
}

// Disconnect stops the tunnel because the user asked to.
func (tm *Manager) Disconnect() error {
	return tm.disconnect(StopReasonUser)
}

// StopForAccountSwitch stops the tunnel before the active account changes.
// It asks the manager to stop even when the tunnel already looks stopped
// here, and it is not a user or error stop, so Always-On is left as it is.
func (tm *Manager) StopForAccountSwitch() error {
	tm.noteStop(StopReasonNone)
	// Stop polling first so a status read from before the stop cannot mark
	// the tunnel running again afterwards.
	tm.StopStatusPolling()
	if tm.ipcClient == nil {
		tm.setLocalState(StateStopped)
		return fmt.Errorf("IPC client not initialized")
	}
	if err := tm.ipcClient.StopTunnel(); err != nil {
		tm.setLocalState(StateStopped)
		return err
	}
	return nil
}

func (tm *Manager) disconnect(reason StopReason) error {
	tm.mu.RLock()
	currentState := tm.currentState
	tm.mu.RUnlock()

	// Check if already disconnected or disconnecting
	if currentState == StateStopped {
		logger.Info("Tunnel is already stopped")
		return nil
	}
	if currentState == StateStopping {
		logger.Info("Tunnel is already stopping")
		return nil
	}

	tm.noteStop(reason)
	logger.Info("Disconnecting tunnel")
	// Stop polling before the tunnel so a status read from before the stop
	// cannot mark the tunnel running again afterwards.
	tm.StopStatusPolling()
	if tm.ipcClient == nil {
		tm.setLocalState(StateStopped)
		return fmt.Errorf("IPC client not initialized")
	}
	err := tm.ipcClient.StopTunnel()
	// Make sure local state reflects the disconnect even when the tunnel
	// service is already gone (uninstall/stop can fail after a crash).
	if err != nil {
		logger.Error("Failed to stop tunnel: %v", err)
		tm.setLocalState(StateStopped)
		return err
	}

	logger.Info("Disconnected tunnel")

	return nil
}

// OLMStatusError represents an error in the OLM status response
type OLMStatusError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// sessionExpiredErrorCodes are OLM/connection error codes that mean session expired or unauthorized.
// When the connection reports one of these before fully established, we set session-expired state.
var sessionExpiredErrorCodes = map[string]struct{}{
	"UNAUTHORIZED":                      {},
	"SESSION_EXPIRED":                   {},
	"ORG_ACCESS_POLICY_SESSION_EXPIRED": {},
	"INVALID_USER_SESSION":              {},
	"USER_ID_NOT_FOUND":                 {},
}

// OLMStatusResponse represents the status response from OLM API
type OLMStatusResponse struct {
	Connected       bool                   `json:"connected"`
	Registered      bool                   `json:"registered"`
	Terminated      bool                   `json:"terminated"`
	Restarting      bool                   `json:"restarting,omitempty"` // olm is carrying out a restart requested from the dashboard
	Version         string                 `json:"version,omitempty"`
	Agent           string                 `json:"agent,omitempty"`
	OrgID           string                 `json:"orgId,omitempty"`
	PeerStatuses    map[int]*OLMPeerStatus `json:"peers,omitempty"`
	NetworkSettings map[string]interface{} `json:"networkSettings,omitempty"`
	Error           *OLMStatusError        `json:"error,omitempty"`
	ExitNode        *OLMExitNodeStatus     `json:"exitNode,omitempty"`

	// Gateway (exit node) selection: whether all traffic is routed through
	// one, the site resource it was selected from, and the sites in use.
	GatewayActive         bool  `json:"gatewayActive,omitempty"`
	GatewaySiteResourceID int   `json:"gatewaySiteResourceId,omitempty"`
	GatewaySiteIDs        []int `json:"gatewaySiteIds,omitempty"`
}

// OLMPeerStatus represents the status of a peer connection
type OLMPeerStatus struct {
	SiteID    int           `json:"siteId"`
	SiteName  string        `json:"name"`
	Connected bool          `json:"connected"`
	RTT       time.Duration `json:"rtt"`
	LastSeen  time.Time     `json:"lastSeen"`
	Endpoint  string        `json:"endpoint,omitempty"`
	IsRelay   bool          `json:"isRelay"`
	IsLocal   bool          `json:"isLocal"` // true when connected via a local network endpoint, bypassing both the public endpoint and relay
	PeerIP    string        `json:"peerAddress,omitempty"`
}

// OLMExitNodeStatus represents the connectivity status of the client's own exit
// node connection (used for site resources hosted on the exit node)
type OLMExitNodeStatus struct {
	Connected bool          `json:"connected"`
	RTT       time.Duration `json:"rtt"`
	LastSeen  time.Time     `json:"lastSeen"`
	Endpoint  string        `json:"endpoint,omitempty"`
}

// SelectGatewayRequest represents the request body for selecting an exit node
type SelectGatewayRequest struct {
	SiteResourceID int   `json:"siteResourceId"`
	SiteIDs        []int `json:"siteIds"`
}

// createOLMHTTPClient creates an HTTP client that talks to the OLM API over
// its local socket (a named pipe on Windows, a Unix socket on Linux).
func createOLMHTTPClient() (*http.Client, error) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// Ignore network and addr, we're connecting to the local socket
			return dialOLM(ctx)
		},
		DisableKeepAlives: false,
		MaxIdleConns:      1,
		IdleConnTimeout:   30 * time.Second,
	}

	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
	}

	return client, nil
}

// GetOLMStatus retrieves the status from OLM via the named pipe API
func (tm *Manager) GetOLMStatus() (*OLMStatusResponse, error) {
	client, err := createOLMHTTPClient()
	if err != nil {
		return nil, fmt.Errorf("failed to create OLM HTTP client: %w", err)
	}

	// Make GET request to /status endpoint
	// Use a dummy URL since we're connecting via named pipe
	req, err := http.NewRequest("GET", "http://localhost/status", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to OLM: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("OLM API returned status %d: %s", resp.StatusCode, string(body))
	}

	var statusResp OLMStatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&statusResp); err != nil {
		return nil, fmt.Errorf("failed to decode OLM status response: %w", err)
	}

	return &statusResp, nil
}

// orgSwitchStopTimeout bounds how long ReconnectForOrgSwitch waits for the
// manager to report the old organization's tunnel stopped.
var orgSwitchStopTimeout = 35 * time.Second

// ReconnectForOrgSwitch moves an active tunnel (connected or still
// connecting) to the organization now selected: it stops the tunnel and
// connects again, so the manager starts it with that organization's
// settings (with locked settings, the ones the manager fetches itself for
// it). Asking olm to switch organizations in place would keep the old
// organization's settings, and olm refuses it in restricted mode. Like an
// account switch, the stop is neither a user's nor an error, so Always-On
// is left as it is and doesn't reconnect on its own. A stopped tunnel stays
// stopped; one that is stopping is left to stop.
func (tm *Manager) ReconnectForOrgSwitch() error {
	switch tm.State() {
	case StateStopped, StateStopping:
		return nil
	}
	logger.Info("Reconnecting the tunnel for the newly selected organization")
	if err := tm.StopForAccountSwitch(); err != nil {
		return formatConnectionError(
			"Organization Switch Failed",
			fmt.Sprintf("Failed to stop the tunnel for the previous organization: %v", err),
			err,
		)
	}
	if !tm.waitForStopped(orgSwitchStopTimeout) {
		logger.Warn("The manager did not report the tunnel stopped within %s; connecting anyway", orgSwitchStopTimeout)
		tm.setLocalState(StateStopped)
	}
	return tm.Connect()
}

// waitForStopped waits until the manager's state notifications show the
// tunnel stopped, up to timeout, and reports whether they did.
func (tm *Manager) waitForStopped(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for tm.State() != StateStopped {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// postOLM sends a POST to an OLM API endpoint over the named pipe and returns
// an error unless the response status is one of the expected ones. The error
// carries OLM's message body, which explains why a request was rejected.
func postOLM(path string, body any, expected ...int) error {
	client, err := createOLMHTTPClient()
	if err != nil {
		return fmt.Errorf("failed to create OLM HTTP client: %w", err)
	}

	var reader io.Reader
	if body != nil {
		jsonData, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("failed to marshal request: %w", err)
		}
		reader = bytes.NewBuffer(jsonData)
	}

	req, err := http.NewRequest("POST", "http://localhost"+path, reader)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to connect to OLM: %w", err)
	}
	defer resp.Body.Close()

	for _, code := range expected {
		if resp.StatusCode == code {
			return nil
		}
	}
	msg, _ := io.ReadAll(resp.Body)
	return fmt.Errorf("%s", strings.TrimSpace(string(msg)))
}

// SelectGateway routes all tunnel traffic through the given sites (the exit
// node). siteResourceID is the gateway site resource they belong to. Every
// site must already be a connected peer, so the tunnel has to be running.
func (tm *Manager) SelectGateway(siteResourceID int, siteIDs []int) error {
	if tm.State() != StateRunning {
		return fmt.Errorf("tunnel is not running")
	}
	logger.Info("Selecting exit node: site resource %d, sites %v", siteResourceID, siteIDs)
	return postOLM("/gateway/select", SelectGatewayRequest{SiteResourceID: siteResourceID, SiteIDs: siteIDs}, http.StatusAccepted)
}

// DisableGateway stops routing all tunnel traffic through an exit node.
func (tm *Manager) DisableGateway() error {
	if tm.State() != StateRunning {
		return fmt.Errorf("tunnel is not running")
	}
	logger.Info("Disabling exit node")
	return postOLM("/gateway/disable", nil, http.StatusOK)
}

// How many consecutive 1s poll failures (or lost-connection reports) while
// StateRunning before we treat the tunnel as dead and disconnect.
const statusUnreachableThreshold = 3

// StartStatusPolling starts polling the OLM status endpoint every 1 second
func (tm *Manager) StartStatusPolling() {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	// If already polling, stop the previous polling first
	if tm.pollingActive && tm.pollCancel != nil {
		tm.pollCancel()
	}

	// Create new context for polling
	tm.pollCtx, tm.pollCancel = context.WithCancel(context.Background())
	tm.pollingActive = true

	// Start polling goroutine
	// Capture context to avoid race conditions
	pollCtx := tm.pollCtx
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()

		consecutiveFailures := 0
		consecutiveLost := 0

		for {
			select {
			case <-pollCtx.Done():
				logger.Info("Status polling stopped")
				tm.mu.Lock()
				// Only if no newer poller has started since: clearing its
				// flag would make StopStatusPolling a no-op and leak it, and
				// StopIfTunnelGone (Always-On recovery) would skip it.
				if tm.pollCtx == pollCtx {
					tm.pollingActive = false
				}
				tm.mu.Unlock()
				return
			case <-ticker.C:
				// Poll the status
				status, err := tm.GetOLMStatus()
				if pollCtx.Err() != nil {
					// Polling stopped while the request was in flight.
					return
				}
				if err != nil {
					logger.Error("Failed to poll OLM status: %v", err)
					tm.mu.RLock()
					currentState := tm.currentState
					tm.mu.RUnlock()
					// Only treat pipe failures as fatal once we were fully connected.
					// During startup the named pipe may not be ready yet.
					if currentState == StateRunning {
						consecutiveFailures++
						if consecutiveFailures >= statusUnreachableThreshold {
							logger.Info("OLM unreachable after %d consecutive poll failures, disconnecting", consecutiveFailures)
							if discErr := tm.disconnect(StopReasonLost); discErr != nil {
								logger.Error("Failed to disconnect tunnel after poll failures: %v", discErr)
							}
							consecutiveFailures = 0
							consecutiveLost = 0
						}
					}
					continue
				}
				consecutiveFailures = 0

				// This should be checked before checking termination or state updates
				if status.Error != nil {
					// Get current state to verify we're still in registration phase
					tm.mu.RLock()
					currentState := tm.currentState
					tm.mu.RUnlock()

					// Only handle errors during registration phase (not yet fully connected)
					if currentState != StateRunning {
						logger.Error("OLM status indicates error during registration: code=%s, message=%s", status.Error.Code, status.Error.Message)
						if _, isSessionExpired := sessionExpiredErrorCodes[status.Error.Code]; isSessionExpired {
							tm.mu.RLock()
							userID, baseURL, token := tm.sessionUserID, tm.sessionBaseURL, tm.sessionToken
							tm.mu.RUnlock()
							tm.authManager.MarkSessionExpiredForAccount(userID, baseURL, token)
						}
						// Stop the tunnel immediately
						if err := tm.disconnect(StopReasonError); err != nil {
							logger.Error("Failed to disconnect tunnel after error: %v", err)
						}
						// Notify UI of the error
						tm.mu.Lock()
						errorCb := tm.errorCallback
						tm.mu.Unlock()
						if errorCb != nil {
							errorCb(status.Error)
						}
						continue
					}
				}

				// If terminated, disconnect the tunnel
				if status.Terminated {
					logger.Info("OLM status indicates terminated, disconnecting tunnel")
					if err := tm.disconnect(StopReasonError); err != nil {
						logger.Error("Failed to disconnect tunnel after termination: %v", err)
					}
					continue
				}

				// A restart requested from the dashboard: olm tears the tunnel
				// down and registers again inside the tunnel service. Show it as
				// registering instead of counting it as a lost connection.
				// Errors and termination during the restart are handled above
				// because the state is no longer StateRunning.
				if status.Restarting && !status.Registered {
					consecutiveLost = 0
					SetState(StateRegistering)
					tm.mu.Lock()
					oldState := tm.currentState
					tm.currentState = StateRegistering
					tm.isConnected = false
					callback := tm.stateCallback
					tm.mu.Unlock()
					if oldState != StateRegistering {
						logger.Info("OLM is restarting at the server's request")
						if callback != nil {
							callback(StateRegistering)
						}
					}
					continue
				}

				// Update tunnel state based on OLM status
				// Only consider connected if both registered and connected
				var newState State
				if status.Connected && status.Registered {
					newState = StateRunning
					consecutiveLost = 0
				} else if status.Registered {
					newState = StateRegistered
					consecutiveLost = 0
				} else {
					// Neither connected nor registered. If we were running, the
					// tunnel dropped; after a short grace period, disconnect so
					// the tray/UI do not stay stuck on connected.
					tm.mu.RLock()
					currentState := tm.currentState
					tm.mu.RUnlock()
					if currentState == StateRunning {
						consecutiveLost++
						if consecutiveLost >= statusUnreachableThreshold {
							logger.Info("OLM reports not connected/registered after %d polls, disconnecting", consecutiveLost)
							if discErr := tm.disconnect(StopReasonLost); discErr != nil {
								logger.Error("Failed to disconnect tunnel after lost connection: %v", discErr)
							}
							consecutiveLost = 0
						}
					}
					continue
				}

				// Update the global tunnel state (for consistency with GetState())
				SetState(newState)

				// Update Manager's internal state and trigger callback (this notifies the UI)
				tm.mu.Lock()
				if pollCtx.Err() != nil {
					// Stopped since the check above: the tunnel is going down.
					tm.mu.Unlock()
					return
				}
				oldState := tm.currentState
				if isTransitionalConnectState(oldState) && newState != StateRunning {
					tm.mu.Unlock()
					continue
				}
				tm.currentState = newState
				tm.isConnected = (newState == StateRunning)
				callback := tm.stateCallback
				tm.mu.Unlock()

				// Only trigger callback if state actually changed
				if oldState != newState && callback != nil {
					callback(newState)
				}
			}
		}
	}()

	logger.Info("Started OLM status polling (every 1 second)")
}

// StopStatusPolling stops the status polling
func (tm *Manager) StopStatusPolling() {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	if !tm.pollingActive {
		logger.Info("Status polling is not active")
		return
	}

	if tm.pollCancel != nil {
		tm.pollCancel()
		tm.pollCancel = nil
		tm.pollCtx = nil
		tm.pollingActive = false
		logger.Info("Stopped OLM status polling")
	}
}
