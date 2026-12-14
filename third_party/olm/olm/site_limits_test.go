package olm

// Drivetek: tests for maxSiteEntriesPerMessage.

import (
	"testing"

	"github.com/fosrl/olm/peers"
)

func TestCheckSiteEntries(t *testing.T) {
	sites := []peers.SiteConfig{
		{RemoteSubnets: make([]string, maxSiteEntriesPerMessage-1), Aliases: make([]peers.Alias, 1)},
	}
	if err := checkSiteEntries("olm/sync", siteEntries(sites)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	sites = append(sites, peers.SiteConfig{RemoteSubnets: []string{"10.0.0.0/24"}})
	if checkSiteEntries("olm/sync", siteEntries(sites)) == nil {
		t.Error("over the limit accepted")
	}
}
