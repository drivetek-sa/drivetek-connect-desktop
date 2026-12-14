package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"time"

	"github.com/fosrl/newt/logger"

	olmpkg "github.com/fosrl/olm/olm"
	configpkg "github.com/t1nk333r/drivetek-connect-desktop/config"
	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

// tunnelService is one running tunnel: a Windows service on Windows, a child
// process of the daemon on Linux.
type tunnelService struct {
	configJSON string

	olm *olmpkg.Olm
}

// BlockPageDir is where tunnels keep the DNS block page CA, or "" for olm's
// default (Linux, /var/lib/olm/blockpage, which only root can write). On
// Windows it is inside the data folder the manager service locks (see
// buildTunnel).
func BlockPageDir() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	return filepath.Join(configpkg.GetProgramDataDir(), "blockpage", "ca")
}

// buildTunnel builds the tunnel
func (s *tunnelService) buildTunnel(config Config) error {
	logger.Debug("Build tunnel called: config: %+v", config.redacted())

	// Create context for OLM
	olmContext := context.Background()

	// Create OLM GlobalConfig with values derived from system config
	olmInitConfig := olmpkg.OlmConfig{
		LogLevel:   configpkg.GetSystemLogLevel(),
		EnableAPI:  true,
		SocketPath: OLMSocketPath,
		// Only the tunnel's owner, root/SYSTEM and administrators may use
		// the socket, and it refuses /connect and /metadata: the manager
		// supplies the server, credentials and posture.
		RestrictAPI:    true,
		APISocketOwner: config.Owner,
		Version:        version.Reported(),
		// Drivetek: the dashboard shows this as the client's Agent.
		Agent:      configpkg.AppName + " " + version.OSDisplayName,
		OlmVersion: version.OlmVersionOverride,
		OnConnected: func() {
			logger.Info("Tunnel: OLM connected")
		},
		OnRegistered: func() {
			logger.Info("Tunnel: OLM registered")
		},
		OnTerminated: func() {
			logger.Info("Tunnel: OLM terminated")
		},
	}

	// Windows: keep the DNS block page CA, which olm adds to the machine's
	// trusted roots, in %ProgramData%\DrivetekConnect\blockpage\ca. olm's
	// default, %ProgramData%\olm\blockpage, is in a tree where users can
	// create and rename entries; the manager service creates blockpage
	// (config.SecureSystemDirs) where only SYSTEM and Administrators can.
	// Linux keeps olm's default.
	if dir := BlockPageDir(); dir != "" {
		olmInitConfig.BlockPageDir = dir
	}

	// Initialize OLM with context and GlobalConfig
	var err error
	s.olm, err = olmpkg.Init(olmContext, olmInitConfig)
	if err != nil {
		return err
	}

	var fp map[string]any
	var postures map[string]any
	cacheOK := false
	if len(config.InitialFingerprint) > 0 && len(config.InitialPostures) > 0 {
		if err := json.Unmarshal(config.InitialFingerprint, &fp); err == nil {
			if err := json.Unmarshal(config.InitialPostures, &postures); err == nil {
				cacheOK = len(fp) > 0 && len(postures) > 0
			}
		}
	}
	if !cacheOK {
		logger.Error("Tunnel: device posture snapshot missing from manager; refusing to gather locally")
		return errors.New("device posture snapshot not provided by manager")
	}

	olmConfig := olmpkg.TunnelConfig{
		Endpoint: config.Endpoint,
		ID:       config.ID,
		Secret:   config.Secret,
		MTU:      config.MTU,
		// DNS:                  config.DNS, // this gets pulled dynamically from the host system now
		Holepunch:                         config.Holepunch,
		PingIntervalDuration:              time.Duration(config.PingIntervalSeconds) * time.Second,
		PingTimeoutDuration:               time.Duration(config.PingTimeoutSeconds) * time.Second,
		UserToken:                         config.UserToken,
		OrgID:                             config.OrgID,
		InterfaceName:                     config.InterfaceName,
		UpstreamDNS:                       config.UpstreamDNS,
		MatchDomains:                      config.MatchDomains,
		OverrideDNS:                       config.OverrideDNS,
		TunnelDNS:                         config.TunnelDNS,
		PreferLocalRoutes:                 config.PreferLocalRoutes,
		DisableRoutesAndAliasesOnExitNode: config.ExitNodeTakesPrecedence,
		GatewaySiteResourceId:             config.GatewaySiteResourceId,
		GatewaySiteIds:                    config.GatewaySiteIds,
		InitialFingerprint:                fp,
		InitialPostures:                   postures,
	}

	// Without its API the app can't see or steer the tunnel, and on Windows a
	// failure can mean another process already holds the pipe name.
	if err := s.olm.StartApi(); err != nil {
		logger.Error("Tunnel: failed to start the OLM API: %v", err)
		return err
	}

	logger.Info("Starting OLM tunnel...")
	go func() {
		s.olm.StartTunnel(olmConfig)
		logger.Info("OLM tunnel stopped")
	}()

	logger.Debug("Build tunnel completed successfully")
	return nil
}
