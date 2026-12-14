package ui

import (
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/drop"
	"github.com/t1nk333r/drivetek-connect-desktop/managers"
)

const (
	minMTU = 576
	maxMTU = 9000
)

// Settings is the form shared by the General and Connection tabs. The tunnel
// settings are what the current org actually uses, so they aren't always the
// values for all organizations.
type Settings struct {
	OpenAtLogin             bool   `json:"openAtLogin"`
	AutoConnect             bool   `json:"autoConnect"`
	DNSOverride             bool   `json:"dnsOverride"`
	DNSTunnel               bool   `json:"dnsTunnel"`
	PrimaryDNS              string `json:"primaryDns"`
	SecondaryDNS            string `json:"secondaryDns"`
	MTU                     string `json:"mtu"`
	ExitNodeTakesPrecedence bool   `json:"exitNodeTakesPrecedence"`
	// AutoDownloadUpdates downloads updates silently and installs them the next
	// time Drivetek Connect quits or starts. It is an application setting, so always global.
	AutoDownloadUpdates bool `json:"autoDownloadUpdates"`
	// AutoDownloadUpdatesUnavailable explains why this copy can't install updates
	// itself (Linux AUR and hand-installed builds); empty when it can.
	AutoDownloadUpdatesUnavailable string `json:"autoDownloadUpdatesUnavailable"`
	// ShowResources lists the private resources the user can reach in the tray
	// popup. An application setting, so always global.
	ShowResources bool `json:"showResources"`
	// DropEnabled turns on Drop (sending and receiving files through the
	// org's drop server). DropInbox is this device's inbox name, "" for
	// DropInboxDefault (from the host name). DropStatus says whether the
	// current org has Drop. All application settings.
	DropEnabled      bool   `json:"dropEnabled"`
	DropInbox        string `json:"dropInbox"`
	DropInboxDefault string `json:"dropInboxDefault"`
	DropStatus       string `json:"dropStatus"`
	// Disabled is set when an administrator has turned off user settings.
	Disabled bool `json:"disabled"`
	// OrgName is the current org, empty if there is none.
	OrgName string `json:"orgName"`
	// OrgMode is set when the current org has its own settings, so tunnel changes
	// are saved only for it.
	OrgMode bool `json:"orgMode"`
	// Managed lists the fields above that the org's server sets, by JSON name.
	Managed []string `json:"managed"`
}

// SettingsOpened is sent to the settings window each time it is shown.
type SettingsOpened struct {
	Tab      int      `json:"tab"`
	Settings Settings `json:"settings"`
	// Login, when set, opens the add-account sheet on the Accounts tab.
	Login *LoginRequest `json:"login"`
}

// currentOrgInfo returns the current org's ID and name, or "" for both.
func currentOrgInfo() (string, string) {
	if authManager == nil {
		return "", ""
	}
	if org := authManager.CurrentOrg(); org != nil {
		return org.Id, org.Name
	}
	return "", ""
}

// cachedServerSettings returns the server settings last fetched for orgID.
func cachedServerSettings(orgID string) *config.ClientSettings {
	if accountManager == nil || orgID == "" {
		return nil
	}
	active, err := accountManager.ActiveAccount()
	if err != nil {
		return nil
	}
	return accountManager.GetServerSettings(active.UserID, orgID)
}

// fetchServerSettings fetches the settings the org's server manages and records
// them on the account. If the server can't be reached the last fetched settings
// keep applying.
func fetchServerSettings(orgID string) *config.ClientSettings {
	if apiClient == nil || accountManager == nil {
		return nil
	}
	settings, err := apiClient.GetMyClientSettings(orgID)
	if err != nil {
		logger.Warn("Could not fetch client settings from the server: %v", err)
		return cachedServerSettings(orgID)
	}
	active, err := accountManager.ActiveAccount()
	if err != nil {
		return settings
	}
	if err := accountManager.SetServerSettings(active.UserID, orgID, settings); err != nil {
		logger.Warn("Could not save client settings: %v", err)
	}
	return settings
}

// emitSettings sends the current settings to the settings window and
// refreshes the tray, which shows some of them (e.g. a locked exit node).
func emitSettings() {
	settingsWindowMu.Lock()
	defer settingsWindowMu.Unlock()
	if settingsWindow != nil {
		settingsWindow.EmitEvent("settings:changed", currentSettings())
	}
	publish()
}

// refreshServerSettings re-fetches the server's settings and returns the
// settings to show. The frontend asks for this when the settings window opens
// or the Connection tab is selected, and uses the return value rather than an
// event, which it could miss while the window is still loading.
func refreshServerSettings() Settings {
	if orgID, _ := currentOrgInfo(); orgID != "" {
		fetchServerSettings(orgID)
		publish()
	}
	return currentSettings()
}

// serverSettingsPollInterval is how often the server's settings are re-fetched
// while the Connection tab is on screen.
const serverSettingsPollInterval = 10 * time.Second

var (
	settingsPollMu sync.Mutex
	// settingsTabActive is set while the Connection tab is the selected tab.
	settingsTabActive bool
	// settingsPollQuit stops the poll; nil while it isn't running.
	settingsPollQuit chan struct{}
)

// setConnectionTabActive records whether the Connection tab is the selected
// tab of the settings window.
func setConnectionTabActive(active bool) {
	settingsPollMu.Lock()
	settingsTabActive = active
	settingsPollMu.Unlock()
	updateServerSettingsPolling()
}

// updateServerSettingsPolling starts or stops the poll so it runs only while
// the settings window is shown on the Connection tab. Call it whenever
// either changes.
func updateServerSettingsPolling() {
	settingsPollMu.Lock()
	defer settingsPollMu.Unlock()
	want := settingsTabActive && settingsWindowVisible.Load()
	switch {
	case want && settingsPollQuit == nil:
		settingsPollQuit = make(chan struct{})
		go pollServerSettings(settingsPollQuit)
	case !want && settingsPollQuit != nil:
		close(settingsPollQuit)
		settingsPollQuit = nil
	}
}

// pollServerSettings re-fetches the server's settings until quit is closed and
// shows them when they change. The frontend fetches them itself when the window
// opens or the tab is selected.
func pollServerSettings(quit <-chan struct{}) {
	ticker := time.NewTicker(serverSettingsPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-quit:
			return
		case <-ticker.C:
		}
		orgID, _ := currentOrgInfo()
		if orgID == "" {
			continue
		}
		before := currentSettings()
		fetchServerSettings(orgID)
		if !reflect.DeepEqual(before, currentSettings()) {
			emitSettings()
		}
	}
}

func managedFields(server *config.ClientSettings) []string {
	managed := []string{}
	if server == nil {
		return managed
	}
	if server.OverrideDNS != nil {
		managed = append(managed, "dnsOverride")
	}
	if server.TunnelDNS != nil {
		managed = append(managed, "dnsTunnel")
	}
	if server.ManagesUpstreamDNS() {
		managed = append(managed, "primaryDns", "secondaryDns")
	}
	if server.MTU != nil && *server.MTU >= config.MinMTU && *server.MTU <= config.MaxMTU {
		// An out-of-range server MTU is ignored, so the user's value applies.
		managed = append(managed, "mtu")
	}
	if server.ExitNodeTakesPrecedence != nil {
		managed = append(managed, "exitNodeTakesPrecedence")
	}
	return managed
}

func currentSettings() Settings {
	if configManager == nil {
		return Settings{MTU: "1280", Managed: []string{}}
	}
	cm := configManager
	orgID, orgName := currentOrgInfo()
	server := cachedServerSettings(orgID)
	effective := cm.EffectiveSettings(orgID, server)
	return Settings{
		OpenAtLogin:                    cm.GetOpenUIAtLogin() || cm.GetAutoConnectAtLogin(),
		AutoConnect:                    cm.GetAutoConnectAtLogin(),
		DNSOverride:                    effective.DNSOverride,
		DNSTunnel:                      effective.DNSTunnel,
		PrimaryDNS:                     effective.PrimaryDNS,
		SecondaryDNS:                   effective.SecondaryDNS,
		MTU:                            strconv.Itoa(effective.MTU),
		ExitNodeTakesPrecedence:        effective.ExitNodeTakesPrecedence,
		AutoDownloadUpdates:            cm.GetAutoDownloadUpdates(),
		AutoDownloadUpdatesUnavailable: autoDownloadUpdatesUnavailable(),
		ShowResources:                  cm.GetShowResourcesInMenu(),
		DropEnabled:                    cm.GetDropEnabled(),
		DropInbox:                      cm.GetDropInbox(),
		DropInboxDefault:               dropDefaultInbox(),
		DropStatus:                     dropStatusText(),
		Disabled:                       cm.GetUserSettingsDisabled(),
		OrgName:                        orgName,
		OrgMode:                        cm.GetOrgConfig(orgID).HasOwnSettings(),
		Managed:                        managedFields(server),
	}
}

func isValidIPAddress(ip string) bool {
	return net.ParseIP(ip) != nil
}

// SettingsResult is the outcome of applying a settings change. On a
// validation error nothing is saved and Field names the invalid field
// ("mtu", "primaryDns" or "secondaryDns") so the sheet can show Error inline.
type SettingsResult struct {
	Settings Settings `json:"settings"`
	Field    string   `json:"field"`
	Error    string   `json:"error"`
}

// tunnelChanges returns what changed between the shown and submitted forms. Only
// real changes are saved: the form shows the org's effective values, which must
// not be copied into the global settings. Managed settings can't be changed.
func tunnelChanges(prev, form Settings, mtu int, primaryDNS, secondaryDNS string) config.OrgConfig {
	managed := func(field string) bool { return slices.Contains(prev.Managed, field) }

	var changes config.OrgConfig
	if form.DNSOverride != prev.DNSOverride && !managed("dnsOverride") {
		changes.DNSOverride = &form.DNSOverride
	}
	if form.DNSTunnel != prev.DNSTunnel && !managed("dnsTunnel") {
		changes.DNSTunnel = &form.DNSTunnel
	}
	if primaryDNS != prev.PrimaryDNS && !managed("primaryDns") {
		changes.PrimaryDNS = &primaryDNS
	}
	if secondaryDNS != prev.SecondaryDNS && !managed("secondaryDns") {
		changes.SecondaryDNS = &secondaryDNS
	}
	if strconv.Itoa(mtu) != prev.MTU && !managed("mtu") {
		changes.MTU = &mtu
	}
	if form.ExitNodeTakesPrecedence != prev.ExitNodeTakesPrecedence && !managed("exitNodeTakesPrecedence") {
		changes.ExitNodeTakesPrecedence = &form.ExitNodeTakesPrecedence
	}
	return changes
}

// applyGlobalChanges writes tunnel changes to the global settings.
func applyGlobalChanges(cfg *config.Config, changes config.OrgConfig) {
	emptyToNil := func(value *string) *string {
		if *value == "" {
			return nil
		}
		return value
	}

	if changes.DNSOverride != nil {
		cfg.DNSOverride = changes.DNSOverride
	}
	if changes.DNSTunnel != nil {
		cfg.DNSTunnel = changes.DNSTunnel
	}
	if changes.PrimaryDNS != nil {
		cfg.PrimaryDNS = emptyToNil(changes.PrimaryDNS)
	}
	if changes.SecondaryDNS != nil {
		cfg.SecondaryDNS = emptyToNil(changes.SecondaryDNS)
	}
	if changes.MTU != nil {
		cfg.MTU = changes.MTU
	}
	if changes.ExitNodeTakesPrecedence != nil {
		cfg.ExitNodeTakesPrecedence = changes.ExitNodeTakesPrecedence
	}
}

// applySettings validates and saves the form. Settings apply as soon as they
// change, like the macOS app. Tunnel changes go to the current org's own
// settings if it has them, otherwise to the ones for all organizations. Start at
// login, connect at start and updates are application settings, so they're
// always saved for all organizations.
func applySettings(form Settings) SettingsResult {
	if configManager == nil || configManager.GetUserSettingsDisabled() {
		return SettingsResult{Settings: currentSettings()}
	}

	openAtLogin := form.OpenAtLogin || form.AutoConnect
	primaryDNS := strings.TrimSpace(form.PrimaryDNS)
	secondaryDNS := strings.TrimSpace(form.SecondaryDNS)
	mtuText := strings.TrimSpace(form.MTU)

	invalid := func(field, message string) SettingsResult {
		return SettingsResult{Settings: currentSettings(), Field: field, Error: message}
	}
	// What the server manages isn't saved (tunnelChanges), so it isn't
	// checked either: a value the server sets must not block every save.
	prev := currentSettings()
	managed := func(field string) bool { return slices.Contains(prev.Managed, field) }
	mtu, err := strconv.Atoi(mtuText)
	if !managed("mtu") && (mtuText == "" || err != nil || mtu < minMTU || mtu > maxMTU) {
		return invalid("mtu", fmt.Sprintf("Enter an integer between %d and %d (e.g., 1280)", minMTU, maxMTU))
	}
	if !managed("primaryDns") && primaryDNS != "" && !isValidIPAddress(primaryDNS) {
		return invalid("primaryDns", "Enter an IP address for the DNS server (e.g., 1.1.1.1)")
	}
	if !managed("secondaryDns") && secondaryDNS != "" && !isValidIPAddress(secondaryDNS) {
		return invalid("secondaryDns", "Enter an IP address for the DNS server (e.g., 1.1.1.1)")
	}
	dropInbox := strings.TrimSpace(form.DropInbox)
	if dropInbox != "" && drop.InboxName(dropInbox) != dropInbox {
		return invalid("dropInbox", "Use lowercase letters, digits, dots, dashes and underscores (e.g., laptop)")
	}
	if dropInbox == dropDefaultInbox() {
		dropInbox = ""
	}

	changes := tunnelChanges(prev, form, mtu, primaryDNS, secondaryDNS)
	orgID, _ := currentOrgInfo()
	saveToOrg := orgID != "" && configManager.GetOrgConfig(orgID).HasOwnSettings()

	// Only what the form changes is set: setting a value the user left alone
	// would pin it in the user file, and a later change to the machine
	// config would no longer reach them.
	autoConnect := form.AutoConnect
	autoConnectChanged := autoConnect != configManager.GetAutoConnectAtLogin()
	openUIAtLogin := configManager.GetOpenUIAtLogin()
	// Open at login shows as on while connect at start is; keep it on when
	// connect at start is turned off with it still checked.
	openAtLoginChanged := openAtLogin != (openUIAtLogin || configManager.GetAutoConnectAtLogin()) ||
		(!autoConnect && openAtLogin != openUIAtLogin)
	autoDownloadUpdates := form.AutoDownloadUpdates
	autoDownloadUpdatesChanged := autoDownloadUpdatesUnavailable() == "" && autoDownloadUpdates != configManager.GetAutoDownloadUpdates()
	turnedOnAutoDownloadUpdates := autoDownloadUpdatesChanged && autoDownloadUpdates
	resourcesToggled := form.ShowResources != configManager.GetShowResourcesInMenu()
	showResources := form.ShowResources
	dropEnabledChanged := form.DropEnabled != configManager.GetDropEnabled()
	dropEnabled := form.DropEnabled
	dropInboxChanged := dropInbox != configManager.GetDropInbox()
	dropChanged := dropEnabledChanged || dropInboxChanged

	// Applied to the config as it is when saved, so a change made meanwhile
	// (a tray toggle) isn't undone.
	saved := configManager.Update(func(cfg *config.Config) {
		if resourcesToggled {
			cfg.ShowResourcesInMenu = &showResources
		}
		if dropEnabledChanged {
			cfg.DropEnabled = &dropEnabled
		}
		if dropInboxChanged {
			cfg.DropInbox = nil
			if dropInbox != "" {
				cfg.DropInbox = &dropInbox
			}
		}
		if autoConnectChanged {
			cfg.AutoConnectAtLogin = &autoConnect
		}
		if openAtLoginChanged {
			cfg.OpenUIAtLogin = &openAtLogin
		}
		if autoDownloadUpdatesChanged {
			cfg.AutoDownloadUpdatesEnabled = &autoDownloadUpdates
		}
		if !saveToOrg {
			applyGlobalChanges(cfg, changes)
		}
	})
	if saved && saveToOrg && !changes.IsEmpty() {
		saved = configManager.UpdateOrgConfig(orgID, changes)
	}
	if !saved {
		showError(settingsWindowOrNil(), "Save Failed", "Failed to save settings. Please try again.")
	}
	// Show or hide the tray popup's Resources section.
	if resourcesToggled {
		publish()
	}
	// Start or stop Drop, or move to the new inbox, now.
	if dropChanged {
		dropRefreshSoon()
	}
	// Download an available update now instead of at the manager's next check.
	if turnedOnAutoDownloadUpdates {
		if err := managers.IPCClientAutoDownloadUpdatesTurnedOn(); err != nil {
			logger.Error("Failed to notify manager of automatic update downloads: %v", err)
		}
	}
	return SettingsResult{Settings: currentSettings()}
}

// useOwnOrgSettings gives the current org its own settings, starting as a copy
// of the ones for all organizations, so nothing it uses changes until they're
// edited.
func useOwnOrgSettings() Settings {
	if configManager == nil || configManager.GetUserSettingsDisabled() {
		return currentSettings()
	}
	if orgID, _ := currentOrgInfo(); orgID != "" && !configManager.GiveOrgOwnSettings(orgID) {
		showError(settingsWindowOrNil(), "Save Failed", "Failed to save settings. Please try again.")
	}
	return currentSettings()
}

// refreshSettingsForCurrentOrg fetches the current org's server settings and
// sends the settings to the settings window. Call it after the account or org
// changes: the window otherwise keeps showing the previous org, and the poll
// only sends changes to the server's settings, not to which org is current.
func refreshSettingsForCurrentOrg() {
	if orgID, _ := currentOrgInfo(); orgID != "" {
		fetchServerSettings(orgID)
	}
	emitSettings()
}

// resetOrgSettings makes the current org use the settings for all organizations
// again.
func resetOrgSettings() Settings {
	if configManager == nil || configManager.GetUserSettingsDisabled() {
		return currentSettings()
	}
	if orgID, _ := currentOrgInfo(); orgID != "" && !configManager.ResetOrgConfig(orgID) {
		showError(settingsWindowOrNil(), "Save Failed", "Failed to save settings. Please try again.")
	}
	return currentSettings()
}
