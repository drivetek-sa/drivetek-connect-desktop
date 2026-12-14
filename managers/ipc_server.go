package managers

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/fosrl/newt/logger"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/fingerprint"
	"github.com/t1nk333r/drivetek-connect-desktop/managers/secretstore"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
	"github.com/t1nk333r/drivetek-connect-desktop/updater"
)

// RunTunnelService is exported so main.go can call it
func RunTunnelService(configJSON string) error {
	return tunnel.RunTunnelService(configJSON)
}

var (
	managerServices     = make(map[*ManagerService]bool)
	managerServicesLock sync.RWMutex
	quitManagersChan    = make(chan struct{}, 1)  // never sent on: Quit is refused
	activeTunnels       = make(map[string]uint32) // Active tunnel names and the session that started each
	activeTunnelsLock   sync.RWMutex
	alwaysOnUsers       = make(map[string]bool)
	alwaysOnUsersLock   sync.Mutex

	postureRefresherOnce sync.Once
	secretStore          = secretstore.NewStore()

	// autoDownloadCheckRunning is set while the check that
	// AutoDownloadUpdatesTurnedOn starts runs (autoDownloadUpdatesEnabled),
	// so repeated calls can't pile up checks and downloads.
	autoDownloadCheckRunning atomic.Bool
)

type ManagerService struct {
	events    *os.File
	eventLock sync.Mutex
	// Notifications wait in eventQueue and one goroutine at a time sends them,
	// so the UI gets them in order (Stopping before Stopped).
	eventQueue     [][]byte
	eventSending   bool
	eventQueueLock sync.Mutex
	elevatedToken  userToken
	// clientUserKey identifies the connected user: a SID on Windows, a UID on Linux.
	clientUserKey string
	// session is the UI's Windows session ID, or its UID on Linux.
	session uint32
}

// Where a user's Always-On value came from, for --keepalive status.
const (
	keepAliveSourceDefault = "default"
	keepAliveSourceApp     = "app"
	keepAliveSourceShell   = "shell"
	keepAliveSourceSignOut = "sign-out"
	keepAliveSourceRestart = "restart"
)

// setUserAlwaysOn sets a user's Always-On. source says who changed it
// ("app", "shell", ...); on Linux the value is saved (alwaysOnChanged).
func setUserAlwaysOn(sid string, enabled bool, source string) {
	if sid == "" {
		return
	}
	alwaysOnUsersLock.Lock()
	defer alwaysOnUsersLock.Unlock()
	alwaysOnUsers[sid] = enabled
	alwaysOnChanged(sid, enabled, source)
}

// userAlwaysOn reports a user's Always-On. A user the manager has not heard
// about since it started gets alwaysOnDefault: the saved value on Linux, off
// on Windows.
func userAlwaysOn(sid string) bool {
	if sid == "" {
		return false
	}
	alwaysOnUsersLock.Lock()
	defer alwaysOnUsersLock.Unlock()
	enabled, ok := alwaysOnUsers[sid]
	if !ok {
		enabled = alwaysOnDefault(sid)
		alwaysOnUsers[sid] = enabled
	}
	return enabled
}

func (s *ManagerService) SetAlwaysOn(enabled bool) {
	if userAlwaysOn(s.clientUserKey) != enabled {
		logger.Info("Always-On for %s: %v", s.clientUserKey, enabled)
	}
	setUserAlwaysOn(s.clientUserKey, enabled, keepAliveSourceApp)
}

func (s *ManagerService) AlwaysOnEnabled() bool {
	return userAlwaysOn(s.clientUserKey)
}

// errQuitRefused is returned to every Quit request.
var errQuitRefused = errors.New("the background service can't be quit from the app")

// Quit would stop (and on Windows uninstall) the manager for every user and
// stop everyone's tunnels. No client asks for it, so it is refused for all
// callers, administrators included; the manager stops through the service
// manager or an uninstall. The method stays in the protocol so the method
// numbers don't move, and nothing sends on quitManagersChan any more.
func (s *ManagerService) Quit(stopTunnelsOnQuit bool) (alreadyQuit bool, err error) {
	logger.Warn("IPC server: refusing Quit from session %d", s.session)
	return false, errQuitRefused
}

func (s *ManagerService) UpdateState() UpdateState {
	state, _ := currentUpdateState()
	return state
}

func (s *ManagerService) UpdateVersion() string {
	_, version := currentUpdateState()
	return version
}

func (s *ManagerService) CheckForUpdates() (UpdateState, error) {
	update, err := updater.CheckForUpdate()
	if err != nil {
		return s.UpdateState(), err
	}
	if update != nil {
		state, _ := setFoundUpdate(update.Version())
		IPCServerNotifyUpdateFound(state)
		return state, nil
	}
	updateLock.Lock()
	defer updateLock.Unlock()
	if !updateState.HasUpdate() {
		updateState = UpdateStateUnknown
	}
	return updateState, nil
}

// AutoDownloadUpdatesTurnedOn is called after a user turns on automatic update
// downloads in Settings, so an available update downloads now. A standard
// user's request counts only when their own merged config (with the machine
// config) really has downloads on, as it would at the next scheduled check.
func (s *ManagerService) AutoDownloadUpdatesTurnedOn() {
	if s.elevatedToken == 0 {
		enabled, err := sessionAutoDownloadUpdates(s.session)
		if err != nil {
			logger.Error("Automatic update downloads: %v", err)
		}
		if !enabled {
			logger.Warn("IPC server: ignoring AutoDownloadUpdatesTurnedOn from session %d, whose config has automatic downloads off", s.session)
			return
		}
	}
	if autoDownloadCheckRunning.Load() {
		logger.Debug("IPC server: AutoDownloadUpdatesTurnedOn from session %d: a check is already running", s.session)
		return
	}
	logger.Info("Automatic update downloads turned on from Settings")
	autoDownloadUpdatesEnabled()
}

func (s *ManagerService) Update() {
	refuse := func(err error) {
		// Tell only this user's UI.
		notifySessions(UpdateProgressNotificationType, func(m *ManagerService) bool { return m == s },
			"", uint64(0), uint64(0), err.Error(), false)
	}
	// The UI's token is closed when its process exits, which may be before
	// the update is done, so the update gets its own copy.
	token, release, err := holdUpdateToken(s.elevatedToken)
	if err != nil {
		logger.Error("IPC server: Update: %v", err)
		refuse(err)
		return
	}
	// An update restarts the manager, which disconnects every user. A
	// standard user may do that only to themselves.
	if s.elevatedToken == 0 && s.otherUsersActive() {
		release()
		refuse(errOtherUsersActive)
		return
	}
	// Install the silently downloaded update, if any, instead of downloading
	// again. A standard user may install an update that is already staged,
	// but not start a download that disconnects everyone; checking and taking
	// the staged update is one locked step, so the check can't go stale.
	staged := takeStagedUpdate()
	if s.elevatedToken == 0 && staged == nil {
		release()
		refuse(errNotAdmin)
		return
	}
	prepareUpdateRestart()
	progress := updater.DownloadVerifyAndExecute(token, staged != nil)
	go func() {
		defer release()
		// Every install of a staged update reports an activity after
		// "Initializing" before it touches the staged files. An error before
		// that is the updater refusing (an update in progress, a build that
		// can't update itself, no elevation): the staged update is still
		// good, so it goes back to wait for the next install.
		activities := 0
		for {
			dp := <-progress
			IPCServerNotifyUpdateProgress(dp)
			if dp.Error != nil && activities <= 1 {
				putBackStagedUpdate(staged)
			}
			if dp.Complete || dp.Error != nil {
				return
			}
			activities++
		}
	}()
}

// errOtherUsersActive is returned to a standard user's Update while another
// user would be disconnected by it.
var errOtherUsersActive = errors.New("another user on this computer is using Drivetek Connect; only an administrator can install the update now")

// otherUsersActive reports whether a user other than s's has a UI attached
// or a running tunnel that is theirs while they are signed in.
func (s *ManagerService) otherUsersActive() bool {
	if s.clientUserKey == "" {
		return true
	}
	managerServicesLock.RLock()
	for m := range managerServices {
		if m.clientUserKey != s.clientUserKey {
			managerServicesLock.RUnlock()
			return true
		}
	}
	managerServicesLock.RUnlock()

	activeTunnelsLock.RLock()
	sessions := maps.Clone(activeTunnels)
	activeTunnelsLock.RUnlock()
	names := []string{tunnel.DefaultTunnelName}
	for name := range sessions {
		if name != tunnel.DefaultTunnelName {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if !tunnelRunning(name) {
			continue
		}
		owner := runningTunnelOwner(name)
		if owner == "" {
			// Whose isn't known: someone else's unless this UI's session
			// started it.
			if session, tracked := sessions[name]; tracked && session != s.session {
				return true
			}
			continue
		}
		if owner != s.clientUserKey && tunnelOwnerSignedIn(owner) {
			return true
		}
	}
	return false
}

func (s *ManagerService) IsCLIInstalled() bool {
	return IsCLIInstalled()
}

func (s *ManagerService) InstallCLI() error {
	token, err := authorizeCLIInstall(s)
	if err != nil {
		return err
	}
	return InstallCLI(uintptr(token))
}

// errNotAdmin is returned to a standard user for an action only an
// administrator may take.
var errNotAdmin = errors.New("this needs an administrator")

// errTunnelInUse is returned when another user's tunnel is running.
var errTunnelInUse = errors.New("another user on this computer is connected; only they can disconnect, or it frees up when they sign out")

// tunnelOwnershipLock makes checking who holds the tunnel, starting or
// stopping it and recording the owner one step, so two sessions can't both
// pass the check.
var tunnelOwnershipLock sync.Mutex

// tunnelHeldByOther reports whether the tunnel called name is running and
// belongs to someone else who is still signed in, so this client may not
// replace or stop it. Administrators get no override: only the owner may,
// and a tunnel whose owner signed out is free for anyone, so it can't lock
// the next user out. The owner is the user in the tunnel's config file, so
// the same user in another Windows session counts as the owner, as does
// the owner of a tunnel this manager has no session for (on Windows, one
// still running after the manager restarted).
func (s *ManagerService) tunnelHeldByOther(name string) bool {
	if !tunnelRunning(name) {
		return false
	}
	activeTunnelsLock.RLock()
	session, tracked := activeTunnels[name]
	activeTunnelsLock.RUnlock()
	if tracked && session == s.session {
		return false
	}
	owner := runningTunnelOwner(name)
	if owner == "" {
		// Started from another session, but whose isn't known: keep it.
		return tracked
	}
	if s.clientUserKey != "" && owner == s.clientUserKey {
		return false
	}
	return tunnelOwnerSignedIn(owner)
}

func (s *ManagerService) StartTunnel(config tunnel.Config) error {
	// The app only ever starts the default tunnel. Taking the name from the
	// client would let it pick file paths the manager writes as root/SYSTEM,
	// and the interface name is pinned for the same reason: it reaches
	// commands and paths the tunnel runs as root/SYSTEM.
	config.Name = tunnel.DefaultTunnelName
	config.InterfaceName = tunnel.DefaultInterfaceName
	// Only the user who started the tunnel may use its OLM socket.
	config.Owner = s.clientUserKey
	// The device posture comes from the manager only; a client's own would
	// reach the server if the cache below came up empty.
	config.InitialFingerprint = nil
	config.InitialPostures = nil
	// The device posture is gathered again for each connect, so the server
	// judges the device as it is now (a firewall turned off since the last
	// refresh shows). It runs while the server's settings are fetched below,
	// and before the lock: both can take seconds, and the UI waits on this
	// call with its other IPC calls held.
	type postureResult struct {
		snapshot fingerprint.DevicePostureSnapshot
		ok       bool
	}
	postureCh := make(chan postureResult, 1)
	go func() {
		snapshot, ok := currentDevicePosture(postureCachedWait, postureUncachedWait)
		postureCh <- postureResult{snapshot, ok}
	}()
	// The tunnel settings come from the client too. While the machine config
	// sets userSettingsDisabled they must be the machine's (and the
	// server's), not whatever a client sends over IPC. Before the lock: it
	// may ask the server.
	if err := enforceMachineTunnelSettings(&config); err != nil {
		logger.Warn("IPC server: refusing StartTunnel from session %d: %v", s.session, err)
		return err
	}
	posture := <-postureCh
	snapshot, ok := posture.snapshot, posture.ok
	if !ok {
		// The tunnel refuses to start without one (tunnel/build.go).
		logger.Warn("IPC server: refusing StartTunnel from session %d: no device posture yet", s.session)
		return errPostureUnavailable
	}

	tunnelOwnershipLock.Lock()
	defer tunnelOwnershipLock.Unlock()
	if s.tunnelHeldByOther(config.Name) {
		logger.Warn("IPC server: refusing StartTunnel from session %d: tunnel %q belongs to another session", s.session, config.Name)
		return errTunnelInUse
	}
	// The steps above can take seconds, and the user may have signed out
	// meanwhile; their sign-out already stopped their tunnels, so a tunnel
	// started now would stay up with their credentials.
	if !s.callerSignedIn() {
		logger.Warn("IPC server: refusing StartTunnel from session %d: its user is no longer signed in", s.session)
		return errCallerSignedOut
	}
	if ok {
		snapshot = postureForClient(snapshot, s.clientUserKey)
		fpBytes, errFP := json.Marshal(snapshot.Fingerprint)
		postBytes, errPost := json.Marshal(snapshot.Postures)
		if errFP == nil && errPost == nil && len(fpBytes) > 0 && len(postBytes) > 0 {
			config.InitialFingerprint = fpBytes
			config.InitialPostures = postBytes
		}
	}

	// Set up callback to notify on state changes
	tunnel.SetStateChangeCallback(func(state TunnelState) {
		IPCServerNotifyTunnelStateChange(state)
	})

	// Set up callbacks for tunnel service to call install/uninstall
	tunnel.SetInstallTunnelCallback(InstallTunnel)
	tunnel.SetUninstallTunnelCallback(func(name string) error {
		return UninstallTunnel(name)
	})

	err := tunnel.StartTunnel(config)
	if err != nil {
		return err
	}
	// Track this tunnel as active
	activeTunnelsLock.Lock()
	activeTunnels[config.Name] = s.session
	activeTunnelsLock.Unlock()
	// Notify UI of initial state change (starting)
	state := tunnel.GetState()
	IPCServerNotifyTunnelStateChange(state)
	return nil
}

// enforceMachineTunnelSettings replaces the tunnel settings a client sent
// with the ones the app computes (tunnel.Manager.buildConfig and
// config.EffectiveSettings) when the machine config sets
// userSettingsDisabled, and keeps the MTU within what a tunnel can use.
// While settings are locked the tunnel starts only with the server's
// settings in hand: a client that could make the fetch fail (a bad token,
// an address the request can't use) would otherwise connect with neither
// the server's DNS, match domains nor locked exit node.
func enforceMachineTunnelSettings(cfg *tunnel.Config) error {
	if sys := config.LoadSystemConfig(); sys.UserSettingsDisabled != nil && *sys.UserSettingsDisabled {
		if err := validateLockedEndpoint(cfg.Endpoint); err != nil {
			logger.Warn("IPC server: refusing the server address %s while settings are locked", logSafe(cfg.Endpoint))
			return err
		}
		server, err := fetchServerSettingsWithin(cfg, sys, serverSettingsTimeout)
		if err != nil {
			return err
		}
		applyLockedTunnelSettings(cfg, &sys.Config, server.settings)
		applyLockedExitNode(cfg, server)
	}
	cfg.MTU = clampMTU(cfg.MTU)
	return nil
}

// errLockedEndpoint is returned to StartTunnel, while settings are locked,
// for a server address the manager won't ask for the server's settings.
var errLockedEndpoint = errors.New("your administrator manages this computer's connection settings, and the account's server address can't be used to fetch them; sign in again with the server's address, such as https://connect.example.com")

// errLockedSettingsUnavailable is returned to StartTunnel, while settings
// are locked, when the server's settings can't be fetched.
var errLockedSettingsUnavailable = errors.New("your administrator manages this computer's connection settings, and the server's settings could not be fetched; check your connection and sign in again if this keeps happening")

// errPostureUnavailable is returned to StartTunnel when no device posture
// has been gathered yet and gathering one takes longer than
// postureUncachedWait. The refresh goes on, so a retry soon succeeds.
var errPostureUnavailable = errors.New("this computer's security check is still running; try connecting again in a minute")

// errCallerSignedOut is returned to a StartTunnel whose user signed out
// while it was on its way.
var errCallerSignedOut = errors.New("you are no longer signed in to this computer")

// validateLockedEndpoint accepts only a plain server address,
// scheme://host[:port] with an optional trailing slash, as the app saves
// it: the request for the server's settings must go to the same server the
// tunnel connects to, so a path, query, fragment or user info that the
// request and olm could read differently is refused.
func validateLockedEndpoint(endpoint string) error {
	if endpoint == "" || strings.ContainsFunc(endpoint, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || r > unicode.MaxASCII
	}) || strings.ContainsAny(endpoint, `#?@\`) {
		return errLockedEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Opaque != "" || u.User != nil ||
		u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errLockedEndpoint
	}
	if err := api.ValidateServerURL(endpoint); err != nil {
		return errLockedEndpoint
	}
	return nil
}

// logSafe quotes a value a client sent for the log, so line breaks and
// other control characters in it can't forge log lines, and shortens it.
func logSafe(s string) string {
	const max = 200
	if len(s) > max {
		s = s[:max] + "..."
	}
	return strconv.QuoteToASCII(s)
}

// serverSettingsTimeout is how long StartTunnel waits for the server's
// client settings (the device posture is gathered meanwhile). The UI waits
// on StartTunnel with every other IPC call held, so a slow server can't
// hold it for the API client's 30 seconds, but a slow link still gets the
// settings: without them a locked tunnel is refused.
var serverSettingsTimeout = 15 * time.Second

// lockedServerSettings is what the server manages for a locked user's
// tunnel: its client settings (nil when it manages none) and, when it locks
// the exit node, that node's resource and site IDs (0 and nil when the
// locked node can't be used: disabled, without sites or deleted).
type lockedServerSettings struct {
	settings           *config.ClientSettings
	exitNodeResourceID int
	exitNodeSiteIDs    []int
}

// fetchServerSettingsWithin is fetchServerSettings, giving up after
// timeout, when the tunnel is refused. A request still running then ends on
// its own, at the API client's timeout.
func fetchServerSettingsWithin(cfg *tunnel.Config, sys *config.SystemConfig, timeout time.Duration) (*lockedServerSettings, error) {
	// The fetch gets its own copy: StartTunnel goes on changing cfg if the
	// fetch outlasts the timeout.
	fetchCfg := *cfg
	fetchCfg.GatewaySiteIds = slices.Clone(cfg.GatewaySiteIds)
	type result struct {
		settings *lockedServerSettings
		err      error
	}
	done := make(chan result, 1)
	go func() {
		settings, err := fetchServerSettings(&fetchCfg, sys)
		done <- result{settings, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err == nil && r.settings == nil {
			r.settings = &lockedServerSettings{}
		}
		return r.settings, r.err
	case <-timer.C:
		logger.Warn("IPC server: the server's client settings took over %s; refusing the tunnel while settings are locked", timeout)
		return nil, errLockedSettingsUnavailable
	}
}

// fetchServerSettings asks the tunnel's server for the settings it manages
// for the user, as the app does before it connects, and the sites of the
// exit node it locks. The client's own copy can't be trusted: a client could
// pass any value off as the server's. Replaced in tests.
var fetchServerSettings = func(cfg *tunnel.Config, sys *config.SystemConfig) (*lockedServerSettings, error) {
	if cfg.Endpoint == "" || cfg.OrgID == "" || cfg.UserToken == "" {
		logger.Warn("IPC server: StartTunnel without a server session while settings are locked")
		return nil, errLockedSettingsUnavailable
	}
	client := api.NewAPIClient(cfg.Endpoint, cfg.UserToken)
	if sys.SessionCookieName != nil {
		client.SetSessionCookieName(*sys.SessionCookieName)
	}
	settings, err := client.GetMyClientSettings(cfg.OrgID)
	if err != nil {
		logger.Warn("IPC server: could not fetch the client settings from %s: %s", logSafe(cfg.Endpoint), logSafe(err.Error()))
		return nil, errLockedSettingsUnavailable
	}
	locked := &lockedServerSettings{settings: settings}
	id := settings.LockedExitNode()
	if id == 0 {
		return locked, nil
	}
	gateways, err := client.ListGatewayResources(cfg.OrgID)
	if err != nil {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
			// The user may not list exit nodes: the app connects without one
			// then, and so does this.
			logger.Warn("IPC server: the server locks exit node %d, but the user may not look it up; connecting without it", id)
			return locked, nil
		}
		logger.Warn("IPC server: could not look up the locked exit node %d: %s", id, logSafe(err.Error()))
		return nil, errLockedSettingsUnavailable
	}
	for _, g := range gateways {
		if g.SiteResourceID != id {
			continue
		}
		if g.Enabled && len(g.SiteIDs) > 0 {
			locked.exitNodeResourceID, locked.exitNodeSiteIDs = id, slices.Clone(g.SiteIDs)
			return locked, nil
		}
		break
	}
	// As the app does (resolveSavedExitNode): a node that can't be used is
	// skipped.
	logger.Warn("IPC server: the locked exit node %d is disabled, has no sites or no longer exists; connecting without it", id)
	return locked, nil
}

// applyLockedExitNode replaces the client's exit node with the one the
// server locks, if it locks one. Otherwise the user's own choice stays: it
// is part of what a locked user may still set.
func applyLockedExitNode(cfg *tunnel.Config, server *lockedServerSettings) {
	if server == nil || server.settings.LockedExitNode() == 0 {
		return
	}
	cfg.GatewaySiteResourceId = server.exitNodeResourceID
	cfg.GatewaySiteIds = slices.Clone(server.exitNodeSiteIDs)
}

// applyLockedTunnelSettings sets cfg's settings to what
// config.EffectiveSettings resolves with machine as the only config layer (a
// locked user's own settings don't apply), then server's on top.
func applyLockedTunnelSettings(cfg *tunnel.Config, machine *config.Config, server *config.ClientSettings) {
	dnsOverride := config.DefaultDNSOverride
	if machine.DNSOverride != nil {
		dnsOverride = *machine.DNSOverride
	}
	dnsTunnel := config.DefaultDNSTunnel
	if machine.DNSTunnel != nil {
		dnsTunnel = *machine.DNSTunnel
	}
	var primary, secondary string
	if machine.PrimaryDNS != nil {
		primary = *machine.PrimaryDNS
	}
	if machine.SecondaryDNS != nil {
		secondary = *machine.SecondaryDNS
	}
	matchDomains := machine.MatchDomains
	mtu := config.DefaultMTU
	if machine.MTU != nil && *machine.MTU > 0 {
		mtu = *machine.MTU
	}
	var preferLocalRoutes, exitNodeTakesPrecedence bool
	if machine.PreferLocalRoutes != nil {
		preferLocalRoutes = *machine.PreferLocalRoutes
	}
	if machine.ExitNodeTakesPrecedence != nil {
		exitNodeTakesPrecedence = *machine.ExitNodeTakesPrecedence
	}

	if org, ok := machine.Orgs[cfg.OrgID]; ok {
		if org.DNSOverride != nil {
			dnsOverride = *org.DNSOverride
		}
		if org.DNSTunnel != nil {
			dnsTunnel = *org.DNSTunnel
		}
		if org.PrimaryDNS != nil {
			primary = *org.PrimaryDNS
		}
		if org.SecondaryDNS != nil {
			secondary = *org.SecondaryDNS
		}
		if len(org.MatchDomains) > 0 {
			matchDomains = org.MatchDomains
		}
		if org.MTU != nil {
			mtu = *org.MTU
		}
		if org.PreferLocalRoutes != nil {
			preferLocalRoutes = *org.PreferLocalRoutes
		}
		if org.ExitNodeTakesPrecedence != nil {
			exitNodeTakesPrecedence = *org.ExitNodeTakesPrecedence
		}
	}

	if server != nil {
		if server.OverrideDNS != nil {
			dnsOverride = *server.OverrideDNS
		}
		if server.TunnelDNS != nil {
			dnsTunnel = *server.TunnelDNS
		}
		if server.ManagesUpstreamDNS() {
			primary, secondary = ipOrEmpty(server.PrimaryDNS), ipOrEmpty(server.SecondaryDNS)
		}
		if len(server.MatchDomains) > 0 {
			matchDomains = server.MatchDomains
		}
		if server.MTU != nil && *server.MTU >= config.MinMTU && *server.MTU <= config.MaxMTU {
			mtu = *server.MTU
		}
		if server.PreferLocalRoutes != nil {
			preferLocalRoutes = *server.PreferLocalRoutes
		}
		if server.ExitNodeTakesPrecedence != nil {
			exitNodeTakesPrecedence = *server.ExitNodeTakesPrecedence
		}
	}

	upstream := []string{}
	if primary != "" {
		upstream = append(upstream, primary+":53")
	}
	if secondary != "" {
		upstream = append(upstream, secondary+":53")
	}
	cfg.OverrideDNS = dnsOverride
	cfg.TunnelDNS = dnsTunnel
	cfg.UpstreamDNS = upstream
	cfg.MatchDomains = slices.Clone(matchDomains)
	cfg.MTU = mtu
	cfg.PreferLocalRoutes = preferLocalRoutes
	cfg.ExitNodeTakesPrecedence = exitNodeTakesPrecedence
}

// ipOrEmpty is v when it is an IP address, else "": the server's upstream
// DNS is used only when it is one, as the app does.
func ipOrEmpty(v string) string {
	if net.ParseIP(v) == nil {
		return ""
	}
	return v
}

// clampMTU keeps an MTU within what a tunnel can use; none (0) is the
// default.
func clampMTU(mtu int) int {
	switch {
	case mtu <= 0:
		return config.DefaultMTU
	case mtu < config.MinMTU:
		return config.MinMTU
	case mtu > config.MaxMTU:
		return config.MaxMTU
	}
	return mtu
}

// callerSignedIn reports whether the client's user is still signed in to
// the client's session (on Linux the session is the UID, see
// userKeySessions). When the sessions can't be listed the caller counts as
// signed in, as tunnel owners do.
func (s *ManagerService) callerSignedIn() bool {
	if s.clientUserKey == "" {
		return false
	}
	sessions, ok := userKeySessions(s.clientUserKey, noSession)
	return !ok || slices.Contains(sessions, s.session)
}

// postureCachedWait is how long StartTunnel waits for the device posture
// to be gathered again before it uses the last one (the refresh goes on
// and updates the cache for the next connect).
var postureCachedWait = 1500 * time.Millisecond

// postureUncachedWait is how long StartTunnel waits for a device posture
// when none has been gathered yet, before it refuses the tunnel with
// errPostureUnavailable.
var postureUncachedWait = 10 * time.Second

// postureFreshFor is how long a gathered posture is used as is: a
// reconnect right after a connect (an org switch, Always-On) doesn't
// gather it again.
const postureFreshFor = 30 * time.Second

var (
	postureRefreshLock sync.Mutex
	// postureRefreshDone is closed when the running refresh finishes; nil
	// while none runs.
	postureRefreshDone chan struct{}
	// postureRefreshedAt is when the last refresh finished.
	postureRefreshedAt time.Time
)

// startPostureRefresh starts gathering the device posture into the cache,
// or joins the refresh already running, so concurrent callers (every
// StartTunnel, GetDevicePosture, the 3-hourly refresh) share one. The
// returned channel is closed when it is done.
func startPostureRefresh() <-chan struct{} {
	postureRefreshLock.Lock()
	defer postureRefreshLock.Unlock()
	if postureRefreshDone != nil {
		return postureRefreshDone
	}
	done := make(chan struct{})
	postureRefreshDone = done
	go func() {
		defer func() {
			postureRefreshLock.Lock()
			postureRefreshDone = nil
			postureRefreshedAt = time.Now()
			postureRefreshLock.Unlock()
			close(done)
		}()
		refreshPostureMemory()
	}()
	return done
}

// refreshPostureMemory gathers the device posture. Replaced in tests.
var refreshPostureMemory = fingerprint.RefreshPostureMemory

// cachedDevicePosture returns the last gathered posture. Replaced in tests.
var cachedDevicePosture = fingerprint.CachedDevicePosture

// refreshPosture refreshes the posture cache and waits for it.
func refreshPosture() { <-startPostureRefresh() }

// postureFresh reports whether the last refresh finished within
// postureFreshFor.
func postureFresh() bool {
	postureRefreshLock.Lock()
	defer postureRefreshLock.Unlock()
	return !postureRefreshedAt.IsZero() && time.Since(postureRefreshedAt) < postureFreshFor
}

// refreshStalePosture starts gathering the device posture in the
// background unless the last one is fresh, so a connect soon after (a UI
// just attached) finds a current one.
func refreshStalePosture() {
	if !postureFresh() {
		startPostureRefresh()
	}
}

// currentDevicePosture gathers the device posture again and returns the
// cached snapshot: the new one, or, when gathering takes longer than
// cachedWait, the last one (the refresh goes on and updates the cache).
// With nothing cached yet it waits up to uncachedWait for the refresh, as
// there is nothing else to send, and reports false after that. A posture
// gathered in the last postureFreshFor is used as is.
func currentDevicePosture(cachedWait, uncachedWait time.Duration) (fingerprint.DevicePostureSnapshot, bool) {
	if postureFresh() {
		if snapshot, ok := cachedDevicePosture(); ok {
			return snapshot, true
		}
	}
	done := startPostureRefresh()
	wait := uncachedWait
	if _, ok := cachedDevicePosture(); ok {
		wait = cachedWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		if snapshot, ok := cachedDevicePosture(); ok {
			logger.Info("IPC server: gathering the device posture took over %s; using the last one", wait)
			return snapshot, true
		}
		logger.Warn("IPC server: no device posture gathered after %s", wait)
		return fingerprint.DevicePostureSnapshot{}, false
	}
	return cachedDevicePosture()
}

// startPostureRefresher gathers the device posture now and every 3 hours.
// The manager calls it when it starts (adoptRunningTunnel on Windows,
// startKeepAlive on Linux), so the first StartTunnel finds a posture cached
// instead of waiting for one (over a minute on Windows); IPCServerListen
// calls it too, for a manager started some other way.
func startPostureRefresher() {
	postureRefresherOnce.Do(func() {
		go func() {
			refreshPosture()
			ticker := time.NewTicker(3 * time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				refreshPosture()
			}
		}()
	})
}

func (s *ManagerService) StopTunnel() error {
	name := tunnel.GetTunnelName()
	if name == "" {
		name = tunnel.DefaultTunnelName
	}
	tunnelOwnershipLock.Lock()
	defer tunnelOwnershipLock.Unlock()
	if s.tunnelHeldByOther(name) {
		logger.Warn("IPC server: refusing StopTunnel from session %d: tunnel %q belongs to another session", s.session, name)
		return errTunnelInUse
	}
	// Set up callback to notify on state changes
	tunnel.SetStateChangeCallback(func(state TunnelState) {
		IPCServerNotifyTunnelStateChange(state)
	})

	// Set up callbacks for tunnel service to call install/uninstall
	tunnel.SetInstallTunnelCallback(InstallTunnel)
	tunnel.SetUninstallTunnelCallback(func(name string) error {
		return UninstallTunnel(name)
	})

	err := tunnel.StopTunnel()
	if err != nil {
		return err
	}
	// tunnel.StopTunnel clears its name, so use the one read before.
	activeTunnelsLock.Lock()
	delete(activeTunnels, name)
	activeTunnelsLock.Unlock()
	// Notify UI of initial state change (stopping)
	state := tunnel.GetState()
	IPCServerNotifyTunnelStateChange(state)
	return nil
}

func (s *ManagerService) StopAllTunnels() error {
	tunnel.SetStateChangeCallback(func(state TunnelState) {
		IPCServerNotifyTunnelStateChange(state)
	})
	tunnel.SetInstallTunnelCallback(InstallTunnel)
	tunnel.SetUninstallTunnelCallback(func(name string) error {
		return UninstallTunnel(name)
	})

	// Everyone, administrators included, stops only their own tunnels: the
	// app calls this when it quits, which must not disconnect another user.
	stopSessionTunnels(s.session)
	// And this user's tunnel that the manager has no session for (on
	// Windows, one started before the manager restarted).
	name := tunnel.DefaultTunnelName
	stopTunnelIf(name, func() bool {
		activeTunnelsLock.RLock()
		_, tracked := activeTunnels[name]
		activeTunnelsLock.RUnlock()
		return !tracked && s.clientUserKey != "" && tunnelRunning(name) && runningTunnelOwner(name) == s.clientUserKey
	}, func() { logger.Info("Stopping tunnel %s of %s", name, s.clientUserKey) })
	return nil
}

// stopSessionTunnels stops the tunnels started from a session, so a tunnel
// does not stay connected with a user's credentials after they sign out.
func stopSessionTunnels(session uint32) {
	activeTunnelsLock.RLock()
	tunnelNames := make([]string, 0, len(activeTunnels))
	for name, owner := range activeTunnels {
		if owner == session {
			tunnelNames = append(tunnelNames, name)
		}
	}
	activeTunnelsLock.RUnlock()

	for _, name := range tunnelNames {
		stopTunnelIf(name, func() bool {
			activeTunnelsLock.RLock()
			defer activeTunnelsLock.RUnlock()
			owner, ok := activeTunnels[name]
			return ok && owner == session
		}, func() { logger.Info("Stopping tunnel %s of session %d", name, session) })
	}
}

// stopActiveTunnels stops every tunnel, for an update: the ones the manager
// started and the default tunnel when it runs without a session (one from
// before the manager restarted, see adoptRunningTunnel).
func stopActiveTunnels() {
	activeTunnelsLock.RLock()
	tunnelNames := make([]string, 0, len(activeTunnels))
	for name := range activeTunnels {
		tunnelNames = append(tunnelNames, name)
	}
	activeTunnelsLock.RUnlock()

	name := tunnel.DefaultTunnelName
	stopTunnelIf(name, func() bool {
		activeTunnelsLock.RLock()
		_, tracked := activeTunnels[name]
		activeTunnelsLock.RUnlock()
		return !tracked && tunnelRunning(name)
	}, func() { logger.Info("Stopping tunnel: %s", name) })

	for _, name := range tunnelNames {
		stopTunnelIf(name, func() bool {
			activeTunnelsLock.RLock()
			defer activeTunnelsLock.RUnlock()
			_, ok := activeTunnels[name]
			return ok
		}, func() { logger.Info("Stopping tunnel: %s", name) })
	}
}

// stopTunnelIf stops the tunnel called name if still holds once
// tunnelOwnershipLock is held: the tunnel may have been stopped, or started
// again by someone else, since the caller listed it.
func stopTunnelIf(name string, still func() bool, logStop func()) {
	tunnelOwnershipLock.Lock()
	defer tunnelOwnershipLock.Unlock()
	if !still() {
		return
	}
	logStop()
	if err := UninstallTunnel(name); err != nil {
		logger.Error("Failed to stop tunnel %s: %v", name, err)
		return
	}
	activeTunnelsLock.Lock()
	delete(activeTunnels, name)
	activeTunnelsLock.Unlock()
	if tunnel.GetTunnelName() == name {
		tunnel.SetState(tunnel.StateStopped)
	}
	IPCServerNotifyTunnelStateChange(tunnel.StateStopped)
}

func (s *ManagerService) GetUserSecrets(userID string) (secretstore.UserSecrets, error) {
	if s.clientUserKey == "" {
		logger.Error("IPC server: GetUserSecrets() clientUserKey empty (userId=%s)", userID)
		return secretstore.UserSecrets{}, errors.New("manager IPC client is not bound to a windows user")
	}
	secrets, err := secretStore.Load(s.clientUserKey, userID)
	if err != nil {
		logger.Error("IPC server: GetUserSecrets() failed (userId=%s): %v", userID, err)
		return secrets, err
	}
	logger.Debug("IPC server: GetUserSecrets (userId=%s, hasSessionToken=%v, hasOlmId=%v, hasOlmSecret=%v)",
		userID, secrets.SessionToken != "", secrets.OlmId != "", secrets.OlmSecret != "")
	return secrets, err
}

func (s *ManagerService) SaveUserSecrets(userID string, update secretstore.SecretsUpdate) error {
	if s.clientUserKey == "" {
		return errors.New("manager IPC client is not bound to a windows user")
	}
	err := secretStore.Save(s.clientUserKey, userID, update)
	if err != nil {
		logger.Error("IPC server: SaveUserSecrets() failed (userId=%s): %v", userID, err)
	}
	return err
}

func (s *ManagerService) DeleteUserSecrets(userID string, flags secretstore.DeleteSecretsFlags) error {
	if s.clientUserKey == "" {
		return errors.New("manager IPC client is not bound to a windows user")
	}
	err := secretStore.Delete(s.clientUserKey, userID, flags)
	return err
}

func (s *ManagerService) GetDevicePosture() (fingerprint.DevicePostureSnapshot, error) {
	snapshot, ok := fingerprint.CachedDevicePosture()
	if !ok {
		logger.Debug("IPC server: GetDevicePosture() cache miss, refreshing")
		refreshPosture()
		snapshot, ok = fingerprint.CachedDevicePosture()
	}
	if !ok {
		return fingerprint.DevicePostureSnapshot{}, errors.New("device posture cache is not available")
	}
	// The UI only needs the hashed platform fingerprint. Don't hand any local
	// user the raw serial number, which Linux keeps root-only.
	if snapshot.Fingerprint != nil {
		snapshot.Fingerprint = maps.Clone(snapshot.Fingerprint)
		delete(snapshot.Fingerprint, "serialNumber")
	}
	return snapshot, nil
}

func (s *ManagerService) ServeConn(reader io.Reader, writer io.Writer) {
	decoder := gob.NewDecoder(reader)
	encoder := gob.NewEncoder(writer)
	for {
		var methodType MethodType
		err := decoder.Decode(&methodType)
		if err != nil {
			logger.Debug("IPC server: ServeConn decode method type failed: %v", err)
			return
		}
		switch methodType {
		case QuitMethodType:
			var stopTunnelsOnQuit bool
			err := decoder.Decode(&stopTunnelsOnQuit)
			if err != nil {
				return
			}
			alreadyQuit, retErr := s.Quit(stopTunnelsOnQuit)
			err = encoder.Encode(alreadyQuit)
			if err != nil {
				return
			}
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case UpdateStateMethodType:
			updateState := s.UpdateState()
			err = encoder.Encode(updateState)
			if err != nil {
				return
			}
		case SetAlwaysOnMethodType:
			var enabled bool
			err := decoder.Decode(&enabled)
			if err != nil {
				return
			}
			s.SetAlwaysOn(enabled)
		case AlwaysOnEnabledMethodType:
			err = encoder.Encode(s.AlwaysOnEnabled())
			if err != nil {
				return
			}
		case CheckForUpdatesMethodType:
			state, retErr := s.CheckForUpdates()
			err = encoder.Encode(state)
			if err != nil {
				return
			}
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case AutoDownloadUpdatesTurnedOnMethodType:
			s.AutoDownloadUpdatesTurnedOn()
		case UpdateVersionMethodType:
			err = encoder.Encode(s.UpdateVersion())
			if err != nil {
				return
			}
		case UpdateMethodType:
			s.Update()
		case StartTunnelMethodType:
			var config tunnel.Config
			err := decoder.Decode(&config)
			if err != nil {
				return
			}
			retErr := s.StartTunnel(config)
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case StopTunnelMethodType:
			retErr := s.StopTunnel()
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case StopAllTunnelsMethodType:
			retErr := s.StopAllTunnels()
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case IsCLIInstalledMethodType:
			installed := s.IsCLIInstalled()
			err = encoder.Encode(installed)
			if err != nil {
				return
			}
		case InstallCLIMethodType:
			retErr := s.InstallCLI()
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case GetUserSecretsMethodType:
			var userID string
			err := decoder.Decode(&userID)
			if err != nil {
				return
			}
			secrets, retErr := s.GetUserSecrets(userID)
			err = encoder.Encode(secrets)
			if err != nil {
				return
			}
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case SaveUserSecretsMethodType:
			var userID string
			var update secretstore.SecretsUpdate
			err := decoder.Decode(&userID)
			if err != nil {
				return
			}
			err = decoder.Decode(&update)
			if err != nil {
				return
			}
			retErr := s.SaveUserSecrets(userID, update)
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case DeleteUserSecretsMethodType:
			var userID string
			var flags secretstore.DeleteSecretsFlags
			err := decoder.Decode(&userID)
			if err != nil {
				return
			}
			err = decoder.Decode(&flags)
			if err != nil {
				return
			}
			retErr := s.DeleteUserSecrets(userID, flags)
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		case GetDevicePostureMethodType:
			snapshot, retErr := s.GetDevicePosture()
			err = encoder.Encode(snapshot)
			if err != nil {
				return
			}
			err = encoder.Encode(errToString(retErr))
			if err != nil {
				return
			}
		default:
			logger.Error("IPC server: ServeConn unknown method type %d, closing connection", methodType)
			return
		}
	}
}

// IPCServerListen serves one UI's IPC connection in the background. session
// is the UI's Windows session ID, or its UID on Linux. The returned channel
// is closed once the UI disconnects.
func IPCServerListen(reader, writer, events *os.File, elevatedToken userToken, clientUserKey string, session uint32) <-chan struct{} {
	startPostureRefresher()
	// A UI that attaches is likely to connect soon: have a current posture
	// ready so StartTunnel needn't wait for one.
	refreshStalePosture()

	service := &ManagerService{
		events:        events,
		elevatedToken: elevatedToken,
		clientUserKey: clientUserKey,
		session:       session,
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		managerServicesLock.Lock()
		managerServices[service] = true
		managerServicesLock.Unlock()
		service.ServeConn(reader, writer)
		managerServicesLock.Lock()
		service.eventLock.Lock()
		service.events = nil
		service.eventLock.Unlock()
		delete(managerServices, service)
		managerServicesLock.Unlock()
	}()
	return done
}

func notifyAll(notificationType NotificationType, adminOnly bool, ifaces ...any) {
	notifySessions(notificationType, func(m *ManagerService) bool {
		return !adminOnly || m.elevatedToken != 0
	}, ifaces...)
}

// notifySessions sends a notification to the attached UIs that want accepts.
func notifySessions(notificationType NotificationType, want func(*ManagerService) bool, ifaces ...any) {
	if len(managerServices) == 0 {
		return
	}

	var buf bytes.Buffer
	encoder := gob.NewEncoder(&buf)
	err := encoder.Encode(notificationType)
	if err != nil {
		return
	}
	for _, iface := range ifaces {
		err = encoder.Encode(iface)
		if err != nil {
			return
		}
	}

	managerServicesLock.RLock()
	for m := range managerServices {
		if !want(m) {
			continue
		}
		m.queueEvent(buf.Bytes())
	}
	managerServicesLock.RUnlock()
}

// queueEvent sends an encoded notification to this UI without blocking the
// caller. Notifications are written in the order they were queued.
func (m *ManagerService) queueEvent(b []byte) {
	m.eventQueueLock.Lock()
	m.eventQueue = append(m.eventQueue, b)
	if m.eventSending {
		m.eventQueueLock.Unlock()
		return
	}
	m.eventSending = true
	m.eventQueueLock.Unlock()
	go m.sendQueuedEvents()
}

func (m *ManagerService) sendQueuedEvents() {
	for {
		m.eventQueueLock.Lock()
		if len(m.eventQueue) == 0 {
			m.eventQueue = nil
			m.eventSending = false
			m.eventQueueLock.Unlock()
			return
		}
		b := m.eventQueue[0]
		m.eventQueue = m.eventQueue[1:]
		m.eventQueueLock.Unlock()

		m.eventLock.Lock()
		if m.events != nil {
			m.events.SetWriteDeadline(time.Now().Add(time.Second))
			m.events.Write(b)
		}
		m.eventLock.Unlock()
	}
}

func errToString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func IPCServerNotifyUpdateFound(state UpdateState) {
	notifyAll(UpdateFoundNotificationType, false, state)
}

func IPCServerNotifyUpdateProgress(dp updater.DownloadProgress) {
	notifyAll(UpdateProgressNotificationType, false, dp.Activity, dp.BytesDownloaded, dp.BytesTotal, errToString(dp.Error), dp.Complete)
}

// IPCServerNotifyUIAction sends a UI action only to the UIs of sessionID;
// other users' UIs have no business seeing it.
func IPCServerNotifyUIAction(sessionID uint32, action UIAction) {
	notifySessions(UIActionNotificationType, func(m *ManagerService) bool { return m.session == sessionID }, sessionID, action)
}

func IPCServerNotifyManagerStopping() {
	notifyAll(ManagerStoppingNotificationType, false)
	time.Sleep(time.Millisecond * 200)
}

func IPCServerNotifyTunnelStateChange(state TunnelState) {
	notifyAll(TunnelStateChangeNotificationType, false, state)
}
