package peers

// Drivetek: server-sent keys are checked and converted without newt's
// util.FixKey, which exits the process on bad base64.

import (
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func TestFixKey(t *testing.T) {
	k, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := k.PublicKey()
	got, err := FixKey(" " + pub.String() + "\n")
	if err != nil || got != keyHex(pub) || len(got) != 64 {
		t.Errorf("FixKey(valid) = %q, %v", got, err)
	}

	for _, bad := range []string{
		"",
		"not base64 !!",
		"AAAA",                            // valid base64, 3 bytes
		strings.Repeat("A", 44) + "\nx=y", // would inject a UAPI line
		strings.Repeat("A", 1000),
	} {
		if _, err := FixKey(bad); err == nil {
			t.Errorf("FixKey(%q) accepted a bad key", bad)
		}
		if err := ValidateKey(bad); err == nil {
			t.Errorf("ValidateKey(%q) accepted a bad key", bad)
		}
	}
}

func TestAddAndUpdatePeerRefuseBadKey(t *testing.T) {
	pm := &PeerManager{peers: map[int]SiteConfig{}}
	if err := pm.AddPeer(SiteConfig{SiteId: 1, PublicKey: "bad key"}); err == nil {
		t.Error("AddPeer accepted a malformed public key")
	}
	if err := pm.UpdatePeer(SiteConfig{SiteId: 1, PublicKey: "bad key"}); err == nil || !strings.Contains(err.Error(), "invalid WireGuard public key") {
		t.Errorf("UpdatePeer with a malformed key: %v", err)
	}
	if len(pm.peers) != 0 {
		t.Error("a refused peer was stored")
	}
}
