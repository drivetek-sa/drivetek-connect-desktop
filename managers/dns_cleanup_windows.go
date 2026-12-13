package managers

import (
	"strings"
	"time"

	"github.com/fosrl/newt/logger"
	dnsOverride "github.com/fosrl/olm/dns/override"
	"github.com/t1nk333r/drivetek-connect-desktop/config"
	"golang.org/x/sys/windows/svc"
)

// removeStaleDNSOverride removes olm's machine-wide NRPT rule when no tunnel
// service is running. olm removes the rule itself when the tunnel stops
// cleanly, but a tunnel process that crashed or was terminated leaves it
// behind, and it survives reboots. While it exists, every DNS query goes to a
// proxy that is no longer there, so nothing resolves.
func removeStaleDNSOverride() {
	running, err := anyTunnelServiceActive()
	if err != nil {
		logger.Warn("DNS cleanup: could not check tunnel services: %v", err)
		return
	}
	if running {
		return
	}
	if err := dnsOverride.CleanupStaleState(""); err != nil {
		logger.Warn("DNS cleanup: %v", err)
	}
}

const (
	dnsWatchInterval  = 5 * time.Second
	dnsWatchThreshold = 3
)

// watchDNSOverride removes the DNS override after a tunnel service dies
// without removing it itself, for example when it crashes while connected.
// It follows olm's DNS watchdog on macOS: poll, and act only after
// dnsWatchThreshold checks in a row find the override installed with no
// tunnel service active. The margin covers the moment between one tunnel
// service stopping and the next starting. Returns when stop is closed.
func watchDNSOverride(stop <-chan struct{}) {
	ticker := time.NewTicker(dnsWatchInterval)
	defer ticker.Stop()

	orphaned := 0
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}

		if !dnsOverride.OverrideInstalled() {
			orphaned = 0
			continue
		}
		active, err := anyTunnelServiceActive()
		if err != nil {
			logger.Debug("DNS watch: could not check tunnel services: %v", err)
			continue
		}
		if active {
			orphaned = 0
			continue
		}

		orphaned++
		if orphaned < dnsWatchThreshold {
			continue
		}
		logger.Warn("DNS watch: DNS override installed with no tunnel running, removing it")
		if err := dnsOverride.CleanupStaleState(""); err != nil {
			logger.Error("DNS watch: %v", err)
			continue
		}
		orphaned = 0
	}
}

// anyTunnelServiceActive reports whether a tunnel service is starting,
// running or stopping.
func anyTunnelServiceActive() (bool, error) {
	m, err := serviceManager()
	if err != nil {
		return false, err
	}
	names, err := m.ListServices()
	if err != nil {
		return false, err
	}
	prefix := config.AppID + "Tunnel$"
	for _, name := range names {
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		service, err := m.OpenService(name)
		if err != nil {
			continue
		}
		status, err := service.Query()
		service.Close()
		if err != nil {
			continue
		}
		if status.State != svc.Stopped {
			return true, nil
		}
	}
	return false, nil
}
