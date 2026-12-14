//go:build !linux

package dns

import "net/netip"

// installForwardGuard is Linux only (Drivetek; see forward_guard_linux.go).
func installForwardGuard(netip.Addr) bool { return false }

func removeForwardGuard() {}

// RemoveForwardGuard does nothing off Linux (Drivetek; see
// forward_guard_linux.go).
func RemoveForwardGuard() error { return nil }
