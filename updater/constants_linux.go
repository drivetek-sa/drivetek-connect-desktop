package updater

import (
	"os"
	"runtime"
	"strings"
)

const (
	// latestVersionPath is the signed Linux manifest on the update server.
	latestVersionPath = "/drivetek-connect-desktop/linux-client/latest.sig"
	// packageFormatFile is written by each package (deb, rpm, Arch) to say how
	// this copy was installed; see packaging/linux/nfpm.yaml. The AUR package
	// replaces it with formatAUR.
	packageFormatFile = "/usr/share/drivetek-connect-client/package-format"
)

// Package formats, as written to packageFormatFile.
const (
	formatDeb  = "deb"
	formatRPM  = "rpm"
	formatArch = "archlinux"
	formatAUR  = "aur"
	formatNone = ""
)

// packageFormat reports how this copy was installed, or formatNone for a
// build installed by hand.
func packageFormat() string {
	b, err := os.ReadFile(packageFormatFile)
	if err != nil {
		return formatNone
	}
	return strings.TrimSpace(string(b))
}

// candidatePattern returns the prefix and suffix around the version in the
// names of update files for this machine:
// drivetek-connect-client-<arch>-<version> followed by .deb, .rpm or
// .pkg.tar.zst. AUR and hand-installed builds look at the .deb entries only
// to learn the latest version.
//
// Versions before 1.5 look for drivetek-connect-<arch>-<version>.*, the
// package's earlier name. The manifest keeps listing the packages under
// that name too, so they still update; see docs/dev/updates.md.
func candidatePattern() (prefix, suffix string) {
	prefix = "drivetek-connect-client-" + runtime.GOARCH + "-"
	switch packageFormat() {
	case formatRPM:
		return prefix, ".rpm"
	case formatArch:
		return prefix, ".pkg.tar.zst"
	}
	return prefix, ".deb"
}
