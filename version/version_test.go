package version

import (
	"runtime"
	"testing"
)

func TestDisplayAndReported(t *testing.T) {
	defer func(n, u string) { Number, Upstream = n, u }(Number, Upstream)

	Number, Upstream = "1.0", "0.19.2"
	if got := Display(); got != "1.0 - 0.19.2" {
		t.Fatalf("Display() = %q", got)
	}
	// The tunnel reports the upstream version, which the server may compare.
	if got := Reported(); got != "0.19.2" {
		t.Fatalf("Reported() = %q", got)
	}
	if ua := UserAgent(); ua != "drivetek-connect-"+runtime.GOOS+"-1.0" {
		t.Fatalf("UserAgent() = %q", ua)
	}

	// A plain go build has no upstream version.
	Number, Upstream = "dev", ""
	if Display() != "dev" || Reported() != "dev" {
		t.Fatalf("plain build: %q, %q", Display(), Reported())
	}
}
