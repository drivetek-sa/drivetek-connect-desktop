package config

import "testing"

func TestSameServer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://p.aloqaili.xyz", "https://pangolin.aloqaili.xyz/", true},
		{"https://pangolin.example.com", "pangolin.example.com", true},
		{"HTTPS://Pangolin.Example.com/", "https://pangolin.example.com", true},
		{"https://pangolin.example.com", "https://evil.example.com", false},
		{"https://pangolin.example.com", "http://pangolin.example.com", false},
		{"https://p.aloqaili.xyz", "https://evil.example.com", false},
		{"", "", false},
		// Lookalikes: Go lowercases U+0130 'İ' to 'i', and the HTTP client
		// connects to the punycode form, another domain.
		{"https://p.aloqaİli.xyz", "https://p.aloqaili.xyz", false},
		{"https://vpn.İnfo.example", "https://vpn.info.example", false},
		{"https://vpn.İnfo.example", "https://vpn.İnfo.example", false},
		// Cyrillic а (U+0430) and о (U+043E).
		{"https://p.аloqaili.xyz", "https://p.aloqaili.xyz", false},
		{"https://vpn.exаmple.com", "https://vpn.example.com", false},
		// Kelvin sign K (U+212A) folds to k.
		{"https://Key.example.com", "https://key.example.com", false},
		// Trailing dot is the same DNS name; two dots are not a name.
		{"https://vpn.example.com.", "https://vpn.example.com", true},
		{"https://vpn.example.com..", "https://vpn.example.com", false},
		// Ports: the default one may be written or not.
		{"https://vpn.example.com:443", "https://vpn.example.com", true},
		{"http://vpn.example.com:80/", "http://vpn.example.com", true},
		{"https://vpn.example.com:8443", "https://vpn.example.com", false},
		{"https://vpn.example.com:8443", "https://vpn.example.com:08443", true},
		{"https://vpn.example.com:", "https://vpn.example.com", false},
		// User info is refused, so it can't hide the real host.
		{"https://p.aloqaili.xyz@evil.example.com", "https://evil.example.com", false},
		{"https://user@vpn.example.com", "https://vpn.example.com", false},
		// Case of scheme and host, not of the path.
		{"HTTPS://VPN.Example.COM/Base/", "https://vpn.example.com/Base", true},
		{"https://vpn.example.com/base", "https://vpn.example.com/Base", false},
		{"https://vpn.example.com/base", "https://vpn.example.com", false},
		// Query and fragment are refused.
		{"https://vpn.example.com/?x=1", "https://vpn.example.com", false},
		{"https://vpn.example.com/#x", "https://vpn.example.com", false},
		// Other schemes.
		{"ftp://vpn.example.com", "ftp://vpn.example.com", false},
		// IP literals are canonicalized.
		{"https://[::1]:3000", "https://[0:0:0:0:0:0:0:1]:3000", true},
		// Punycode is fine.
		{"https://XN--MNCHEN-3YA.example", "https://xn--mnchen-3ya.example", true},
	}
	for _, c := range cases {
		if got := SameServer(c.a, c.b); got != c.want {
			t.Errorf("SameServer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestIsDefaultServerLookalikes(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"https://p.aloqaili.xyz", true},
		{"https://P.ALOQAILI.XYZ/", true},
		{"p.aloqaili.xyz", true},
		{"https://p.aloqaili.xyz:443", true},
		{"https://p.aloqaili.xyz.", true},
		{"https://pangolin.aloqaili.xyz", true},
		{"https://p.aloqaİli.xyz", false},
		{"https://pangolİn.aloqaili.xyz", false},
		{"https://p.аloqaili.xyz", false},
		{"https://p.aloqaili.xyz@evil.example.com", false},
		{"https://evil@p.aloqaili.xyz", false},
		{"http://p.aloqaili.xyz", false},
		{"https://p.aloqaili.xyz:8443", false},
		{"https://p.aloqaili.xyz/x", false},
		{"https://p.aloqaili.xyz.evil.example.com", false},
		{"", false},
	}
	for _, c := range cases {
		if got := IsDefaultServer(c.host); got != c.want {
			t.Errorf("IsDefaultServer(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

func TestSameServerOrHTTPSUpgrade(t *testing.T) {
	cases := []struct {
		saved, next string
		want        bool
	}{
		{"http://vpn.example.com", "https://vpn.example.com", true},
		{"HTTP://VPN.example.com/", "https://vpn.example.com", true},
		{"http://vpn.example.com:80", "https://vpn.example.com:443", true},
		{"http://vpn.example.com:8080", "https://vpn.example.com:8080", true},
		{"http://vpn.example.com:8080", "https://vpn.example.com", false},
		{"https://vpn.example.com", "http://vpn.example.com", false},
		{"http://vpn.example.com", "https://evil.example.com", false},
		{"http://vpn.example.com", "https://vpn.exаmple.com", false},
		{"https://vpn.example.com", "https://vpn.example.com/", true},
	}
	for _, c := range cases {
		if got := SameServerOrHTTPSUpgrade(c.saved, c.next); got != c.want {
			t.Errorf("SameServerOrHTTPSUpgrade(%q, %q) = %v, want %v", c.saved, c.next, got, c.want)
		}
	}
}
