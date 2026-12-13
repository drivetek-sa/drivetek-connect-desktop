package version

// Number is the app version: the Drivetek Connect number all the Drivetek apps
// share and release together ("1.0", "1.1"...). It is set at build time via
// -ldflags (see the Makefile's VERSION variable):
//
//	go build -ldflags "-X github.com/t1nk333r/drivetek-connect-desktop/version.Number=<version>"
//
// A plain `go build` leaves it as "dev". The updater compares it.
var Number = "dev"

// Upstream is the upstream client release this build is rebased on, from the
// UPSTREAM_VERSION file through the Makefile ("0.19.2"). Empty in a plain
// `go build`.
var Upstream = ""

// Display is the version as shown: "1.0 - 0.19.2".
func Display() string {
	if Upstream == "" {
		return Number
	}
	return Number + " - " + Upstream
}

// Reported is the version the tunnel reports to the server (olm): the
// upstream release, which the server may compare against its own features.
func Reported() string {
	if Upstream == "" {
		return Number
	}
	return Upstream
}
