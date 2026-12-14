package managers

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"slices"
	"sync"
	"time"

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
	// The tunnel settings come from the client too. While the machine config
	// sets userSettingsDisabled they must be the machine's (and the
	// server's), not whatever a client sends over IPC. Before the lock: it
	// may ask the server.
	enforceMachineTunnelSettings(&config)

	tunnelOwnershipLock.Lock()
	defer tunnelOwnershipLock.Unlock()
	if s.tunnelHeldByOther(config.Name) {
		logger.Warn("IPC server: refusing StartTunnel from session %d: tunnel %q belongs to another session", s.session, config.Name)
		return errTunnelInUse
	}
	snapshot, ok := fingerprint.CachedDevicePosture()
	if !ok {
		logger.Debug("IPC server: StartTunnel device posture cache miss, refreshing")
		fingerprint.RefreshPostureMemory()
		snapshot, ok = fingerprint.CachedDevicePosture()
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
func enforceMachineTunnelSettings(cfg *tunnel.Config) {
	if sys := config.LoadSystemConfig(); sys.UserSettingsDisabled != nil && *sys.UserSettingsDisabled {
		server := fetchServerSettingsWithin(cfg, sys, serverSettingsTimeout)
		applyLockedTunnelSettings(cfg, &sys.Config, server)
	}
	cfg.MTU = clampMTU(cfg.MTU)
}

// serverSettingsTimeout is how long StartTunnel waits for the server's
// client settings. The UI waits on StartTunnel with every other IPC call
// held, so a slow server can't hold it for the API client's 30 seconds.
var serverSettingsTimeout = 5 * time.Second

// fetchServerSettingsWithin is fetchServerSettings, giving up after timeout:
// then no server settings are used, so the machine's values hold. A request
// still running then ends on its own, at the API client's timeout.
func fetchServerSettingsWithin(cfg *tunnel.Config, sys *config.SystemConfig, timeout time.Duration) *config.ClientSettings {
	// The fetch gets its own copy: StartTunnel goes on changing cfg if the
	// fetch outlasts the timeout.
	fetchCfg := *cfg
	done := make(chan *config.ClientSettings, 1)
	go func() { done <- fetchServerSettings(&fetchCfg, sys) }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case settings := <-done:
		return settings
	case <-timer.C:
		logger.Warn("IPC server: the server's client settings took over %s; using the machine's", timeout)
		return nil
	}
}

// fetchServerSettings asks the tunnel's server for the settings it manages
// for the user, as the app does before it connects. The client's own copy
// can't be trusted: a client could pass any value off as the server's. When
// the server can't be asked, none are used, so the machine's values hold.
// Replaced in tests.
var fetchServerSettings = func(cfg *tunnel.Config, sys *config.SystemConfig) *config.ClientSettings {
	if cfg.Endpoint == "" || cfg.OrgID == "" || cfg.UserToken == "" {
		return nil
	}
	client := api.NewAPIClient(cfg.Endpoint, cfg.UserToken)
	if sys.SessionCookieName != nil {
		client.SetSessionCookieName(*sys.SessionCookieName)
	}
	settings, err := client.GetMyClientSettings(cfg.OrgID)
	if err != nil {
		logger.Warn("IPC server: could not fetch the server's client settings; using the machine's: %v", err)
		return nil
	}
	return settings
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
		fingerprint.RefreshPostureMemory()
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
	postureRefresherOnce.Do(func() {
		go func() {
			fingerprint.RefreshPostureMemory()
			ticker := time.NewTicker(3 * time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				fingerprint.RefreshPostureMemory()
			}
		}()
	})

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
