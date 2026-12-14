package peers

// Drivetek: tests for cleanSiteAllowedIPs, precheckSite, the claim and owner
// indexes, the subnet reference counts and the relay endpoint.

import (
	"slices"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func testPublicKey(t *testing.T) string {
	t.Helper()
	k, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey().String()
}

func TestCleanSiteAllowedIPs(t *testing.T) {
	key := testPublicKey(t)
	site := SiteConfig{
		SiteId:        1,
		PublicKey:     key,
		RemoteSubnets: []string{" 10.0.0.0/24 ", "", "10.0.0.0/24", "10.1.0.0/16"},
		Aliases:       []Alias{{Alias: "a", AliasAddress: " 10.2.0.1"}, {Alias: "blank", AliasAddress: " "}},
	}
	if err := cleanSiteAllowedIPs(&site); err != nil {
		t.Fatalf("padded and blank entries refused the site: %v", err)
	}
	if !slices.Equal(site.RemoteSubnets, []string{"10.0.0.0/24", "10.1.0.0/16"}) {
		t.Errorf("subnets %q", site.RemoteSubnets)
	}
	if len(site.Aliases) != 1 || site.Aliases[0].AliasAddress != "10.2.0.1" {
		t.Errorf("aliases %+v", site.Aliases)
	}

	bad := SiteConfig{SiteId: 2, PublicKey: key, RemoteSubnets: []string{"10.0.0.0/24", "nope"}}
	if cleanSiteAllowedIPs(&bad) == nil {
		t.Error("a site with a key and a bad subnet was accepted")
	}

	// Without a key (JIT, alias-only) bad entries are dropped, not fatal.
	keyless := SiteConfig{SiteId: 3, RemoteSubnets: []string{"nope", "10.3.0.0/16"}, Aliases: []Alias{{Alias: "x", AliasAddress: "bad"}, {Alias: "y", AliasAddress: "10.3.0.1"}}}
	if err := cleanSiteAllowedIPs(&keyless); err != nil {
		t.Fatalf("keyless site refused: %v", err)
	}
	if !slices.Equal(keyless.RemoteSubnets, []string{"10.3.0.0/16"}) || len(keyless.Aliases) != 1 || keyless.Aliases[0].Alias != "y" {
		t.Errorf("keyless site kept %+v", keyless)
	}
}

// A bad endpoint or server IP refuses an add or update before the old
// peer, alias records or claims are touched.
func TestPrecheckRefusesBeforeChanges(t *testing.T) {
	pm := newExitNodeTestManager(false)
	key := testPublicKey(t)
	old := SiteConfig{SiteId: 1, PublicKey: key, Endpoint: "203.0.113.5:51820", ServerIP: "100.90.128.1", RemoteSubnets: []string{"10.0.0.0/24"}}
	pm.peers[1] = old
	pm.claimAllowedIP(1, "10.0.0.0/24")

	upd := old
	upd.Endpoint = "203.0.113.5:99999"
	upd.RemoteSubnets = []string{"10.9.0.0/24"}
	if err := pm.UpdatePeer(upd); err == nil {
		t.Fatal("UpdatePeer accepted a bad endpoint")
	}
	upd = old
	upd.ServerIP = "100.90.128.1/32/1"
	if err := pm.UpdatePeer(upd); err == nil {
		t.Fatal("UpdatePeer accepted a bad server IP")
	}
	if !slices.Equal(pm.peers[1].RemoteSubnets, old.RemoteSubnets) || pm.allowedIPOwners["10.0.0.0/24"] != 1 || len(pm.allowedIPClaims) != 1 {
		t.Errorf("refused update changed state: %+v, owners %v", pm.peers[1], pm.allowedIPOwners)
	}

	if err := pm.AddPeer(SiteConfig{SiteId: 2, PublicKey: key, Endpoint: "203.0.113.6:0x", ServerIP: "100.90.128.2", RemoteSubnets: []string{"10.2.0.0/24"}}); err == nil {
		t.Fatal("AddPeer accepted a bad endpoint")
	}
	if _, ok := pm.allowedIPClaims["10.2.0.0/24"]; ok || pm.siteClaims[2] != nil {
		t.Error("refused add left a claim")
	}
}

func TestClaimIndexes(t *testing.T) {
	pm := newExitNodeTestManager(false)
	pm.claimAllowedIP(1, "10.0.0.0/24")
	pm.claimAllowedIP(2, "10.0.0.0/24")
	pm.claimAllowedIP(2, "10.2.0.0/24")
	if got := pm.getOwnedAllowedIPs(1); !slices.Equal(got, []string{"10.0.0.0/24"}) {
		t.Errorf("site 1 owns %v", got)
	}
	if got := pm.getOwnedAllowedIPs(2); !slices.Equal(got, []string{"10.2.0.0/24"}) {
		t.Errorf("site 2 owns %v", got)
	}
	newOwner, promoted := pm.releaseAllowedIP(1, "10.0.0.0/24")
	if !promoted || newOwner != 2 {
		t.Fatalf("promotion: %d %v", newOwner, promoted)
	}
	got := pm.getOwnedAllowedIPs(2)
	slices.Sort(got)
	if !slices.Equal(got, []string{"10.0.0.0/24", "10.2.0.0/24"}) {
		t.Errorf("site 2 owns %v after promotion", got)
	}
	if pm.siteClaims[1] != nil || pm.siteOwned[1] != nil {
		t.Errorf("site 1 still indexed: claims %v owned %v", pm.siteClaims[1], pm.siteOwned[1])
	}
	pm.releaseAllowedIP(2, "10.0.0.0/24")
	pm.releaseAllowedIP(2, "10.2.0.0/24")
	if len(pm.siteClaims) != 0 || len(pm.siteOwned) != 0 || len(pm.allowedIPOwners) != 0 || len(pm.allowedIPClaims) != 0 {
		t.Errorf("left behind: claims %v owned %v", pm.siteClaims, pm.siteOwned)
	}
}

func TestSubnetRefs(t *testing.T) {
	pm := newExitNodeTestManager(false)
	if got := pm.refSubnetsLocked([]string{"a", "b"}); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("first ref added %v", got)
	}
	if got := pm.refSubnetsLocked([]string{"b", "c"}); !slices.Equal(got, []string{"c"}) {
		t.Errorf("second ref added %v", got)
	}
	if got := pm.unrefSubnetsLocked([]string{"a", "b"}); !slices.Equal(got, []string{"a"}) {
		t.Errorf("first unref removed %v", got)
	}
	if got := pm.unrefSubnetsLocked([]string{"b", "c", "never"}); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("second unref removed %v", got)
	}
	if len(pm.subnetRefs) != 0 {
		t.Errorf("refs left: %v", pm.subnetRefs)
	}
}

func TestRelayEndpointKeepsRelayPort(t *testing.T) {
	cases := []struct {
		site SiteConfig
		want string
	}{
		{SiteConfig{RelayEndpoint: "203.0.113.9", RelayPort: 21820}, "203.0.113.9:21820"},
		{SiteConfig{RelayEndpoint: "2001:db8::9", RelayPort: 21820}, "[2001:db8::9]:21820"},
		{SiteConfig{RelayEndpoint: "203.0.113.9:1234", RelayPort: 21820}, "203.0.113.9:21820"},
		{SiteConfig{RelayEndpoint: "relay.example"}, "relay.example:51820"},
	}
	for _, c := range cases {
		if got := relayEndpoint(c.site); got != c.want {
			t.Errorf("relayEndpoint(%+v) = %q, want %q", c.site, got, c.want)
		}
	}
}

// An update keeps the relay port RelayPeer recorded (it isn't on the wire)
// while the relay host stays the same.
func TestCarryRelayKeepsRelayPort(t *testing.T) {
	old := SiteConfig{RelayEndpoint: "203.0.113.9", RelayPort: 21820}
	for _, c := range []struct {
		update   SiteConfig
		wantHost string
		wantPort uint16
	}{
		{SiteConfig{}, "203.0.113.9", 21820},
		{SiteConfig{RelayEndpoint: "203.0.113.9"}, "203.0.113.9", 21820},
		{SiteConfig{RelayEndpoint: "203.0.113.9:51820"}, "203.0.113.9:51820", 21820},
		{SiteConfig{RelayEndpoint: "198.51.100.1"}, "198.51.100.1", 0},
		{SiteConfig{RelayEndpoint: "203.0.113.9", RelayPort: 1234}, "203.0.113.9", 1234},
	} {
		got := c.update
		carryRelay(&got, old)
		if got.RelayEndpoint != c.wantHost || got.RelayPort != c.wantPort {
			t.Errorf("update %+v: got %q:%d, want %q:%d", c.update, got.RelayEndpoint, got.RelayPort, c.wantHost, c.wantPort)
		}
	}
	got := SiteConfig{RelayEndpoint: "203.0.113.9"}
	carryRelay(&got, SiteConfig{RelayEndpoint: "203.0.113.9"})
	if got.RelayPort != 0 {
		t.Errorf("a port appeared from an unrelayed site: %d", got.RelayPort)
	}
	if e := relayEndpoint(func() SiteConfig { s := SiteConfig{}; carryRelay(&s, old); return s }()); e != "203.0.113.9:21820" {
		t.Errorf("relay endpoint after an update: %s", e)
	}
}
