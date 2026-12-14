package managers

import (
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMatchTunnelServiceNames(t *testing.T) {
	base := tunnelServiceBaseName("olm")
	all := []string{
		"Dnscache",
		base + "~0a1b2c3d",
		base,
		base + "x",                           // another tunnel's name
		base + "~",                           // no suffix
		base + "~not-hex",                    // not one of ours
		"drivetekconnecttunnel$OLM~ffff0000", // service names ignore case
	}
	got := matchTunnelServiceNames(all, base)
	want := []string{base, base + "~0a1b2c3d", "drivetekconnecttunnel$OLM~ffff0000"}
	if !slices.Equal(got, want) {
		t.Fatalf("matchTunnelServiceNames = %q, want %q", got, want)
	}
}

func TestFreshTunnelServiceName(t *testing.T) {
	base := tunnelServiceBaseName("olm")
	name, err := freshTunnelServiceName(base)
	if err != nil {
		t.Fatal(err)
	}
	if got := matchTunnelServiceNames([]string{name}, base); len(got) != 1 {
		t.Fatalf("fresh name %q is not matched", name)
	}
}

// The manager pipes must not let Everyone create pipe instances
// (FILE_APPEND_DATA) or change the DACL or owner, and clients must dial
// with no more than Everyone gets.
func TestManagerPipeAccess(t *testing.T) {
	const everyone = 0x12019b
	if everyone&(windows.FILE_APPEND_DATA|windows.WRITE_DAC|windows.WRITE_OWNER) != 0 {
		t.Fatal("Everyone's pipe access includes create-instance, WRITE_DAC or WRITE_OWNER")
	}
	// GENERIC_READ on a pipe maps to FILE_GENERIC_READ.
	dial := uint32(windows.FILE_GENERIC_READ | windows.FILE_WRITE_DATA)
	if managerPipeClientAccess != windows.GENERIC_READ|windows.FILE_WRITE_DATA || dial&^everyone != 0 {
		t.Fatalf("client access %#x is not within Everyone's %#x", dial, everyone)
	}
}
