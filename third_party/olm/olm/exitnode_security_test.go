package olm

// Drivetek: tests for the exit node checks in connectExitNode.

import (
	"net/netip"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/tuntest"
)

const testExitNodeKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

// Drivetek: the same exit node spelled differently is the same exit node.
func TestExitNodeIdentity(t *testing.T) {
	base := ExitNodeConfig{PublicKey: testExitNodeKey, Endpoint: "Exit.example.com", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7"}
	want, err := exitNodeIdentityOf(base)
	if err != nil {
		t.Fatal(err)
	}
	same := []ExitNodeConfig{
		{PublicKey: testExitNodeKey, Endpoint: "exit.example.com:21820", ServerIP: "100.89.0.1/32", TunnelIP: "100.89.0.7/32"},
		{PublicKey: testExitNodeKey, Endpoint: "exit.example.com", RelayPort: 21820, ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7/32"},
	}
	for _, cfg := range same {
		if got, err := exitNodeIdentityOf(cfg); err != nil || got != want {
			t.Errorf("%+v: identity %+v (%v), want %+v", cfg, got, err, want)
		}
	}
	different := []ExitNodeConfig{
		{PublicKey: testExitNodeKey, Endpoint: "exit.example.com:51820", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7"},
		{PublicKey: testExitNodeKey, Endpoint: "exit.example.com", RelayPort: 51820, ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7"},
		{PublicKey: testExitNodeKey, Endpoint: "exit.example.com", ServerIP: "100.89.0.2", TunnelIP: "100.89.0.7"},
		{PublicKey: testExitNodeKey, Endpoint: "exit.example.com", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7/24"},
	}
	for _, cfg := range different {
		if got, err := exitNodeIdentityOf(cfg); err != nil || got == want {
			t.Errorf("%+v: identity %+v (%v) matches the base", cfg, got, err)
		}
	}
}

// Drivetek: a new exit node that fails its checks leaves the current one in
// place (removal happens only once the new one has resolved and passed).
func TestConnectExitNodeKeepsOldOnBadNew(t *testing.T) {
	dev := device.NewDevice(tuntest.NewChannelTUN().TUN(), conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "test: "))
	defer dev.Close()
	old := &ExitNodeConfig{Connect: true, PublicKey: testExitNodeKey, Endpoint: "192.0.2.1:21820", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7/32"}
	o := &Olm{dev: dev, exitNode: old}
	o.tunnelRunning.Store(true)

	// The same exit node, respelled: nothing to do.
	if err := o.connectExitNode(ExitNodeConfig{Connect: true, PublicKey: testExitNodeKey, Endpoint: "192.0.2.1", ServerIP: "100.89.0.1/32", TunnelIP: "100.89.0.7"}); err != nil {
		t.Fatalf("respelled exit node: %v", err)
	}
	if o.exitNode != old {
		t.Fatal("respelled exit node replaced the current one")
	}

	// A changed exit node whose endpoint fails the config value check.
	err := o.connectExitNode(ExitNodeConfig{Connect: true, PublicKey: testExitNodeKey, Endpoint: "192.0.2.2:21820\nx", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.8"})
	if err == nil {
		t.Fatal("bad endpoint accepted")
	}
	if o.exitNode != old {
		t.Error("the current exit node was removed before the new one was checked")
	}

	// Drivetek: a port out of range passes the value check but failed IpcSet
	// half way, after the old exit node was removed.
	err = o.connectExitNode(ExitNodeConfig{Connect: true, PublicKey: testExitNodeKey, Endpoint: "192.0.2.2:99999", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.8"})
	if err == nil {
		t.Fatal("endpoint with port 99999 accepted")
	}
	if o.exitNode != old {
		t.Error("the current exit node was removed for an endpoint with a bad port")
	}
}

func TestCheckExitNodeAddrs(t *testing.T) {
	o := &Olm{primaryTunnelIP: netip.MustParseAddr("100.90.128.5")}
	ok := ExitNodeConfig{TunnelIP: "100.89.0.7/32", ServerIP: "100.89.0.1"}
	if err := o.checkExitNodeAddrs(ok); err != nil {
		t.Errorf("valid exit node refused: %v", err)
	}
	for _, cfg := range []ExitNodeConfig{
		{TunnelIP: "100.90.128.5/32", ServerIP: "100.89.0.1"},
		{TunnelIP: "100.89.0.7", ServerIP: "100.90.128.5"},
		{TunnelIP: "not an ip", ServerIP: "100.89.0.1"},
	} {
		if err := o.checkExitNodeAddrs(cfg); err == nil {
			t.Errorf("exit node %+v accepted", cfg)
		}
	}
}

func TestConnectExitNodeRefusesBadKey(t *testing.T) {
	o := &Olm{}
	o.tunnelRunning.Store(true)
	err := o.connectExitNode(ExitNodeConfig{PublicKey: "bad", Endpoint: "x:1", ServerIP: "100.89.0.1", TunnelIP: "100.89.0.7"})
	if err == nil || !strings.Contains(err.Error(), "invalid WireGuard public key") {
		t.Errorf("connectExitNode with a bad key: %v", err)
	}
}
