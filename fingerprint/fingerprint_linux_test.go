package fingerprint

import "testing"

// TestGatherDevicePosture runs the real checks on this machine; it only
// verifies they complete and fill in the basics.
func TestGatherDevicePosture(t *testing.T) {
	fp, postures := gatherDevicePosture()
	if fp.Platform != "linux" || fp.Hostname == "" || fp.KernelVersion == "" || fp.PlatformFingerprint == "" {
		t.Fatalf("incomplete fingerprint: %+v", fp)
	}
	t.Logf("fingerprint: %+v", *fp)
	t.Logf("postures: %+v", *postures)
}

// Only an input chain that drops traffic counts as a firewall; the
// tunnel's own tables and NetworkManager's sharing tables never do.
func TestNftInputFiltered(t *testing.T) {
	const meta = `{"metainfo":{"version":"1.1.1","json_schema_version":1}}`
	for name, c := range map[string]struct {
		ruleset string
		want    bool
	}{
		"empty": {`{"nftables":[` + meta + `]}`, false},
		"olm dns proxy": {`{"nftables":[` + meta + `,
			{"table":{"family":"inet","name":"olm_dns_proxy"}},
			{"chain":{"family":"inet","table":"olm_dns_proxy","name":"input","type":"filter","hook":"input","policy":"drop"}},
			{"rule":{"family":"inet","table":"olm_dns_proxy","chain":"input","expr":[{"drop":null}]}}]}`, false},
		"nm shared": {`{"nftables":[` + meta + `,
			{"chain":{"family":"ip","table":"nm-shared-wlan0","name":"filter_forward","type":"filter","hook":"forward","policy":"accept"}},
			{"rule":{"family":"ip","table":"nm-shared-wlan0","chain":"filter_forward","expr":[{"reject":null}]}}]}`, false},
		"accepting input": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"accept":null}]}}]}`, false},
		"nat only": {`{"nftables":[` + meta + `,
			{"chain":{"family":"ip","table":"nat","name":"POSTROUTING","type":"nat","hook":"postrouting","policy":"accept"}},
			{"rule":{"family":"ip","table":"nat","chain":"POSTROUTING","expr":[{"masquerade":null}]}}]}`, false},
		"forward drop only": {`{"nftables":[` + meta + `,
			{"chain":{"family":"ip","table":"filter","name":"FORWARD","type":"filter","hook":"forward","policy":"drop"}}]}`, false},
		"drop policy": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"drop"}}]}`, true},
		"reject rule": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"eth0"}},{"reject":{"type":"icmpx","expr":"port-unreachable"}}]}}]}`, true},
		"drop in jumped chain": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"chain":{"family":"inet","table":"filter","name":"blocked"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"jump":{"target":"blocked"}}]}},
			{"rule":{"family":"inet","table":"filter","chain":"blocked","expr":[{"drop":null}]}}]}`, true},
		"drop in inline vmap": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"vmap":{"key":{"ct":{"key":"state"}},"data":{"set":[["established",{"accept":null}],["invalid",{"drop":null}]]}}}]}}]}`, true},
		"accepting inline vmap": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"vmap":{"key":{"ct":{"key":"state"}},"data":{"set":[["established",{"accept":null}],["related",{"accept":null}]]}}}]}}]}`, false},
		"vmap jump to dropping chain": {`{"nftables":[` + meta + `,
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"chain":{"family":"inet","table":"filter","name":"wan"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"vmap":{"key":{"meta":{"key":"iifname"}},"data":{"set":[["eth0",{"jump":{"target":"wan"}}]]}}}]}},
			{"rule":{"family":"inet","table":"filter","chain":"wan","expr":[{"reject":null}]}}]}`, true},
		"drop in named vmap": {`{"nftables":[` + meta + `,
			{"map":{"family":"inet","table":"filter","name":"blocked","type":"ipv4_addr","map":"verdict","elem":[["203.0.113.1",{"drop":null}]]}},
			{"chain":{"family":"inet","table":"filter","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"rule":{"family":"inet","table":"filter","chain":"input","expr":[{"vmap":{"key":{"payload":{"protocol":"ip","field":"saddr"}},"data":"@blocked"}}]}}]}`, true},
		"named vmap in olm table": {`{"nftables":[` + meta + `,
			{"map":{"family":"inet","table":"olm_x","name":"m","map":"verdict","elem":[["a",{"drop":null}]]}},
			{"chain":{"family":"inet","table":"olm_x","name":"input","type":"filter","hook":"input","policy":"accept"}},
			{"rule":{"family":"inet","table":"olm_x","chain":"input","expr":[{"vmap":{"data":"@m"}}]}}]}`, false},
		"not json": {"table inet filter {\n}", false},
	} {
		if got := nftInputFiltered(c.ruleset); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestIptablesInputFiltered(t *testing.T) {
	for out, want := range map[string]bool{
		"-P INPUT ACCEPT\n":                           false,
		"-P INPUT ACCEPT\n-A INPUT -i lo -j ACCEPT\n": false,
		"-P INPUT DROP\n":                             true,
		"-P INPUT ACCEPT\n-A INPUT -p tcp --dport 22 -j REJECT --reject-with tcp-reset\n": true,
		"-P INPUT ACCEPT\n-A INPUT -s 10.0.0.0/8 -j DROP\n":                               true,
		// Drops in a user chain INPUT jumps to count; in one it doesn't, not.
		"-P INPUT ACCEPT\n-N ufw-user-input\n-A INPUT -j ufw-user-input\n-A ufw-user-input -p tcp --dport 23 -j DROP\n": true,
		"-P INPUT ACCEPT\n-N blocked\n-A INPUT -s 192.0.2.0/24 -g blocked\n-A blocked -j REJECT\n":                      true,
		"-P INPUT ACCEPT\n-P FORWARD DROP\n-N DOCKER\n-A FORWARD -j DOCKER\n-A DOCKER -j DROP\n":                        false,
		"-P INPUT ACCEPT\n-N quiet\n-A INPUT -j quiet\n-A quiet -j ACCEPT\n":                                            false,
	} {
		if got := iptablesInputFiltered(out); got != want {
			t.Errorf("%q: %v, want %v", out, got, want)
		}
	}
}
