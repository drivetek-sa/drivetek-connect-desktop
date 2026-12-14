package dns

// Drivetek: the proxy serves only packets from this host's tunnel addresses.

import (
	"net/netip"
	"testing"
)

func udpPacketFrom(src [4]byte) []byte {
	p := make([]byte, 28)
	p[0] = 0x45
	p[9] = 17 // UDP
	copy(p[12:16], src[:])
	copy(p[16:20], []byte{100, 96, 128, 1})
	p[22], p[23] = 0, 53
	return p
}

func TestFromThisHost(t *testing.T) {
	p := &DNSProxy{tunnelIP: netip.MustParseAddr("100.90.128.5")}
	if !p.fromThisHost(udpPacketFrom([4]byte{100, 90, 128, 5})) {
		t.Error("a query from the tunnel IP was refused")
	}
	lan := udpPacketFrom([4]byte{192, 168, 1, 20})
	if p.fromThisHost(lan) {
		t.Error("a forwarded LAN query was accepted")
	}
	if !p.handlePacket(lan) {
		t.Error("handlePacket must drop a forwarded LAN query")
	}

	exitSrc := [4]byte{100, 89, 0, 7}
	if p.fromThisHost(udpPacketFrom(exitSrc)) {
		t.Error("the exit node address was accepted before it was set")
	}
	p.SetExitNodeSource(netip.AddrFrom4(exitSrc))
	if !p.fromThisHost(udpPacketFrom(exitSrc)) {
		t.Error("a query from the exit node address was refused")
	}
	p.SetExitNodeSource(netip.Addr{})
	if p.fromThisHost(udpPacketFrom(exitSrc)) {
		t.Error("the exit node address was still accepted after clearing")
	}

	// Without a tunnel IP nothing can be compared, so all pass as before.
	if !(&DNSProxy{}).fromThisHost(lan) {
		t.Error("a proxy without a tunnel IP refused a query")
	}
}
