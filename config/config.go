package config

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fosrl/newt/logger"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

const (
	// AppName is the name people see; AppID names the Windows services and the
	// ProgramData and AppData directories.
	AppName                             = "Drivetek Connect"
	AppID                               = "DrivetekConnect"
	DefaultHostname                     = "https://p.aloqaili.xyz" // Drivetek's server
	ConfigFileName                      = "drivetek-connect.json"
	LogLevel                            = "info"
	DefaultDNSOverride                  = true
	DefaultDNSTunnel                    = false
	DefaultMTU                          = 1280
	DefaultAutoUpdateChecksEnabled      = true
	DefaultCheckForUpdatesButtonEnabled = true
	DefaultAutoDownloadUpdatesEnabled   = false
	DefaultUpdateCheckIntervalSeconds   = 86400
	MinUpdateCheckIntervalSeconds       = 3600

	// DefaultAlwaysOn is Always-On for a user who never turned it off
	// (Drivetek; upstream has none). Only the Linux daemon uses it: it keeps
	// such a user's tunnel up whenever they are signed in to the desktop.
	DefaultAlwaysOn = true
)

// Config represents the per-user application configuration, ConfigFileName in
// UserDataDir: %LOCALAPPDATA%\DrivetekConnect (or %APPDATA% as a fallback) on
// Windows, ~/.config/drivetek-connect-client on Linux.
type Config struct {
	DNSOverride                  *bool    `json:"dnsOverride,omitempty"`
	DNSTunnel                    *bool    `json:"dnsTunnel,omitempty"`
	PrimaryDNS                   *string  `json:"primaryDNS,omitempty"`
	SecondaryDNS                 *string  `json:"secondaryDNS,omitempty"`
	MatchDomains                 []string `json:"dnsMatchDomains,omitempty"`
	MTU                          *int     `json:"mtu,omitempty"`
	DefaultServerURL             *string  `json:"defaultServerURL,omitempty"`
	UserSettingsDisabled         *bool    `json:"userSettingsDisabled,omitempty"`
	AuthPath                     *string  `json:"authPath,omitempty"`
	SessionCookieName            *string  `json:"sessionCookieName,omitempty"`
	OpenStatusTabOnConnect       *bool    `json:"openStatusTabOnConnect,omitempty"`
	PreferLocalRoutes            *bool    `json:"preferLocalRoutes,omitempty"`
	ExitNodeTakesPrecedence      *bool    `json:"exitNodeTakesPrecedence,omitempty"`
	AutoConnectAtLogin           *bool    `json:"autoConnectAtLogin,omitempty"`
	OpenUIAtLogin                *bool    `json:"openUIAtLogin,omitempty"`
	AutoUpdateChecksEnabled      *bool    `json:"autoUpdateChecksEnabled,omitempty"`
	CheckForUpdatesButtonEnabled *bool    `json:"checkForUpdatesButtonEnabled,omitempty"`
	UpdateCheckIntervalSeconds   *int     `json:"updateCheckIntervalSeconds,omitempty"`
	AutoDownloadUpdatesEnabled   *bool    `json:"autoDownloadUpdatesEnabled,omitempty"`
	// ShowResourcesInMenu shows the Resources section in the tray popup (default on).
	ShowResourcesInMenu *bool `json:"showResourcesInMenu,omitempty"`
	// ResourcesCollapsed folds the tray popup's Resources section to its header.
	ResourcesCollapsed *bool `json:"resourcesCollapsed,omitempty"`
	// DropEnabled turns on Drop, sending and receiving files through the
	// current org's "drop" resource (default on; Drop needs that resource).
	DropEnabled *bool `json:"dropEnabled,omitempty"`
	// DropInbox is this device's inbox name on the Drop server; unset means the
	// host name.
	DropInbox *string `json:"dropInbox,omitempty"`

	// Orgs holds per-org overrides, keyed by org ID. Precedence when connecting
	// to an org: server settings > its entry here > the global settings above.
	Orgs map[string]OrgConfig `json:"orgs,omitempty"`
	// Onboarding progress, like the macOS client's OnboardingStateManager.
	OnboardingSeenWelcome         *bool `json:"onboardingSeenWelcome,omitempty"`
	OnboardingAcknowledgedPrivacy *bool `json:"onboardingAcknowledgedPrivacy,omitempty"`
}

// SystemConfig represents machine-wide configuration stored under
// %ProgramData%\DrivetekConnect or /etc/drivetek-connect-client. It supports the same settings as
// per-user config plus system-only fields like log level.
type SystemConfig struct {
	Config
	LogLevel *string `json:"logLevel,omitempty"`
}

// ConfigManager manages loading and saving of application configuration
type ConfigManager struct {
	// config is the merged configuration: machine, then user (mergeConfig).
	config *Config
	// machine and user are the two layers config was merged from, as last
	// loaded or saved; save writes only the user layer. nil until load (a
	// manager built by hand treats config as all its own).
	machine, user *Config
	configPath    string
	// userLoadErr is why the user file couldn't be used when last loaded
	// (unreadable, unparsable, too large, not a regular file), nil when it
	// loaded or doesn't exist. While it is set the file is left alone: the
	// next save reads it again, and if it still fails moves it aside (see
	// moveAsideBrokenConfig) rather than overwriting the user's settings.
	userLoadErr error
	mu          sync.RWMutex
}

// NewConfigManager creates a new ConfigManager instance
func NewConfigManager() *ConfigManager {
	dataDir := UserDataDir()
	configPath := filepath.Join(dataDir, ConfigFileName)

	// Create directory if it doesn't exist
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		logger.Error("Failed to create config directory: %v", err)
	}

	cm := &ConfigManager{
		configPath: configPath,
	}
	cm.config = cm.load()
	return cm
}

// GetConfig returns the current configuration (do not modify; use GetConfigCopy for that)
func (cm *ConfigManager) GetConfig() *Config {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config
}

// GetConfigCopy returns a deep copy of the current configuration.
// Callers can modify the copy and pass it to Save to update only specific fields while preserving others.
func (cm *ConfigManager) GetConfigCopy() *Config {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.getConfigCopy()
}

// load loads the configuration from the file
// Returns a default config if the file doesn't exist or can't be read
func (cm *ConfigManager) load() *Config {
	// Load machine-wide defaults first, then overlay user-specific values.
	cm.machine = configFromSystemConfig(LoadSystemConfig())

	userCfg, err := cm.loadUserConfig()
	cm.userLoadErr = err
	if fi, lerr := os.Lstat(cm.configPath); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		// The app follows the link, but the privileged service (Windows) or
		// daemon (Linux) reads a user's file only when it is a regular file,
		// so a user can't point it at a file they shouldn't read.
		logger.Warn("Config: %s is a symbolic link. The app uses it, but the background service ignores a linked file, so the settings it reads from it (automatic update downloads, opening at sign-in) fall back to the computer's", cm.configPath)
	}
	if err != nil {
		logger.Error("Config: ignoring %s until it is fixed or the next save, which first keeps it as %s.broken-<time>: %v",
			cm.configPath, filepath.Base(cm.configPath), err)
	}
	if userCfg == nil {
		userCfg = &Config{}
	}
	cm.user = userCfg
	return mergeConfig(cm.machine, userCfg)
}

// Load loads the configuration from the file
// This is a public method that can be called to reload the config
func (cm *ConfigManager) Load() *Config {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.config = cm.load()
	return cm.config
}

// save saves the configuration to the file without locking
// Caller must hold the lock
//
// cfg is the whole merged configuration, as GetConfigCopy returns it with the
// caller's changes. Only the user's own layer is written: the user file keeps
// what it had, plus each value cfg changes compared with the current merged
// configuration. Machine values the caller left alone are not copied into
// it, so a later change to the machine config still takes effect.
func (cm *ConfigManager) save(cfg *Config) bool {
	user := cfg
	if cm.machine != nil {
		base := cm.user
		if cm.userLoadErr != nil {
			// The file couldn't be used at load (maybe only a race with
			// another writer): if it reads now, apply the change to it.
			if fresh, err := cm.loadUserConfig(); err == nil {
				if fresh == nil {
					fresh = &Config{}
				}
				base, cm.user, cm.userLoadErr = fresh, fresh, nil
			}
		}
		var err error
		user, err = userLayerAfterChange(base, cm.config, cfg)
		if err != nil {
			logger.Error("Error encoding config: %v", err)
			return false
		}
		// Only the machine config can lock settings; a copy in the user
		// file (written by versions before the layered save) is dropped.
		user.UserSettingsDisabled = nil
	}
	return cm.writeUserLayer(user, cfg)
}

// Update applies change to a copy of the current merged configuration and
// saves it, all under the lock, so a change made elsewhere in between (a tray
// toggle while the settings window saves) isn't undone. change must not call
// back into cm.
func (cm *ConfigManager) Update(change func(cfg *Config)) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cfg := cm.getConfigCopy()
	change(cfg)
	return cm.save(cfg)
}

// writeUserLayer writes user as the user config file and makes it the
// current user layer. merged is the configuration to use when the manager
// has no layers (built by hand). Caller must hold the lock.
func (cm *ConfigManager) writeUserLayer(user, merged *Config) bool {
	// Marshal with pretty printing (equivalent to Swift's .prettyPrinted and .sortedKeys)
	data, err := json.MarshalIndent(user, "", "  ")
	if err != nil {
		logger.Error("Error encoding config: %v", err)
		return false
	}

	// A file that couldn't be loaded is kept, never overwritten: the user's
	// settings may still be in it.
	if cm.userLoadErr != nil {
		if err := moveAsideBrokenConfig(cm.configPath); err != nil {
			logger.Error("Not saving settings: %s couldn't be loaded and can't be moved aside: %v", cm.configPath, err)
			return false
		}
		cm.userLoadErr = nil
	}

	if err := writeConfigFileAtomic(cm.configPath, data); err != nil {
		logger.Error("Error saving config: %v", err)
		return false
	}

	// Update stored config
	if cm.machine != nil {
		cm.user = user
		cm.config = mergeConfig(cm.machine, user)
	} else {
		cm.config = merged
	}
	return true
}

// userLayerAfterChange returns the user layer user with the changes from
// oldMerged to newMerged applied: a value newMerged sets differently is set,
// one it no longer has is removed, and the rest of user is kept. It compares
// the JSON forms, so it needs no list of fields; objects (orgs and each org's
// section) are compared key by key.
func userLayerAfterChange(user, oldMerged, newMerged *Config) (*Config, error) {
	toMap := func(c *Config) (map[string]json.RawMessage, error) {
		m := map[string]json.RawMessage{}
		if c == nil {
			return m, nil
		}
		b, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		return m, json.Unmarshal(b, &m)
	}
	u, err := toMap(user)
	if err != nil {
		return nil, err
	}
	o, err := toMap(oldMerged)
	if err != nil {
		return nil, err
	}
	n, err := toMap(newMerged)
	if err != nil {
		return nil, err
	}
	if err := applyJSONChanges(u, o, n); err != nil {
		return nil, err
	}
	b, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	var out Config
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// applyJSONChanges applies the changes from old to next onto user (see
// userLayerAfterChange). Keys left empty in user are removed.
func applyJSONChanges(user, old, next map[string]json.RawMessage) error {
	isObject := func(b json.RawMessage) bool {
		s := strings.TrimSpace(string(b))
		return strings.HasPrefix(s, "{")
	}
	for k, nv := range next {
		ov, had := old[k]
		if had && string(ov) == string(nv) {
			continue
		}
		if !isObject(nv) || (had && !isObject(ov)) {
			user[k] = nv
			continue
		}
		var us, olds, ns map[string]json.RawMessage
		if uv, ok := user[k]; ok && isObject(uv) {
			if err := json.Unmarshal(uv, &us); err != nil {
				return err
			}
		}
		if us == nil {
			us = map[string]json.RawMessage{}
		}
		if had {
			if err := json.Unmarshal(ov, &olds); err != nil {
				return err
			}
		}
		if err := json.Unmarshal(nv, &ns); err != nil {
			return err
		}
		if err := applyJSONChanges(us, olds, ns); err != nil {
			return err
		}
		if len(us) == 0 {
			delete(user, k)
			continue
		}
		b, err := json.Marshal(us)
		if err != nil {
			return err
		}
		user[k] = b
	}
	for k := range old {
		if _, ok := next[k]; !ok {
			delete(user, k)
		}
	}
	return nil
}

// Save saves the configuration to the file
// Returns true if successful, false otherwise
func (cm *ConfigManager) Save(cfg *Config) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.save(cfg)
}

// Clear clears user-specific fields: the whole user layer, including
// settings the machine config hides while it sets userSettingsDisabled
// (save only removes what the merged configuration shows).
// Returns true if successful
func (cm *ConfigManager) Clear() bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	return cm.writeUserLayer(&Config{}, &Config{})
}

// GetDNSOverride returns the DNS override setting from config or the default value
func (cm *ConfigManager) GetDNSOverride() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.DNSOverride != nil {
		return *cm.config.DNSOverride
	}
	return DefaultDNSOverride
}

// GetDNSTunnel returns the DNS tunnel setting from config or false if not set
func (cm *ConfigManager) GetDNSTunnel() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.DNSTunnel != nil {
		return *cm.config.DNSTunnel
	}
	return DefaultDNSTunnel
}

// GetPrimaryDNS returns the primary DNS server from config or empty string if not set
func (cm *ConfigManager) GetPrimaryDNS() string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.PrimaryDNS != nil {
		return *cm.config.PrimaryDNS
	}
	return ""
}

// GetSecondaryDNS returns the secondary DNS server from config or empty string if not set
func (cm *ConfigManager) GetSecondaryDNS() string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.SecondaryDNS != nil {
		return *cm.config.SecondaryDNS
	}
	return ""
}

// GetMatchDomains returns the configured FQDN wildcard match-domain patterns
// (see olm's MatchDomains) or an empty slice if not set, meaning every domain
// is checked against local records/upstream DNS.
func (cm *ConfigManager) GetMatchDomains() []string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil {
		return cm.config.MatchDomains
	}
	return nil
}

// SetMatchDomains sets the FQDN wildcard match-domain patterns and saves to config
func (cm *ConfigManager) SetMatchDomains(value []string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	cfg.MatchDomains = value
	return cm.save(cfg)
}

// GetPreferLocalRoutes returns whether tunnel routes should be added with a
// high metric so overlapping local/connected routes take precedence, or
// false if not set.
func (cm *ConfigManager) GetPreferLocalRoutes() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.PreferLocalRoutes != nil {
		return *cm.config.PreferLocalRoutes
	}
	return false
}

// GetExitNodeTakesPrecedence returns whether routes/aliases for individual
// resources should be suppressed in favor of the active exit node, or false
// if not set.
func (cm *ConfigManager) GetExitNodeTakesPrecedence() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.ExitNodeTakesPrecedence != nil {
		return *cm.config.ExitNodeTakesPrecedence
	}
	return false
}

// SetExitNodeTakesPrecedence sets the exit-node-takes-precedence setting and saves to config
func (cm *ConfigManager) SetExitNodeTakesPrecedence(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	cfg.ExitNodeTakesPrecedence = &value
	return cm.save(cfg)
}

// OnboardingNeverStarted reports whether setup has never been shown on this
// computer: neither onboarding flag has been written.
func (cm *ConfigManager) OnboardingNeverStarted() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config == nil || (cm.config.OnboardingSeenWelcome == nil && cm.config.OnboardingAcknowledgedPrivacy == nil)
}

// MarkOnboardingStarted records that setup has been shown, without marking any
// step done, so a later launch can tell a new install from one mid-setup.
func (cm *ConfigManager) MarkOnboardingStarted() bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.config != nil && cm.config.OnboardingSeenWelcome != nil {
		return true
	}
	cfg := cm.getConfigCopy()
	notYet := false
	cfg.OnboardingSeenWelcome = &notYet
	return cm.save(cfg)
}

// UserConfigExists reports whether the per-user config file exists, which
// means the app was set up or used on this computer before.
func (cm *ConfigManager) UserConfigExists() bool {
	_, err := os.Stat(cm.configPath)
	return err == nil
}

// GetShowResourcesInMenu reports whether the tray popup lists the private
// resources the user can reach. On unless turned off.
func (cm *ConfigManager) GetShowResourcesInMenu() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config == nil || cm.config.ShowResourcesInMenu == nil || *cm.config.ShowResourcesInMenu
}

// GetDropEnabled reports whether Drop is turned on. On unless turned off.
func (cm *ConfigManager) GetDropEnabled() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config == nil || cm.config.DropEnabled == nil || *cm.config.DropEnabled
}

// GetDropInbox returns the inbox name set for this device, or "" to use the
// host name.
func (cm *ConfigManager) GetDropInbox() string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	if cm.config == nil || cm.config.DropInbox == nil {
		return ""
	}
	return *cm.config.DropInbox
}

// GetResourcesCollapsed reports whether the tray popup's Resources section is
// folded to its header.
func (cm *ConfigManager) GetResourcesCollapsed() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config != nil && cm.config.ResourcesCollapsed != nil && *cm.config.ResourcesCollapsed
}

// SetResourcesCollapsed folds or unfolds the tray popup's Resources section.
func (cm *ConfigManager) SetResourcesCollapsed(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cfg := cm.getConfigCopy()
	cfg.ResourcesCollapsed = &value
	return cm.save(cfg)
}

// GetOnboardingSeenWelcome reports whether the setup welcome page was completed.
func (cm *ConfigManager) GetOnboardingSeenWelcome() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config != nil && cm.config.OnboardingSeenWelcome != nil && *cm.config.OnboardingSeenWelcome
}

// SetOnboardingSeenWelcome records that the setup welcome page was completed.
func (cm *ConfigManager) SetOnboardingSeenWelcome(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cfg := cm.getConfigCopy()
	cfg.OnboardingSeenWelcome = &value
	return cm.save(cfg)
}

// GetOnboardingAcknowledgedPrivacy reports whether the setup privacy page was confirmed.
func (cm *ConfigManager) GetOnboardingAcknowledgedPrivacy() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.config != nil && cm.config.OnboardingAcknowledgedPrivacy != nil && *cm.config.OnboardingAcknowledgedPrivacy
}

// SetOnboardingAcknowledgedPrivacy records that the setup privacy page was confirmed.
func (cm *ConfigManager) SetOnboardingAcknowledgedPrivacy(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cfg := cm.getConfigCopy()
	cfg.OnboardingAcknowledgedPrivacy = &value
	return cm.save(cfg)
}

// GetAutoConnectAtLogin reports whether the tray should connect whenever
// the app starts. Omitted defaults to false.
func (cm *ConfigManager) GetAutoConnectAtLogin() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return autoConnectAtLogin(cm.config)
}

// GetOpenUIAtLogin reports whether the manager should open the UI when the
// user signs in. Omitted defaults to false. Connect at start also opens the UI.
func (cm *ConfigManager) GetOpenUIAtLogin() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return openUIAtLogin(cm.config)
}

// GetAutoDownloadUpdates reports whether updates are downloaded silently and
// installed the next time Drivetek Connect quits or launches. Omitted defaults to false.
func (cm *ConfigManager) GetAutoDownloadUpdates() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return autoDownloadUpdates(cm.config)
}

// SetPreferLocalRoutes sets the prefer-local-routes setting and saves to config
func (cm *ConfigManager) SetPreferLocalRoutes(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	cfg.PreferLocalRoutes = &value
	return cm.save(cfg)
}

// GetMTU returns the MTU from config or default if not set
func (cm *ConfigManager) GetMTU() int {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.MTU != nil && *cm.config.MTU > 0 {
		return *cm.config.MTU
	}
	return DefaultMTU
}

// GetDefaultServerURL returns the default server URL from config or empty string if not set
func (cm *ConfigManager) GetDefaultServerURL() string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.DefaultServerURL != nil {
		return strings.TrimSpace(*cm.config.DefaultServerURL)
	}
	return ""
}

// SetDefaultServerURL sets the default server URL and saves to config
func (cm *ConfigManager) SetDefaultServerURL(value string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// Get current config and copy it to preserve all fields
	cfg := cm.getConfigCopy()
	value = strings.TrimSpace(value)
	if value == "" {
		cfg.DefaultServerURL = nil
	} else {
		cfg.DefaultServerURL = &value
	}
	return cm.save(cfg)
}

// GetUserSettingsDisabled returns whether user settings are disabled (e.g. by admin policy)
func (cm *ConfigManager) GetUserSettingsDisabled() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.UserSettingsDisabled != nil {
		return *cm.config.UserSettingsDisabled
	}
	return false
}

// SetUserSettingsDisabled sets whether user settings are disabled and saves to
// config. Only a manager without layers (built by hand) keeps it: a loaded one
// takes userSettingsDisabled from the machine config alone.
func (cm *ConfigManager) SetUserSettingsDisabled(disabled bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	cfg.UserSettingsDisabled = &disabled
	return cm.save(cfg)
}

// GetAuthPath returns the auth path query value for login URLs, or empty string if not set
func (cm *ConfigManager) GetAuthPath() string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.AuthPath != nil {
		return strings.TrimSpace(*cm.config.AuthPath)
	}
	return ""
}

// GetSessionCookieName returns the override for the cookie name the session
// token is sent and read under, or empty string if not set (the API client's
// built-in default is used).
func (cm *ConfigManager) GetSessionCookieName() string {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.SessionCookieName != nil {
		return strings.TrimSpace(*cm.config.SessionCookieName)
	}
	return ""
}

// GetOpenStatusTabOnConnect returns whether the tray Connect action should
// open the settings window directly on the Status tab after a successful connect.
func (cm *ConfigManager) GetOpenStatusTabOnConnect() bool {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config != nil && cm.config.OpenStatusTabOnConnect != nil {
		return *cm.config.OpenStatusTabOnConnect
	}
	return false
}

// SetAuthPath sets the auth path and saves to config
func (cm *ConfigManager) SetAuthPath(value string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	value = strings.TrimSpace(value)
	if value == "" {
		cfg.AuthPath = nil
	} else {
		cfg.AuthPath = &value
	}
	return cm.save(cfg)
}

// SetDNSOverride sets the DNS override setting and saves to config
func (cm *ConfigManager) SetDNSOverride(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// Get current config and copy it to preserve all fields
	cfg := cm.getConfigCopy()
	cfg.DNSOverride = &value
	return cm.save(cfg)
}

// SetDNSTunnel sets the DNS tunnel setting and saves to config
func (cm *ConfigManager) SetDNSTunnel(value bool) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// Get current config and copy it to preserve all fields
	cfg := cm.getConfigCopy()
	cfg.DNSTunnel = &value
	return cm.save(cfg)
}

// SetPrimaryDNS sets the primary DNS server and saves to config
func (cm *ConfigManager) SetPrimaryDNS(value string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// Get current config and copy it to preserve all fields
	cfg := cm.getConfigCopy()
	if value == "" {
		cfg.PrimaryDNS = nil // Remove if empty
	} else {
		cfg.PrimaryDNS = &value
	}
	return cm.save(cfg)
}

// SetSecondaryDNS sets the secondary DNS server and saves to config
func (cm *ConfigManager) SetSecondaryDNS(value string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// Get current config and copy it to preserve all fields
	cfg := cm.getConfigCopy()
	if value == "" {
		cfg.SecondaryDNS = nil // Remove if empty
	} else {
		cfg.SecondaryDNS = &value
	}
	return cm.save(cfg)
}

// SetMTU sets the MTU and saves to config
func (cm *ConfigManager) SetMTU(value int) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	// Get current config and copy it to preserve all fields
	cfg := cm.getConfigCopy()
	cfg.MTU = &value
	return cm.save(cfg)
}

// LaunchUIAtLoginEnabled reports whether the merged machine and per-user
// config should open the UI at sign-in. Connect at start implies this.
// localAppData is that user's LOCALAPPDATA directory. The manager service
// must pass it explicitly, because its own process environment is the system profile.
func LaunchUIAtLoginEnabled(localAppData string) bool {
	return LaunchUIAtLoginEnabledIn(userDataDirIn(localAppData))
}

// LaunchUIAtLoginEnabledIn is LaunchUIAtLoginEnabled for a user whose data
// directory (see UserDataDir) is userDataDir, or "" for machine config only.
func LaunchUIAtLoginEnabledIn(userDataDir string) bool {
	merged := loadMergedConfig(userDataDir)
	return openUIAtLogin(merged) || autoConnectAtLogin(merged)
}

// userDataDirIn returns the data directory under a Windows user's
// LOCALAPPDATA directory, or "" when localAppData is empty.
func userDataDirIn(localAppData string) string {
	if localAppData == "" {
		return ""
	}
	return filepath.Join(localAppData, AppID)
}

// loadMergedConfig loads the machine config overlaid with the per-user config
// in userDataDir (see UserDataDir), if given.
func loadMergedConfig(userDataDir string) *Config {
	merged := configFromSystemConfig(LoadSystemConfig())
	if userDataDir != "" {
		userCfg, ok := loadConfigFile(configFileIn(userDataDir))
		if ok {
			merged = mergeConfig(merged, userCfg)
		}
	}
	return merged
}

func autoConnectAtLogin(cfg *Config) bool {
	if cfg != nil && cfg.AutoConnectAtLogin != nil {
		return *cfg.AutoConnectAtLogin
	}
	return false
}

func openUIAtLogin(cfg *Config) bool {
	if cfg != nil && cfg.OpenUIAtLogin != nil {
		return *cfg.OpenUIAtLogin
	}
	return false
}

func LoadSystemConfig() *SystemConfig {
	data, err := readConfigBytes(systemConfigPath())
	if err != nil || data == nil {
		return &SystemConfig{}
	}

	var cfg SystemConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return &SystemConfig{}
	}

	return &cfg
}

// GetSystemLogLevel returns the log level from the system config file
func GetSystemLogLevel() string {
	cfg := LoadSystemConfig()
	if cfg.LogLevel != nil {
		level := strings.TrimSpace(*cfg.LogLevel)
		if level != "" {
			return level
		}
	}
	return LogLevel
}

// AutoUpdateChecksEnabled returns whether background update checks are enabled
// from machine-wide system config. Omitted defaults to true.
func AutoUpdateChecksEnabled() bool {
	cfg := LoadSystemConfig()
	if cfg.AutoUpdateChecksEnabled != nil {
		return *cfg.AutoUpdateChecksEnabled
	}
	return DefaultAutoUpdateChecksEnabled
}

// CheckForUpdatesButtonEnabled returns whether the Check for Updates menu item is
// shown. Omitted defaults to true.
func CheckForUpdatesButtonEnabled() bool {
	cfg := LoadSystemConfig()
	if cfg.CheckForUpdatesButtonEnabled != nil {
		return *cfg.CheckForUpdatesButtonEnabled
	}
	return DefaultCheckForUpdatesButtonEnabled
}

// AutoDownloadUpdatesEnabled reports whether the merged machine and per-user
// config download updates silently and install them the next time Drivetek Connect quits
// or launches. localAppData is that user's LOCALAPPDATA directory, or empty for the
// machine config alone. The manager service must pass it explicitly, because its own
// process environment is the system profile. Omitted defaults to false.
func AutoDownloadUpdatesEnabled(localAppData string) bool {
	return autoDownloadUpdates(loadMergedConfig(userDataDirIn(localAppData)))
}

// AutoDownloadUpdatesEnabledWithUserConfig is AutoDownloadUpdatesEnabled for a
// per-user config file the caller has already read, or nil for none. The Linux
// daemon reads users' files itself, since it runs as root.
func AutoDownloadUpdatesEnabledWithUserConfig(userConfig []byte) bool {
	merged := configFromSystemConfig(LoadSystemConfig())
	if len(userConfig) > 0 {
		var cfg Config
		if err := json.Unmarshal(userConfig, &cfg); err == nil {
			merged = mergeConfig(merged, &cfg)
		}
	}
	return autoDownloadUpdates(merged)
}

func autoDownloadUpdates(cfg *Config) bool {
	if cfg != nil && cfg.AutoDownloadUpdatesEnabled != nil {
		return *cfg.AutoDownloadUpdatesEnabled
	}
	return DefaultAutoDownloadUpdatesEnabled
}

// UpdateCheckInterval returns how often automatic update checks run.
// Omitted defaults to 24h; values below 1h are clamped to 1h.
func UpdateCheckInterval() time.Duration {
	cfg := LoadSystemConfig()
	seconds := DefaultUpdateCheckIntervalSeconds
	if cfg.UpdateCheckIntervalSeconds != nil {
		seconds = *cfg.UpdateCheckIntervalSeconds
	}
	if seconds < MinUpdateCheckIntervalSeconds {
		seconds = MinUpdateCheckIntervalSeconds
	}
	return time.Duration(seconds) * time.Second
}

// getConfigCopy creates a deep copy of the current config
// Caller must hold the lock
func (cm *ConfigManager) getConfigCopy() *Config {
	return copyConfig(cm.config)
}

// loadUserConfig loads the per-user config from disk: nil and no error when
// there is none. Only the user's own UI process uses a ConfigManager, so a
// symlinked file (a dotfiles setup) is followed on every OS.
func (cm *ConfigManager) loadUserConfig() (*Config, error) {
	return parseConfigFile(cm.configPath, true)
}

// parseConfigFile reads and parses a config JSON file (see readConfigFile),
// returning nil and no error when it doesn't exist.
func parseConfigFile(path string, followLinks bool) (*Config, error) {
	data, err := readConfigFile(path, followLinks)
	if err != nil || data == nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return &cfg, nil
}

// loadConfigFile loads a config JSON file. A missing file is not an error.
func loadConfigFile(path string) (*Config, bool) {
	cfg, err := parseConfigFile(path, readConfigFollowsLinks)
	if err != nil {
		logger.Error("Error loading config: %v", err)
		return nil, false
	}
	return cfg, cfg != nil
}

// maxConfigFileSize caps how much of a config file is read. Real ones are a
// few KB.
const maxConfigFileSize = 1 << 20

// readConfigFollowsLinks is whether readConfigBytes follows a symlink. On
// Linux only the user's own UI reads these (the root daemon has its own
// reader), and a symlinked config is a normal dotfiles setup. On Windows the
// manager service reads machine and users' files (ReadUserConfigIn), so it
// never follows a link there.
const readConfigFollowsLinks = runtime.GOOS != "windows"

// readConfigBytes is readConfigFile with readConfigFollowsLinks.
func readConfigBytes(path string) ([]byte, error) {
	return readConfigFile(path, readConfigFollowsLinks)
}

// readConfigFile reads a config file, returning nil and no error when it
// doesn't exist. It must be a regular file (not a device or pipe, and not a
// link unless followLinks) no bigger than maxConfigFileSize: the Windows
// manager service reads users' files, and a huge or sparse file would
// otherwise exhaust its memory.
func readConfigFile(path string, followLinks bool) ([]byte, error) {
	stat := os.Lstat
	if followLinks {
		stat = os.Stat
	}
	before, err := stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	// Checked here too only so a FIFO is never opened; the checks that count
	// are on the opened file below, since the path can change in between.
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	// openConfigFile follows a link at path only if followLinks and doesn't
	// block on a FIFO on Linux.
	f, err := openConfigFile(path, followLinks)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if !os.SameFile(before, opened) {
		return nil, fmt.Errorf("%s changed while being opened", path)
	}
	if opened.Size() > maxConfigFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxConfigFileSize)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxConfigFileSize {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxConfigFileSize)
	}
	return data, nil
}

// configWriteTarget returns the file to replace when saving path: path
// itself, or the file a symlink there leads to, so a dotfiles link is kept
// and its target updated. A link to a file that doesn't exist yet in a
// folder that does gets that file created. A link that can't be resolved,
// or anything other than a regular file, is refused rather than replaced.
func configWriteTarget(path string) (string, error) {
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	target := path
	if fi.Mode()&os.ModeSymlink != 0 {
		if target, err = resolveConfigLink(path); err != nil {
			return "", fmt.Errorf("%s is a link that can't be followed, so it is left as it is: %w", path, err)
		}
		if fi, err = os.Lstat(target); os.IsNotExist(err) {
			return target, nil
		} else if err != nil {
			return "", err
		}
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", target)
	}
	return target, nil
}

// resolveConfigLink returns the file the symlink at path leads to, with
// every link on the way resolved. When the last link in the chain leads to
// a file that doesn't exist, it returns that file's path in its (resolved)
// folder, which must exist.
func resolveConfigLink(path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err == nil || !os.IsNotExist(err) {
		return target, err
	}
	cur := path
	for range 40 {
		fi, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			dir, err := filepath.EvalSymlinks(filepath.Dir(cur))
			if err != nil {
				return "", err
			}
			return filepath.Join(dir, filepath.Base(cur)), nil
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return filepath.EvalSymlinks(cur)
		}
		next, err := os.Readlink(cur)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(next) {
			// Relative to the folder the link is really in: a textual Join
			// would resolve "../x" against a linked folder's name rather
			// than its target, which is not what the system does.
			dir, err := filepath.EvalSymlinks(filepath.Dir(cur))
			if err != nil {
				return "", err
			}
			next = filepath.Join(dir, next)
		}
		cur = next
	}
	return "", fmt.Errorf("too many links from %s", path)
}

// writeConfigFileAtomic replaces the config file at path (or a symlink's
// target, see configWriteTarget) with data: written to a temporary file in
// the same folder, synced, then renamed over it, so a crash leaves the old
// file or the new one, never a cut-off one.
func writeConfigFileAtomic(path string, data []byte) error {
	return writeFileAtomic(path, data, 0o644)
}

// writeFileAtomic is writeConfigFileAtomic for any of the app's files; a new
// file gets mode, an existing one keeps its permissions.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	target, err := configWriteTarget(path)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(target); err == nil {
		mode = fi.Mode().Perm()
	}
	dir := filepath.Dir(target)
	f, err := os.CreateTemp(dir, "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		return err
	}
	ok = true
	if runtime.GOOS != "windows" {
		// Make the rename itself durable; best effort.
		if d, err := os.Open(dir); err == nil {
			d.Sync()
			d.Close()
		}
	}
	return nil
}

// moveAsideBrokenConfig keeps the config file at path, which couldn't be
// loaded, as <name>.broken-<time> so the next save doesn't overwrite it:
// renamed, or for a symlink copied from the link's target, which stays (as
// the file the link leads to) for the save to replace. Nothing there is not
// an error.
func moveAsideBrokenConfig(path string) error {
	target := path
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	linked := fi.Mode()&os.ModeSymlink != 0
	if linked {
		if target, err = resolveConfigLink(path); err != nil {
			return fmt.Errorf("%s is a link that can't be followed: %w", path, err)
		}
		if _, err := os.Lstat(target); os.IsNotExist(err) {
			return nil
		}
	}
	base := target + ".broken-" + time.Now().Format("20060102-150405")
	aside := base
	for i := 2; ; i++ {
		if _, err := os.Lstat(aside); os.IsNotExist(err) {
			break
		}
		if i > 100 {
			return fmt.Errorf("no free name next to %s", base)
		}
		aside = fmt.Sprintf("%s-%d", base, i)
	}
	if linked {
		// Renaming the target would leave the link dangling (and the
		// dotfiles copy gone): copy it, and the save replaces the target.
		if err := copyBrokenConfig(target, aside); err != nil {
			return err
		}
	} else if err := os.Rename(target, aside); err != nil {
		return err
	}
	logger.Error("Config: %s couldn't be loaded, so it was kept as %s and a new one is saved", target, aside)
	return nil
}

// copyBrokenConfig copies the regular file src to the new file dst, with
// src's permissions, synced before it returns. dst must not exist.
func copyBrokenConfig(src, dst string) (err error) {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(dst)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// configFromSystemConfig extracts shared config fields from system config.
func configFromSystemConfig(sys *SystemConfig) *Config {
	if sys == nil {
		return &Config{}
	}
	return copyConfig(&sys.Config)
}

// mergeConfig overlays override values onto base values. base is the machine
// config and override the user's, so the machine's policy holds: when base
// sets userSettingsDisabled, override can set only the user's own state
// (userOnlyLayer), not settings; autoDownloadUpdatesEnabled set in base
// can't be overridden; and userSettingsDisabled comes only from base.
func mergeConfig(base, override *Config) *Config {
	merged := copyConfig(base)
	if override == nil {
		return merged
	}
	if base != nil && base.UserSettingsDisabled != nil && *base.UserSettingsDisabled {
		override = userOnlyLayer(override)
	}
	// userSettingsDisabled is the machine's alone: a user file may hold a
	// copy (versions before the layered save wrote the merged config), which
	// must not lock the user out or lift the machine's lock.
	if override.UserSettingsDisabled != nil || (base != nil && base.AutoDownloadUpdatesEnabled != nil) {
		override = copyConfig(override)
		override.UserSettingsDisabled = nil
		if base != nil && base.AutoDownloadUpdatesEnabled != nil {
			override.AutoDownloadUpdatesEnabled = nil
		}
	}

	if override.DNSOverride != nil {
		v := *override.DNSOverride
		merged.DNSOverride = &v
	}
	if override.DNSTunnel != nil {
		v := *override.DNSTunnel
		merged.DNSTunnel = &v
	}
	if override.PrimaryDNS != nil {
		v := *override.PrimaryDNS
		merged.PrimaryDNS = &v
	}
	if override.SecondaryDNS != nil {
		v := *override.SecondaryDNS
		merged.SecondaryDNS = &v
	}
	if len(override.MatchDomains) > 0 {
		merged.MatchDomains = append([]string(nil), override.MatchDomains...)
	}
	if override.MTU != nil {
		v := *override.MTU
		merged.MTU = &v
	}
	if override.DefaultServerURL != nil {
		v := *override.DefaultServerURL
		merged.DefaultServerURL = &v
	}
	// UserSettingsDisabled: never from the user layer (cleared above).
	if override.AuthPath != nil {
		v := *override.AuthPath
		merged.AuthPath = &v
	}
	if override.SessionCookieName != nil {
		v := *override.SessionCookieName
		merged.SessionCookieName = &v
	}
	if override.OpenStatusTabOnConnect != nil {
		v := *override.OpenStatusTabOnConnect
		merged.OpenStatusTabOnConnect = &v
	}
	if override.PreferLocalRoutes != nil {
		v := *override.PreferLocalRoutes
		merged.PreferLocalRoutes = &v
	}
	if override.ExitNodeTakesPrecedence != nil {
		v := *override.ExitNodeTakesPrecedence
		merged.ExitNodeTakesPrecedence = &v
	}
	if override.AutoConnectAtLogin != nil {
		v := *override.AutoConnectAtLogin
		merged.AutoConnectAtLogin = &v
	}
	if override.OpenUIAtLogin != nil {
		v := *override.OpenUIAtLogin
		merged.OpenUIAtLogin = &v
	}
	if override.AutoUpdateChecksEnabled != nil {
		v := *override.AutoUpdateChecksEnabled
		merged.AutoUpdateChecksEnabled = &v
	}
	if override.CheckForUpdatesButtonEnabled != nil {
		v := *override.CheckForUpdatesButtonEnabled
		merged.CheckForUpdatesButtonEnabled = &v
	}
	if override.UpdateCheckIntervalSeconds != nil {
		v := *override.UpdateCheckIntervalSeconds
		merged.UpdateCheckIntervalSeconds = &v
	}
	if override.AutoDownloadUpdatesEnabled != nil {
		v := *override.AutoDownloadUpdatesEnabled
		merged.AutoDownloadUpdatesEnabled = &v
	}
	if override.ShowResourcesInMenu != nil {
		v := *override.ShowResourcesInMenu
		merged.ShowResourcesInMenu = &v
	}
	if override.ResourcesCollapsed != nil {
		v := *override.ResourcesCollapsed
		merged.ResourcesCollapsed = &v
	}
	if override.DropEnabled != nil {
		v := *override.DropEnabled
		merged.DropEnabled = &v
	}
	if override.DropInbox != nil {
		v := *override.DropInbox
		merged.DropInbox = &v
	}
	if override.OnboardingSeenWelcome != nil {
		v := *override.OnboardingSeenWelcome
		merged.OnboardingSeenWelcome = &v
	}
	if override.OnboardingAcknowledgedPrivacy != nil {
		v := *override.OnboardingAcknowledgedPrivacy
		merged.OnboardingAcknowledgedPrivacy = &v
	}
	for orgID, org := range override.Orgs {
		if merged.Orgs == nil {
			merged.Orgs = map[string]OrgConfig{}
		}
		merged.Orgs[orgID] = mergeOrgConfig(merged.Orgs[orgID], org)
	}
	return merged
}

// userOnlyLayer is the part of a user config that stays the user's when the
// machine config sets userSettingsDisabled: what the app records as the user
// goes (the Resources section folded, onboarding progress, each org's chosen
// exit node), none of the settings. A new Config field is a setting, and
// locked, unless it is added here.
func userOnlyLayer(user *Config) *Config {
	out := &Config{}
	if user == nil {
		return out
	}
	src := copyConfig(user)
	out.ResourcesCollapsed = src.ResourcesCollapsed
	out.OnboardingSeenWelcome = src.OnboardingSeenWelcome
	out.OnboardingAcknowledgedPrivacy = src.OnboardingAcknowledgedPrivacy
	for orgID, org := range src.Orgs {
		if org.ExitNodeResourceID == nil {
			continue
		}
		if out.Orgs == nil {
			out.Orgs = map[string]OrgConfig{}
		}
		id := *org.ExitNodeResourceID
		out.Orgs[orgID] = OrgConfig{ExitNodeResourceID: &id}
	}
	return out
}

// copyConfig creates a deep copy of all pointer fields.
func copyConfig(src *Config) *Config {
	if src == nil {
		return &Config{}
	}

	cfg := &Config{}
	if src.Orgs != nil {
		cfg.Orgs = make(map[string]OrgConfig, len(src.Orgs))
		for orgID, org := range src.Orgs {
			cfg.Orgs[orgID] = org
		}
	}
	if src.DNSOverride != nil {
		dnsOverride := *src.DNSOverride
		cfg.DNSOverride = &dnsOverride
	}
	if src.DNSTunnel != nil {
		dnsTunnel := *src.DNSTunnel
		cfg.DNSTunnel = &dnsTunnel
	}
	if src.PrimaryDNS != nil {
		primaryDNS := *src.PrimaryDNS
		cfg.PrimaryDNS = &primaryDNS
	}
	if src.SecondaryDNS != nil {
		secondaryDNS := *src.SecondaryDNS
		cfg.SecondaryDNS = &secondaryDNS
	}
	if len(src.MatchDomains) > 0 {
		cfg.MatchDomains = append([]string(nil), src.MatchDomains...)
	}
	if src.MTU != nil {
		mtu := *src.MTU
		cfg.MTU = &mtu
	}
	if src.DefaultServerURL != nil {
		defaultServerURL := *src.DefaultServerURL
		cfg.DefaultServerURL = &defaultServerURL
	}
	if src.UserSettingsDisabled != nil {
		userSettingsDisabled := *src.UserSettingsDisabled
		cfg.UserSettingsDisabled = &userSettingsDisabled
	}
	if src.AuthPath != nil {
		authPath := *src.AuthPath
		cfg.AuthPath = &authPath
	}
	if src.SessionCookieName != nil {
		sessionCookieName := *src.SessionCookieName
		cfg.SessionCookieName = &sessionCookieName
	}
	if src.OpenStatusTabOnConnect != nil {
		openStatusTabOnConnect := *src.OpenStatusTabOnConnect
		cfg.OpenStatusTabOnConnect = &openStatusTabOnConnect
	}
	if src.PreferLocalRoutes != nil {
		preferLocalRoutes := *src.PreferLocalRoutes
		cfg.PreferLocalRoutes = &preferLocalRoutes
	}
	if src.ExitNodeTakesPrecedence != nil {
		exitNodeTakesPrecedence := *src.ExitNodeTakesPrecedence
		cfg.ExitNodeTakesPrecedence = &exitNodeTakesPrecedence
	}
	if src.AutoConnectAtLogin != nil {
		autoConnectAtLogin := *src.AutoConnectAtLogin
		cfg.AutoConnectAtLogin = &autoConnectAtLogin
	}
	if src.OpenUIAtLogin != nil {
		openUIAtLogin := *src.OpenUIAtLogin
		cfg.OpenUIAtLogin = &openUIAtLogin
	}
	if src.AutoUpdateChecksEnabled != nil {
		autoUpdateChecksEnabled := *src.AutoUpdateChecksEnabled
		cfg.AutoUpdateChecksEnabled = &autoUpdateChecksEnabled
	}
	if src.CheckForUpdatesButtonEnabled != nil {
		checkForUpdatesButtonEnabled := *src.CheckForUpdatesButtonEnabled
		cfg.CheckForUpdatesButtonEnabled = &checkForUpdatesButtonEnabled
	}
	if src.UpdateCheckIntervalSeconds != nil {
		updateCheckIntervalSeconds := *src.UpdateCheckIntervalSeconds
		cfg.UpdateCheckIntervalSeconds = &updateCheckIntervalSeconds
	}
	if src.AutoDownloadUpdatesEnabled != nil {
		autoDownloadUpdatesEnabled := *src.AutoDownloadUpdatesEnabled
		cfg.AutoDownloadUpdatesEnabled = &autoDownloadUpdatesEnabled
	}
	if src.ShowResourcesInMenu != nil {
		showResourcesInMenu := *src.ShowResourcesInMenu
		cfg.ShowResourcesInMenu = &showResourcesInMenu
	}
	if src.ResourcesCollapsed != nil {
		resourcesCollapsed := *src.ResourcesCollapsed
		cfg.ResourcesCollapsed = &resourcesCollapsed
	}
	if src.DropEnabled != nil {
		dropEnabled := *src.DropEnabled
		cfg.DropEnabled = &dropEnabled
	}
	if src.DropInbox != nil {
		dropInbox := *src.DropInbox
		cfg.DropInbox = &dropInbox
	}
	if src.OnboardingSeenWelcome != nil {
		onboardingSeenWelcome := *src.OnboardingSeenWelcome
		cfg.OnboardingSeenWelcome = &onboardingSeenWelcome
	}
	if src.OnboardingAcknowledgedPrivacy != nil {
		onboardingAcknowledgedPrivacy := *src.OnboardingAcknowledgedPrivacy
		cfg.OnboardingAcknowledgedPrivacy = &onboardingAcknowledgedPrivacy
	}
	return cfg
}

// GetFriendlyDeviceName returns a friendly device name like "Windows Laptop"
// or "Linux Desktop", using battery presence to tell laptops apart.
func GetFriendlyDeviceName() string {
	if isLaptop() {
		return version.OSDisplayName + " Laptop"
	}
	return version.OSDisplayName + " Desktop"
}

// formerDefaultHostname is the Drivetek server's earlier name. Its API still
// answers, so accounts saved under it keep working.
const formerDefaultHostname = "https://pangolin.aloqaili.xyz"

// SameServer reports whether a and b name the same server: equal once
// normalized (see normalizeServer), or both Drivetek's built-in server under
// either of its names. An address normalizeServer refuses matches nothing.
func SameServer(a, b string) bool {
	if IsDefaultServer(a) && IsDefaultServer(b) {
		return true
	}
	na, nb := normalizeServer(a), normalizeServer(b)
	return na != "" && na == nb
}

// SameServerOrHTTPSUpgrade reports whether something saved for savedHost may
// be used with newHost: the same server, or the same address moved from
// http:// to https:// (how an account saved with plain http moves to https).
// The reverse, https to http, is not allowed.
func SameServerOrHTTPSUpgrade(savedHost, newHost string) bool {
	if SameServer(savedHost, newHost) {
		return true
	}
	saved, ok := parseServer(savedHost)
	if !ok || saved.scheme != "http" {
		return false
	}
	next, ok := parseServer(newHost)
	if !ok || next.scheme != "https" {
		return false
	}
	// Default ports (80, 443) are already dropped; an explicit port must be
	// the same on both.
	return saved.host == next.host && saved.port == next.port && saved.path == next.path
}

// IsServerAddress reports whether s is a server address normalizeServer
// accepts: http or https, an ASCII host, no user info, query or fragment.
func IsServerAddress(s string) bool {
	return normalizeServer(s) != ""
}

// serverAddr is a parsed, normalized server address.
type serverAddr struct {
	scheme string // "http" or "https"
	host   string // lowercase ASCII name or canonical IP, no trailing dot
	port   string // "" for the scheme's default port
	path   string // escaped, without trailing slashes
}

func (a serverAddr) String() string {
	host := a.host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if a.port != "" {
		host += ":" + a.port
	}
	return a.scheme + "://" + host + a.path
}

// normalizeServer returns s as scheme://host[:port][/path], or "" when s is
// not an address this app trusts to compare: see parseServer.
func normalizeServer(s string) string {
	a, ok := parseServer(s)
	if !ok {
		return ""
	}
	return a.String()
}

// parseServer parses a server address, adding https:// when it has no
// scheme. It refuses user info, a query or fragment, schemes other than http
// and https, and any host that isn't plain ASCII: Unicode case mapping turns
// lookalikes into ASCII (Go lowercases U+0130 'İ' to 'i'), so
// p.aloqaİli.xyz would otherwise compare equal to p.aloqaili.xyz while the
// HTTP client connects to its punycode form, another domain. Internationalized
// names have to be given in punycode (xn--…). The host is lowercased (ASCII
// only), one trailing dot is dropped (it is the same DNS name), and the
// scheme's default port is dropped.
func parseServer(s string) (serverAddr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return serverAddr{}, false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return serverAddr{}, false
	}
	a := serverAddr{scheme: strings.ToLower(u.Scheme)}
	if a.scheme != "http" && a.scheme != "https" {
		return serverAddr{}, false
	}
	host, ok := asciiServerHost(u.Hostname())
	if !ok {
		return serverAddr{}, false
	}
	a.host = host
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return serverAddr{}, false
		}
		if !(a.scheme == "https" && n == 443) && !(a.scheme == "http" && n == 80) {
			a.port = strconv.Itoa(n)
		}
	} else if strings.HasSuffix(u.Host, ":") {
		// "host:" with an empty port.
		return serverAddr{}, false
	}
	a.path = strings.TrimRight(u.EscapedPath(), "/")
	return a, true
}

// asciiServerHost returns host lowercased, as a canonical IP literal or a DNS
// name of ASCII letters, digits, '-', '_' and '.', or false for anything
// else (including any non-ASCII character).
func asciiServerHost(host string) (string, bool) {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), true
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return "", false
	}
	b := make([]byte, len(host))
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		case c == '.':
			if i == 0 || host[i-1] == '.' {
				return "", false // empty label
			}
		default:
			return "", false
		}
		b[i] = c
	}
	return string(b), true
}

// IsDefaultServer reports whether hostname is Drivetek's built-in server,
// under its current or its earlier name. It compares normalized addresses, so
// a lookalike host (non-ASCII, or with user info) never counts.
func IsDefaultServer(hostname string) bool {
	h := normalizeServer(hostname)
	return h != "" && (h == normalizeServer(DefaultHostname) || h == normalizeServer(formerDefaultHostname))
}
