package managers

import (
	"strings"
	"testing"
)

func TestParseSHA256Sums(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	got := parseSHA256Sums(strings.Join([]string{
		sum + "  drivetek-connect_linux_amd64",
		strings.ToUpper(sum) + " *drivetek-connect_windows_installer.msi",
		"",
		"not a checksum line at all",
	}, "\n"))
	if len(got) != 2 || got["drivetek-connect_linux_amd64"] != sum || got["drivetek-connect_windows_installer.msi"] != sum {
		t.Fatalf("parseSHA256Sums = %v", got)
	}

	r := &cliRelease{Version: "v1.4", AssetDigests: got}
	url, digest, err := r.asset("drivetek-connect_linux_amd64")
	if err != nil || digest != sum ||
		url != "https://github.com/drivetek-sa/drivetek-connect-cli/releases/download/v1.4/drivetek-connect_linux_amd64" {
		t.Fatalf("asset = %q, %q, %v", url, digest, err)
	}
	if _, _, err := r.asset("drivetek-connect_linux_riscv64"); err == nil {
		t.Fatal("an asset without a checksum was accepted")
	}
}
