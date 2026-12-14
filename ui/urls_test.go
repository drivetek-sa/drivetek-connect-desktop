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
