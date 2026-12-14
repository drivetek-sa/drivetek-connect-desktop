package secrets

import "testing"

func TestOlmHostMatches(t *testing.T) {
	cases := []struct {
		stored, host string
		want         bool
	}{
		{"https://pangolin.example.com", "https://pangolin.example.com/", true},
		{"https://pangolin.example.com", "https://evil.example.com", false},
		// Saved before the host was recorded: only the built-in server.
		{"", "https://p.aloqaili.xyz", true},
		{"", "https://evil.example.com", false},
	}
	for _, c := range cases {
		if got := OlmHostMatches(c.stored, c.host); got != c.want {
			t.Errorf("OlmHostMatches(%q, %q) = %v, want %v", c.stored, c.host, got, c.want)
		}
	}
}

func TestOlmHostMatchesHTTPSUpgrade(t *testing.T) {
	if !OlmHostMatches("http://vpn.example.com", "https://vpn.example.com") {
		t.Error("an http account moved to https lost its credentials")
	}
	if OlmHostMatches("https://vpn.example.com", "http://vpn.example.com") {
		t.Error("https credentials were handed to an http address")
	}
	if OlmHostMatches("http://vpn.example.com", "https://evil.example.com") {
		t.Error("credentials matched another host")
	}
}
