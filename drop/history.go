package drop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// HistoryKeep is how many arrivals the history keeps.
const HistoryKeep = 20

// LoadHistory reads the arrival history, oldest first. A missing or damaged
// file is an empty history.
func LoadHistory(path string) []Arrival {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var h []Arrival
	if json.Unmarshal(data, &h) != nil {
		return nil
	}
	return h
}

// AppendHistory adds arrivals to the history at path, keeping the newest
// HistoryKeep, and returns the result, oldest first. It is the same format
// as pgdrop's received.json.
func AppendHistory(path string, add []Arrival) ([]Arrival, error) {
	h := append(LoadHistory(path), add...)
	if len(h) > HistoryKeep {
		h = h[len(h)-HistoryKeep:]
	}
	data, err := json.Marshal(h)
	if err != nil {
		return h, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return h, err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return h, err
	}
	return h, os.Rename(tmp, path)
}

// InboxName turns a device or host name into an inbox name: lowercase, only
// [a-z0-9._-], no leading dot, at most 63 characters. It returns "" when
// nothing usable is left.
func InboxName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteRune('-')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if len(out) > 63 {
		out = out[:63]
	}
	return out
}

// DefaultInbox is the inbox name for a host name: its first label.
func DefaultInbox(hostname string) string {
	if i := strings.IndexByte(hostname, '.'); i > 0 {
		hostname = hostname[:i]
	}
	if name := InboxName(hostname); name != "" {
		return name
	}
	return "device"
}
