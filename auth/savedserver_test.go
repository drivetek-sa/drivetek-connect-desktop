package auth

import (
	"strings"
	"testing"

	"github.com/t1nk333r/drivetek-connect-desktop/config"
)

// A saved account whose Unicode host is now refused is told to sign in again
// with the punycode address.
func TestSavedServerRefusedError(t *testing.T) {
	host := "https://münchen.example"
	if config.IsServerAddress(host) {
		t.Fatalf("%s is accepted; the test needs a refused address", host)
	}
	msg := savedServerRefusedError(host).Error()
	for _, want := range []string{host, "sign in again", "punycode", "xn--"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	msg = savedServerRefusedError("ftp://example.com").Error()
	if strings.Contains(msg, "punycode") || !strings.Contains(msg, "sign in again") {
		t.Errorf("ASCII message = %q", msg)
	}
}
