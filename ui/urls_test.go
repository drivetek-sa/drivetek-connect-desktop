package ui

import (
	"strings"
	"testing"
)

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "",
		" connect.example.com/ ":      "https://connect.example.com",
		"HTTPS://connect.example.com": "HTTPS://connect.example.com",
		"http://localhost:3000/":      "http://localhost:3000",
	} {
		if got := normalizeURL(in); got != want {
			t.Errorf("normalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoginServerError(t *testing.T) {
	for _, ok := range []string{
		"https://connect.example.com",
		normalizeURL("connect.example.com"),
		"http://localhost:3000",
		"http://127.0.0.1",
		"http://[::1]:8080",
	} {
		if msg := loginServerError(ok); msg != "" {
			t.Errorf("loginServerError(%q) = %q, want none", ok, msg)
		}
	}
	for _, bad := range []string{
		"http://connect.example.com",
		normalizeURL("HTTP://connect.example.com"),
		"http://192.0.2.5",
	} {
		if msg := loginServerError(bad); !strings.Contains(msg, "https://") {
			t.Errorf("loginServerError(%q) = %q, want the https:// message", bad, msg)
		}
	}
}

func TestLoginServerErrorLookalike(t *testing.T) {
	if msg := loginServerError(normalizeURL("p.aloqaİli.xyz")); !strings.Contains(msg, "punycode") {
		t.Errorf("loginServerError(lookalike) = %q, want the punycode message", msg)
	}
}

func TestRedactURLForLog(t *testing.T) {
	got := redactURLForLog("https://vpn.example.com/auth/login/device?code=ABCDEF23&user=a%40example.com")
	if strings.Contains(got, "ABCDEF23") || strings.Contains(got, "example.com&") || strings.Contains(got, "a%40") {
		t.Errorf("redactURLForLog kept the query: %q", got)
	}
	if !strings.HasPrefix(got, "https://vpn.example.com/auth/login/device") {
		t.Errorf("redactURLForLog = %q, want the page kept", got)
	}
	if got := redactURLForLog("https://example.com/docs"); got != "https://example.com/docs" {
		t.Errorf("redactURLForLog(plain) = %q", got)
	}
	if got := redactURLForLog("not a url\x00"); got != "<url>" {
		t.Errorf("redactURLForLog(bad) = %q", got)
	}
}
