package peers

// Drivetek: tests for the UAPI value checks in wgkey.go.

import "testing"

func TestCheckUAPIValue(t *testing.T) {
	for _, ok := range []string{"203.0.113.5:51820", "[2001:db8::1]:51820", "site.example:443"} {
		if err := CheckUAPIValue(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "1.2.3.4:51820\npublic_key=abc", "a b", "x\r", "k=v", "\x00"} {
		if CheckUAPIValue(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCheckAllowedIP(t *testing.T) {
	if err := CheckAllowedIP("10.0.0.0/24"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"10.0.0.1", "10.0.0.0/24\nendpoint=1.2.3.4:1", "x/8"} {
		if CheckAllowedIP(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCheckEndpoint(t *testing.T) {
	for _, ok := range []string{"203.0.113.5:51820", "[2001:db8::1]:51820"} {
		if err := CheckEndpoint(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	// Each passes CheckUAPIValue but fails IpcSet part way through.
	for _, bad := range []string{"203.0.113.5:99999", "203.0.113.5", "site.example:443", "203.0.113.5:-1"} {
		if CheckEndpoint(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Drivetek: a bad subnet or alias address is refused before it is claimed,
// so no claim or record is left behind.
func TestBadAllowedIPsAreNotClaimed(t *testing.T) {
	pm := newExitNodeTestManager(false)
	pm.peers[1] = SiteConfig{SiteId: 1}

	if err := pm.AddRemoteSubnet(1, "10.0.0.0/33"); err == nil {
		t.Error("AddRemoteSubnet accepted a bad subnet")
	}
	if err := pm.AddAlias(1, Alias{Alias: "a.internal", AliasAddress: "not-an-ip"}); err == nil {
		t.Error("AddAlias accepted a bad address")
	}
	pm.mu.Lock()
	err := pm.addAllowedIp(1, "x/8")
	pm.mu.Unlock()
	if err == nil {
		t.Error("addAllowedIp accepted a bad prefix")
	}
	// Drivetek: refused for a site with a key; blank entries are skipped
	// (see cleanSiteAllowedIPs).
	key := testPublicKey(t)
	if err := pm.AddPeer(SiteConfig{SiteId: 2, PublicKey: key, RemoteSubnets: []string{"10.1.0.0/16", " ", "bad"}}); err == nil {
		t.Error("AddPeer accepted a bad subnet")
	}
	if err := pm.UpdatePeer(SiteConfig{SiteId: 1, PublicKey: key, Aliases: []Alias{{Alias: "a", AliasAddress: ""}, {Alias: "b", AliasAddress: "not-an-ip"}}}); err == nil {
		t.Error("UpdatePeer accepted a bad alias address")
	}
	if len(pm.allowedIPOwners) != 0 || len(pm.allowedIPClaims) != 0 {
		t.Errorf("claims left behind: owners %v, claims %v", pm.allowedIPOwners, pm.allowedIPClaims)
	}
	if p := pm.peers[1]; len(p.RemoteSubnets) != 0 || len(p.Aliases) != 0 || len(p.AllowedIps) != 0 {
		t.Errorf("site 1 recorded bad values: %+v", p)
	}
	if _, ok := pm.peers[2]; ok {
		t.Error("site 2 was added")
	}
}
