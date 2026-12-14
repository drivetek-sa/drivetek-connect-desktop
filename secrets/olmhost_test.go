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

func TestOlmHostMatchesLookalikes(t *testing.T) {
	cases := []struct {
		stored, host string
	}{
		{"", "https://p.aloqaİli.xyz"},
		{"", "https://p.аloqaili.xyz"},
		{"", "https://p.aloqaili.xyz@evil.example.com"},
		{"https://vpn.example.com", "https://vpn.exаmple.com"},
		{"https://vpn.example.com", "https://vpn.example.com@evil.example.com"},
		{"http://vpn.example.com", "https://vpn.exаmple.com"},
		{"https://vpn.İnfo.example", "https://vpn.İnfo.example"},
	}
	for _, c := range cases {
		if OlmHostMatches(c.stored, c.host) {
			t.Errorf("OlmHostMatches(%q, %q) = true, want false", c.stored, c.host)
		}
	}
	if !OlmHostMatches("", "https://p.aloqaili.xyz:443/") {
		t.Error("the built-in server with its default port lost unbound credentials")
	}
}
