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
	}
	for _, c := range cases {
		if got := SameServer(c.a, c.b); got != c.want {
			t.Errorf("SameServer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
