package config

import "net"

// ClientSettings is the server's GET /org/:orgId/my-client-settings response. A
// nil/empty field isn't managed by the server.
type ClientSettings struct {
	OverrideDNS             *bool    `json:"overrideDns,omitempty"`
	MTU                     *int     `json:"mtu,omitempty"`
	TunnelDNS               *bool    `json:"tunnelDns,omitempty"`
	PrimaryDNS              string   `json:"primaryDns,omitempty"`
	SecondaryDNS            string   `json:"secondaryDns,omitempty"`
	ExitNodeTakesPrecedence *bool    `json:"exitNodeTakesPrecedence,omitempty"`
	ExitNodeSiteResourceID  int      `json:"exitNodeSiteResourceId,omitempty"`
	ExitNodeLocked          bool     `json:"exitNodeLocked,omitempty"`
	MatchDomains            []string `json:"matchDomains,omitempty"`
	PreferLocalRoutes       *bool    `json:"preferLocalRoutes,omitempty"`
}

// LockedExitNode returns the exit node the server forces, or 0 if it forces
// none.
func (s *ClientSettings) LockedExitNode() int {
	if s == nil || !s.ExitNodeLocked {
		return 0
	}
	return s.ExitNodeSiteResourceID
}

// ManagesUpstreamDNS reports whether the server sets either upstream
// DNS server. They are managed together, since they form one list.
func (s *ClientSettings) ManagesUpstreamDNS() bool {
	primary, secondary := s.UpstreamDNS()
	return primary != "" || secondary != ""
}

// UpstreamDNS returns the upstream DNS servers the server sets, each "" when
// it sets none. A value that isn't an IP address is ignored, like an MTU out
// of range: it can't be used, and the user couldn't save their Settings
// while the form showed it.
func (s *ClientSettings) UpstreamDNS() (primary, secondary string) {
	if s == nil {
		return "", ""
	}
	ip := func(v string) string {
		if net.ParseIP(v) == nil {
			return ""
		}
		return v
	}
	return ip(s.PrimaryDNS), ip(s.SecondaryDNS)
}

// OrgConfig is the "orgs" section of drivetek-connect.json: the settings of Config that
// can be set per org, plus ExitNodeResourceID. An exit node only means something
// within one org, so it has no global equivalent.
type OrgConfig struct {
	DNSOverride             *bool    `json:"dnsOverride,omitempty"`
	DNSTunnel               *bool    `json:"dnsTunnel,omitempty"`
	PrimaryDNS              *string  `json:"primaryDNS,omitempty"`
	SecondaryDNS            *string  `json:"secondaryDNS,omitempty"`
	MatchDomains            []string `json:"dnsMatchDomains,omitempty"`
	MTU                     *int     `json:"mtu,omitempty"`
	PreferLocalRoutes       *bool    `json:"preferLocalRoutes,omitempty"`
	ExitNodeTakesPrecedence *bool    `json:"exitNodeTakesPrecedence,omitempty"`
	ExitNodeResourceID      *int     `json:"exitNodeResourceId,omitempty"`
}

// HasOwnSettings reports whether the org has its own values for the settings
// the user switches between the ones for all organizations and the org's own.
// Its exit node, match domains and prefer-local-routes setting don't count:
// they aren't part of those settings.
func (o OrgConfig) HasOwnSettings() bool {
	return o.DNSOverride != nil || o.DNSTunnel != nil || o.PrimaryDNS != nil ||
		o.SecondaryDNS != nil || o.MTU != nil || o.ExitNodeTakesPrecedence != nil
}

// IsEmpty reports whether the org overrides nothing.
func (o OrgConfig) IsEmpty() bool {
	return o.DNSOverride == nil && o.DNSTunnel == nil && o.PrimaryDNS == nil &&
		o.SecondaryDNS == nil && len(o.MatchDomains) == 0 && o.MTU == nil &&
		o.PreferLocalRoutes == nil && o.ExitNodeTakesPrecedence == nil &&
		o.ExitNodeResourceID == nil
}

// mergeOrgConfig overlays the fields set in override onto base.
func mergeOrgConfig(base, override OrgConfig) OrgConfig {
	if override.DNSOverride != nil {
		base.DNSOverride = override.DNSOverride
	}
	if override.DNSTunnel != nil {
		base.DNSTunnel = override.DNSTunnel
	}
	if override.PrimaryDNS != nil {
		base.PrimaryDNS = override.PrimaryDNS
	}
	if override.SecondaryDNS != nil {
		base.SecondaryDNS = override.SecondaryDNS
	}
	if len(override.MatchDomains) > 0 {
		base.MatchDomains = override.MatchDomains
	}
	if override.MTU != nil {
		base.MTU = override.MTU
	}
	if override.PreferLocalRoutes != nil {
		base.PreferLocalRoutes = override.PreferLocalRoutes
	}
	if override.ExitNodeTakesPrecedence != nil {
		base.ExitNodeTakesPrecedence = override.ExitNodeTakesPrecedence
	}
	if override.ExitNodeResourceID != nil {
		base.ExitNodeResourceID = override.ExitNodeResourceID
	}
	return base
}

// MinMTU and MaxMTU bound an MTU the server pushes (IPv4's minimum datagram
// and a jumbo frame).
const (
	MinMTU = 576
	MaxMTU = 9000
)

// TunnelSettings are the settings a tunnel to an org runs with, after every
// layer is applied.
type TunnelSettings struct {
	DNSOverride             bool
	DNSTunnel               bool
	PrimaryDNS              string
	SecondaryDNS            string
	MatchDomains            []string
	MTU                     int
	PreferLocalRoutes       bool
	ExitNodeTakesPrecedence bool
}

// EffectiveSettings resolves the settings for an org. Precedence: what the
// server manages, then the org's section of drivetek-connect.json, then the global
// settings of drivetek-connect.json.
func (cm *ConfigManager) EffectiveSettings(orgID string, server *ClientSettings) TunnelSettings {
	settings := TunnelSettings{
		DNSOverride:             cm.GetDNSOverride(),
		DNSTunnel:               cm.GetDNSTunnel(),
		PrimaryDNS:              cm.GetPrimaryDNS(),
		SecondaryDNS:            cm.GetSecondaryDNS(),
		MatchDomains:            cm.GetMatchDomains(),
		MTU:                     cm.GetMTU(),
		PreferLocalRoutes:       cm.GetPreferLocalRoutes(),
		ExitNodeTakesPrecedence: cm.GetExitNodeTakesPrecedence(),
	}

	org := cm.GetOrgConfig(orgID)
	if org.DNSOverride != nil {
		settings.DNSOverride = *org.DNSOverride
	}
	if org.DNSTunnel != nil {
		settings.DNSTunnel = *org.DNSTunnel
	}
	if org.PrimaryDNS != nil {
		settings.PrimaryDNS = *org.PrimaryDNS
	}
	if org.SecondaryDNS != nil {
		settings.SecondaryDNS = *org.SecondaryDNS
	}
	if len(org.MatchDomains) > 0 {
		settings.MatchDomains = org.MatchDomains
	}
	if org.MTU != nil {
		settings.MTU = *org.MTU
	}
	if org.PreferLocalRoutes != nil {
		settings.PreferLocalRoutes = *org.PreferLocalRoutes
	}
	if org.ExitNodeTakesPrecedence != nil {
		settings.ExitNodeTakesPrecedence = *org.ExitNodeTakesPrecedence
	}

	if server == nil {
		return settings
	}
	if server.OverrideDNS != nil {
		settings.DNSOverride = *server.OverrideDNS
	}
	if server.TunnelDNS != nil {
		settings.DNSTunnel = *server.TunnelDNS
	}
	if server.ManagesUpstreamDNS() {
		settings.PrimaryDNS, settings.SecondaryDNS = server.UpstreamDNS()
	}
	if len(server.MatchDomains) > 0 {
		settings.MatchDomains = server.MatchDomains
	}
	// An MTU outside what a tunnel can use (the Settings form's range) is
	// ignored rather than breaking the connection.
	if server.MTU != nil && *server.MTU >= MinMTU && *server.MTU <= MaxMTU {
		settings.MTU = *server.MTU
	}
	if server.PreferLocalRoutes != nil {
		settings.PreferLocalRoutes = *server.PreferLocalRoutes
	}
	if server.ExitNodeTakesPrecedence != nil {
		settings.ExitNodeTakesPrecedence = *server.ExitNodeTakesPrecedence
	}
	return settings
}

// EffectiveExitNode picks the exit node to use for an org: one the server locks
// always wins; next the user's own selection (savedResourceID), then the org's
// section of drivetek-connect.json, and last the server's default.
func EffectiveExitNode(server *ClientSettings, savedResourceID int, org OrgConfig) int {
	if locked := server.LockedExitNode(); locked != 0 {
		return locked
	}
	if savedResourceID != 0 {
		return savedResourceID
	}
	if org.ExitNodeResourceID != nil {
		return *org.ExitNodeResourceID
	}
	if server != nil {
		return server.ExitNodeSiteResourceID
	}
	return 0
}

// GetOrgConfig returns the org's section of drivetek-connect.json, or an empty one.
func (cm *ConfigManager) GetOrgConfig(orgID string) OrgConfig {
	cm.mu.RLock()
	defer cm.mu.RUnlock()

	if cm.config == nil {
		return OrgConfig{}
	}
	return cm.config.Orgs[orgID]
}

// UpdateOrgConfig overlays the fields set in changes onto the org's section of
// drivetek-connect.json.
func (cm *ConfigManager) UpdateOrgConfig(orgID string, changes OrgConfig) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	if cfg.Orgs == nil {
		cfg.Orgs = map[string]OrgConfig{}
	}
	cfg.Orgs[orgID] = mergeOrgConfig(cfg.Orgs[orgID], changes)
	return cm.save(cfg)
}

// GiveOrgOwnSettings gives the org its own settings, starting as a copy of the
// ones for all organizations, so nothing changes until the user edits them.
// Every setting is copied, so later changes to the settings for all
// organizations don't affect the org. Values the org already has are kept, and
// what its server manages still applies on top.
func (cm *ConfigManager) GiveOrgOwnSettings(orgID string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	if cfg.Orgs == nil {
		cfg.Orgs = map[string]OrgConfig{}
	}
	org := cfg.Orgs[orgID]
	if org.DNSOverride == nil {
		value := DefaultDNSOverride
		if cfg.DNSOverride != nil {
			value = *cfg.DNSOverride
		}
		org.DNSOverride = &value
	}
	if org.DNSTunnel == nil {
		value := DefaultDNSTunnel
		if cfg.DNSTunnel != nil {
			value = *cfg.DNSTunnel
		}
		org.DNSTunnel = &value
	}
	if org.PrimaryDNS == nil {
		value := ""
		if cfg.PrimaryDNS != nil {
			value = *cfg.PrimaryDNS
		}
		org.PrimaryDNS = &value
	}
	if org.SecondaryDNS == nil {
		value := ""
		if cfg.SecondaryDNS != nil {
			value = *cfg.SecondaryDNS
		}
		org.SecondaryDNS = &value
	}
	if org.MTU == nil {
		value := DefaultMTU
		if cfg.MTU != nil && *cfg.MTU > 0 {
			value = *cfg.MTU
		}
		org.MTU = &value
	}
	if org.ExitNodeTakesPrecedence == nil {
		value := false
		if cfg.ExitNodeTakesPrecedence != nil {
			value = *cfg.ExitNodeTakesPrecedence
		}
		org.ExitNodeTakesPrecedence = &value
	}
	cfg.Orgs[orgID] = org
	return cm.save(cfg)
}

// ResetOrgConfig removes the org's own settings, so it uses the ones for all
// organizations again. Its exit node, match domains and prefer-local-routes
// setting aren't part of them, so they're kept.
func (cm *ConfigManager) ResetOrgConfig(orgID string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	cfg := cm.getConfigCopy()
	org, ok := cfg.Orgs[orgID]
	if !ok {
		return true
	}
	org.DNSOverride = nil
	org.DNSTunnel = nil
	org.PrimaryDNS = nil
	org.SecondaryDNS = nil
	org.MTU = nil
	org.ExitNodeTakesPrecedence = nil
	if org.IsEmpty() {
		delete(cfg.Orgs, orgID)
	} else {
		cfg.Orgs[orgID] = org
	}
	return cm.save(cfg)
}
