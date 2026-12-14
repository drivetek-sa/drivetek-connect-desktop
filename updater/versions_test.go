package updater

import (
	"bytes"
	"strings"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/version"
)

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.5", "1.5", 0},
		{"1.5", "1.5.0", 0},
		{"1.6", "1.5", 1},
		{"1.5", "1.6", -1},
		{"1.10", "1.9", 1},
		{"2.0", "1.99.99", 1},
		{"1.5.1", "1.5", 1},
	} {
		got, err := compareVersions(tc.a, tc.b)
		if err != nil {
			t.Fatalf("compareVersions(%s, %s): %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("compareVersions(%s, %s) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	for _, bad := range []string{"", "1..2", "1.x", "1.-1", "1.70000"} {
		if _, err := compareVersions(bad, "1.0"); err == nil {
			t.Errorf("compareVersions(%q, 1.0) accepted a bad version", bad)
		}
	}
}

// With several newer versions in the manifest, findCandidate must pick the
// highest every time, not whichever the map happens to give first.
func TestFindCandidatePicksHighestVersion(t *testing.T) {
	saved := version.Number
	defer func() { version.Number = saved }()
	version.Number = "1.5"

	prefix, suffix := candidatePattern()
	files := fileList{
		prefix + "1.4" + suffix:   {downloadLocation: "https://example.com/1.4"},
		prefix + "1.6" + suffix:   {downloadLocation: "https://example.com/1.6"},
		prefix + "1.10" + suffix:  {downloadLocation: "https://example.com/1.10"},
		prefix + "1.9" + suffix:   {downloadLocation: "https://example.com/1.9"},
		prefix + "1.7.3" + suffix: {downloadLocation: "https://example.com/1.7.3"},
		"something-else-9.9.bin":  {downloadLocation: "https://example.com/other"},
	}
	for i := 0; i < 50; i++ {
		update, err := findCandidate(files)
		if err != nil {
			t.Fatal(err)
		}
		if update == nil || update.version != "1.10" || update.downloadLocation != "https://example.com/1.10" {
			t.Fatalf("got %+v, want version 1.10", update)
		}
	}

	version.Number = "1.10"
	update, err := findCandidate(files)
	if err != nil {
		t.Fatal(err)
	}
	if update != nil {
		t.Fatalf("got %+v when already on the newest version", update)
	}
}

func TestReadLimited(t *testing.T) {
	data, err := readLimited(strings.NewReader("abcd"), 4)
	if err != nil || string(data) != "abcd" {
		t.Fatalf("at the limit: got %q, %v", data, err)
	}
	if _, err := readLimited(strings.NewReader("abcde"), 4); err == nil {
		t.Fatal("over the limit: no error")
	}
	big := bytes.Repeat([]byte{'x'}, maxManifestSize+1)
	if _, err := readLimited(bytes.NewReader(big), maxManifestSize); err == nil {
		t.Fatal("manifest over maxManifestSize: no error")
	}
}

func TestCheckHTTPStatus(t *testing.T) {
	for _, code := range []int{200, 204, 299} {
		if err := checkHTTPStatus(code); err != nil {
			t.Errorf("%d: %v", code, err)
		}
	}
	for _, code := range []int{0, 199, 301, 404, 500} {
		if err := checkHTTPStatus(code); err == nil {
			t.Errorf("%d: no error", code)
		}
	}
}
