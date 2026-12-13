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
	// pangolin-windows-<version> on Windows, pangolin-linux-<version> on Linux,
	// with the upstream version, as from the stock client.
	return fmt.Sprintf("pangolin-%s-%s", runtime.GOOS, Reported())
}
