package updater

import (
	"runtime"
	"strings"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

// The Linux manifest lists each package under its name and, for copies from
// before 1.5, under the old name drivetek-connect-<arch>-<version>
// (scripts/generate-linux-manifest.sh). Each version must find only its own.
func TestFindCandidateWithLegacyNames(t *testing.T) {
	if packageFormat() != formatNone && packageFormat() != formatDeb {
		t.Skip("this machine has a non-deb Drivetek Connect package installed")
	}
	saved := version.Number
	defer func() { version.Number = saved }()
	version.Number = "1.5"

	arch := runtime.GOARCH
	files := fileList{
		"drivetek-connect-client-" + arch + "-1.6.deb":         {downloadLocation: "https://example.com/new.deb"},
		"drivetek-connect-client-" + arch + "-1.6.rpm":         {downloadLocation: "https://example.com/new.rpm"},
		"drivetek-connect-" + arch + "-1.6.deb":                {downloadLocation: "https://example.com/new.deb"},
		"drivetek-connect-" + arch + "-1.6.pkg.tar.zst":        {downloadLocation: "https://example.com/bridge.pkg.tar.zst"},
		"drivetek-connect-client-" + arch + "-1.6.pkg.tar.zst": {downloadLocation: "https://example.com/new.pkg.tar.zst"},
	}
	update, err := findCandidate(files)
	if err != nil {
		t.Fatal(err)
	}
	if update == nil || update.name != "drivetek-connect-client-"+arch+"-1.6.deb" || update.version != "1.6" {
		t.Fatalf("got %+v, want drivetek-connect-client-%s-1.6.deb", update, arch)
	}

	// What versions before 1.5 look for matches only the old-named lines.
	legacyPrefix := "drivetek-connect-" + arch + "-"
	for name := range files {
		if strings.HasPrefix(name, legacyPrefix) != !strings.HasPrefix(name, "drivetek-connect-client-") {
			t.Errorf("%s: the pre-1.5 prefix %s matches it: %v", name, legacyPrefix, strings.HasPrefix(name, legacyPrefix))
		}
	}
}
