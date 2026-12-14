//go:build linux

package dns

// Drivetek: the forwarding guard's rules. Applying them needs root, so this
// checks what would be applied.

import (
	"bytes"
	"net/netip"
	"testing"

	"github.com/google/nftables/expr"
)

func TestForwardGuardRulesExemptLocalBridges(t *testing.T) {
	proxy := netip.MustParseAddr("100.96.128.1")
	rules := forwardGuardRules(proxy)
	if len(rules) != len(localBridgePrefixes)+1 {
		t.Fatalf("%d rules, want %d", len(rules), len(localBridgePrefixes)+1)
	}
	want := proxy.As4()
	for i, r := range rules {
		cmp, ok := r[1].(*expr.Cmp)
		if p, pok := r[0].(*expr.Payload); !pok || p.Offset != 16 || p.Len != 4 || !ok || !bytes.Equal(cmp.Data, want[:]) {
			t.Fatalf("rule %d does not start with ip daddr == %s", i, proxy)
		}
		verdict, ok := r[len(r)-1].(*expr.Verdict)
		if !ok {
			t.Fatalf("rule %d has no verdict", i)
		}
		if i == len(rules)-1 {
			if verdict.Kind != expr.VerdictDrop || len(r) != 3 {
				t.Errorf("last rule is not a plain drop: %+v", r)
			}
			continue
		}
		meta, ok := r[2].(*expr.Meta)
		name, nok := r[3].(*expr.Cmp)
		if !ok || meta.Key != expr.MetaKeyIIFNAME || !nok || string(name.Data) != localBridgePrefixes[i] || verdict.Kind != expr.VerdictAccept {
			t.Errorf("rule %d is not iifname %q* accept", i, localBridgePrefixes[i])
		}
	}
	for _, p := range []string{"docker", "br-", "virbr", "cni", "podman", "veth", "lxcbr", "lxdbr", "incusbr"} {
		found := false
		for _, q := range localBridgePrefixes {
			found = found || q == p
		}
		if !found {
			t.Errorf("%s* is not exempt", p)
		}
	}
	// A LAN bridge named like br0 (a physical NIC enslaved to it) is not
	// exempt: "br-" needs the hyphen Docker's bridges have.
	for _, q := range localBridgePrefixes {
		if q == "br" || q == "eth" || q == "en" || q == "wl" {
			t.Errorf("%s* would exempt LAN interfaces", q)
		}
	}
}
