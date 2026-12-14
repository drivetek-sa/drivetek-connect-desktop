package ui

import (
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
)

func TestSiteExitNodeLabel(t *testing.T) {
	now := time.Now()
	server := &peerInput{Name: "Server", Connected: true}
	peers := []peerInput{
		{ID: 1, Name: "in-use", Connected: true, IsGateway: true, CanBeGateway: true},
		{ID: 2, Name: "available", Connected: true, CanBeGateway: true},
		{ID: 3, Name: "plain", Connected: true},
		// The active exit node may be missing from the cached list (another org's cache).
		{ID: 4, Name: "in-use-uncached", Connected: true, IsGateway: true},
	}
	sites := newSiteTracker().update(server, peers, now)

	want := map[string]string{
		"Server":          "",
		"in-use":          exitNodeInUse,
		"available":       exitNodeAvailable,
		"plain":           "",
		"in-use-uncached": exitNodeInUse,
	}
	if len(sites) != len(want) {
		t.Fatalf("got %d sites, want %d", len(sites), len(want))
	}
	for _, s := range sites {
		if s.ExitNode != want[s.Name] {
			t.Errorf("%s: ExitNode = %q, want %q", s.Name, s.ExitNode, want[s.Name])
		}

		var row *MenuItem
		items := siteDetail(s, now)
		for i := range items {
			if items[i].Kind == MenuKindDetail && items[i].Label == "Exit Node" {
				row = &items[i]
			}
		}
		switch {
		case want[s.Name] == "" && row != nil:
			t.Errorf("%s: menu has an Exit Node row (%q), want none", s.Name, row.Value)
		case want[s.Name] != "" && (row == nil || row.Value != want[s.Name]):
			t.Errorf("%s: menu Exit Node row = %v, want %q", s.Name, row, want[s.Name])
		}
	}
}

func TestExitNodeSiteIDs(t *testing.T) {
	exitNodeMu.Lock()
	saved, savedOrg := exitNodeList, exitNodeListOrg
	exitNodeList = usableGateways([]api.SiteResource{
		{SiteResourceID: 1, Enabled: true, SiteIDs: []int{5, 6}},
		{SiteResourceID: 2, Enabled: false, SiteIDs: []int{7}}, // disabled: not usable
	})
	exitNodeListOrg = "org"
	exitNodeMu.Unlock()
	t.Cleanup(func() {
		exitNodeMu.Lock()
		exitNodeList, exitNodeListOrg = saved, savedOrg
		exitNodeMu.Unlock()
	})

	ids := exitNodeSiteIDs("org")
	if !ids[5] || !ids[6] || len(ids) != 2 {
		t.Errorf("exitNodeSiteIDs(org) = %v, want sites 5 and 6", ids)
	}
	if ids := exitNodeSiteIDs("other"); len(ids) != 0 {
		t.Errorf("exitNodeSiteIDs(other) = %v, want none", ids)
	}
}
