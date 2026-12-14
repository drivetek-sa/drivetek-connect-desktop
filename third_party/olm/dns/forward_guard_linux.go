//go:build linux

package dns

// Drivetek: keep LAN hosts away from the DNS proxy on a host that forwards.
//
// fromThisHost serves only packets from the tunnel IP, but on a Linux host
// with IP forwarding and a generic MASQUERADE rule out of the tunnel (a
// Docker host or a hand-made router, say), a LAN host's query to the proxy
// IP is forwarded, rewritten to the tunnel IP in postrouting, and passes. A
// forwarded packet never comes from this host (its own go through the
// output hook), so while the proxy runs an nftables table drops forwarded
// packets to the proxy IP, before any NAT. Packets that came in on a local
// container or VM bridge (localBridgePrefixes) are let through, since
// containers on this host get the proxy IP as their DNS server. The proxy
// works without the table, so a failure (no nf_tables, not root) is only
// logged.

import (
	"fmt"
	"net/netip"
	"os"

	"github.com/fosrl/newt/logger"
	"github.com/google/nftables"
	"github.com/google/nftables/expr"
)

const forwardGuardTable = "olm_dns_proxy"

// installForwardGuard adds the table that drops forwarded packets to
// proxyIP, replacing one left by a run that did not stop cleanly. It
// reports whether the table is in place.
func installForwardGuard(proxyIP netip.Addr) bool {
	if !proxyIP.Is4() {
		return false
	}
	if os.Geteuid() != 0 {
		logger.Debug("DNS proxy: not root, not adding the forwarding guard")
		return false
	}
	if err := addForwardGuard(proxyIP); err != nil {
		logger.Warn("DNS proxy: could not add the nftables rule that keeps forwarded traffic from the proxy: %v", err)
		return false
	}
	return true
}

func addForwardGuard(proxyIP netip.Addr) error {
	if err := removeForwardGuardTable(); err != nil {
		logger.Debug("DNS proxy: removing an old forwarding guard: %v", err)
	}
	conn := &nftables.Conn{}
	table := conn.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: forwardGuardTable})
	forward := conn.AddChain(&nftables.Chain{
		Name:     "forward",
		Table:    table,
		Type:     nftables.ChainTypeFilter,
		Hooknum:  nftables.ChainHookForward,
		Priority: nftables.ChainPriorityFilter,
	})
	for _, exprs := range forwardGuardRules(proxyIP) {
		conn.AddRule(&nftables.Rule{Table: table, Chain: forward, Exprs: exprs})
	}
	if err := conn.Flush(); err != nil {
		return fmt.Errorf("apply nftables table: %w", err)
	}
	return nil
}

// localBridgePrefixes are the interface name prefixes of container and VM
// bridges on this host (Docker, podman, libvirt, CNI, LXC/LXD, Incus, and
// veth for routed setups). Their forwarded queries to the proxy IP are
// accepted (Drivetek): with systemd-resolved, Docker copies the tunnel
// link's DNS server, the proxy IP, into containers on the default bridge,
// whose queries then reach the proxy forwarded and MASQUERADEd to the
// tunnel IP. These bridges belong to software on this host, not to the
// LAN, so they get what the host gets.
var localBridgePrefixes = []string{
	"docker", "br-", "virbr", "cni", "podman", "veth", "lxcbr", "lxdbr", "incusbr",
}

// forwardGuardRules are the forward chain's rules, in order: accept
// forwarded packets to proxyIP that came in on a local container or VM
// bridge (localBridgePrefixes), then drop every other forwarded packet to
// proxyIP, such as one from a LAN host on a physical or uplink interface.
func forwardGuardRules(proxyIP netip.Addr) [][]expr.Any {
	ip := proxyIP.As4()
	daddr := func() []expr.Any {
		return []expr.Any{
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ip[:]},
		}
	}
	var rules [][]expr.Any
	for _, prefix := range localBridgePrefixes {
		// ip daddr == proxyIP iifname "prefix*" accept. Comparing only the
		// prefix's bytes of the name is how nft matches a trailing *.
		rules = append(rules, append(daddr(),
			&expr.Meta{Key: expr.MetaKeyIIFNAME, Register: 1},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte(prefix)},
			&expr.Verdict{Kind: expr.VerdictAccept},
		))
	}
	// ip daddr == proxyIP drop
	return append(rules, append(daddr(), &expr.Verdict{Kind: expr.VerdictDrop}))
}

// removeForwardGuard removes the table installForwardGuard added.
func removeForwardGuard() {
	if err := removeForwardGuardTable(); err != nil {
		logger.Warn("DNS proxy: could not remove the forwarding guard: %v", err)
	}
}

func removeForwardGuardTable() error {
	conn := &nftables.Conn{}
	tables, err := conn.ListTablesOfFamily(nftables.TableFamilyIPv4)
	if err != nil {
		return fmt.Errorf("list nftables tables: %w", err)
	}
	for _, t := range tables {
		if t.Name == forwardGuardTable {
			conn.DelTable(t)
			return conn.Flush()
		}
	}
	return nil
}

// RemoveForwardGuard removes the olm_dns_proxy nftables table if it exists
// (Drivetek), for an uninstall cleanup after a run that did not stop
// cleanly. It needs root; with nothing to remove it does nothing.
func RemoveForwardGuard() error {
	return removeForwardGuardTable()
}
