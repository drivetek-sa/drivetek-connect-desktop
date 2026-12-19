package olm

import "sync"

// Drivetek patch (see DRIVETEK-PATCH.md): the tunnel's DNS match-domain
// patterns, handed to SetupDNSOverride without changing its signature on every
// platform. Only the Linux systemd-resolved configurator uses them, to route
// just those suffixes to the tunnel.

var (
	matchDomainsMu sync.Mutex
	matchDomains   []string
)

// SetMatchDomains records the match-domain patterns for the next
// SetupDNSOverride.
func SetMatchDomains(patterns []string) {
	matchDomainsMu.Lock()
	defer matchDomainsMu.Unlock()
	matchDomains = append([]string(nil), patterns...)
}

func currentMatchDomains() []string {
	matchDomainsMu.Lock()
	defer matchDomainsMu.Unlock()
	return append([]string(nil), matchDomains...)
}
