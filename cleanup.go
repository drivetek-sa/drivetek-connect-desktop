package main

import (
	"errors"

	"github.com/fosrl/newt/logger"
	"github.com/fosrl/olm/blockpage"
	olmdns "github.com/fosrl/olm/dns"
	"github.com/t1nk333r/drivetek-connect-desktop/tunnel"
)

// uninstallCleanup removes what tunnels added to the system outside the
// install directory, so it does not outlive the package: the DNS block page
// CA in the system trust store and browser policies, and its key, on Linux
// the DNS proxy's nftables forwarding guard, and on Windows the DNS
// override's NRPT rule. Run by the package's removal scripts
// (Linux) and the MSI (Windows) with root or SYSTEM rights, after the service
// has stopped.
//
// Each step runs even when another fails: blockpage.Uninstall refuses to
// delete the key from a CA folder that isn't owned by root/SYSTEM or
// Administrators (someone else may have pointed it elsewhere), and that
// mustn't leave the NRPT rule behind.
func uninstallCleanup() error {
	var failed error
	// olm's default folder (where Windows versions before 1.7 kept the CA)
	// and, on Windows, the one tunnels use now.
	dirs := []string{blockpage.DefaultDir()}
	if dir := tunnel.BlockPageDir(); dir != "" {
		dirs = append(dirs, dir)
	}
	for _, dir := range dirs {
		if err := blockpage.Uninstall(dir); err != nil {
			logger.Error("Uninstall cleanup: %v", err)
			failed = errors.Join(failed, err)
		}
	}
	// A tunnel that didn't stop cleanly leaves the forwarding guard table
	// (Linux only; elsewhere this does nothing).
	if err := olmdns.RemoveForwardGuard(); err != nil {
		logger.Error("Uninstall cleanup: removing the DNS forwarding guard: %v", err)
		failed = errors.Join(failed, err)
	}
	if err := uninstallDNSCleanup(); err != nil {
		logger.Error("Uninstall cleanup: %v", err)
		failed = errors.Join(failed, err)
	}
	if failed != nil {
		return failed
	}
	logger.Info("Uninstall cleanup done")
	return nil
}
