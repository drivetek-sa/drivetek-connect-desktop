package version

import (
	"fmt"
	"runtime"
)

func Arch() string {
	switch runtime.GOARCH {
	case "arm", "arm64", "amd64":
		return runtime.GOARCH
	case "386":
		return "x86"
	default:
		panic("Unrecognized GOARCH")
	}
}

func UserAgent() string {
	// drivetek-connect-windows-<version> on Windows,
	// drivetek-connect-linux-<version> on Linux, with the Drivetek version
	// (NAMING.md in the drivetek-connect umbrella repository). The server
	// only records it.
	return fmt.Sprintf("drivetek-connect-%s-%s", runtime.GOOS, Number)
}
