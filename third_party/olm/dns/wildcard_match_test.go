package dns

// Drivetek: tests for the iterative matchWildcard and the pattern limits
// (see MaxPatternLen).

import (
	"math/rand/v2"
	"net"
	"strings"
	"testing"
	"time"
)

// oldMatchWildcard is upstream's recursive matcher, kept as the reference
// for what the patterns mean.
func oldMatchWildcard(pattern, domain string) bool {
	return oldMatchWildcardInternal(pattern, domain, 0, 0)
}

func oldMatchWildcardInternal(pattern, domain string, pi, di int) bool {
	plen, dlen := len(pattern), len(domain)
	if pi == plen && di == dlen {
		return true
	}
	if pi == plen {
		return false
	}
	if pattern[pi] == '*' {
		if pi == 0 && pi+1 < plen && pattern[pi+1] == '.' {
			if di == dlen {
				return false
			}
			for i := di + 1; i <= dlen; i++ {
				if oldMatchWildcardInternal(pattern, domain, pi+1, i) {
					return true
				}
			}
			return false
		}
		if oldMatchWildcardInternal(pattern, domain, pi+1, di) {
			return true
		}
		if di < dlen {
			return oldMatchWildcardInternal(pattern, domain, pi, di+1)
		}
		return false
	}
	if pattern[pi] == '?' {
		if di >= dlen {
			return false
		}
		return oldMatchWildcardInternal(pattern, domain, pi+1, di+1)
	}
	if di >= dlen || pattern[pi] != domain[di] {
		return false
	}
	return oldMatchWildcardInternal(pattern, domain, pi+1, di+1)
}

func TestMatchWildcardSameAsUpstream(t *testing.T) {
	fixed := [][2]string{
		{"*.autoco.internal.", "autoco.internal."},
		{"*.autoco.internal.", "a.autoco.internal."},
		{"*.autoco.internal.", "a.b.autoco.internal."},
		{"*.autoco.internal.", ".autoco.internal."},
		{"*.", ""},
		{"*.", "."},
		{"*.", "a."},
		{"*", ""},
		{"", ""},
		{"?", ""},
		{"host-0?.x.", "host-01.x."},
		{"host-0?.x.", "host-1.x."},
		{"*a*b*", "xaybz"},
		{"a*", "a"},
		{"**.x", ".x"},
		{"*.*", "a."},
	}
	for _, c := range fixed {
		if got, want := matchWildcard(c[0], c[1]), oldMatchWildcard(c[0], c[1]); got != want {
			t.Errorf("matchWildcard(%q, %q) = %v, upstream %v", c[0], c[1], got, want)
		}
	}

	// Small alphabets so random patterns and names often match.
	const patternChars = "ab.*?"
	const nameChars = "ab."
	rng := rand.New(rand.NewPCG(1, 2))
	gen := func(chars string, max int) string {
		var b strings.Builder
		for range rng.IntN(max + 1) {
			b.WriteByte(chars[rng.IntN(len(chars))])
		}
		return b.String()
	}
	matches := 0
	for range 200000 {
		p := gen(patternChars, 8)
		if rng.IntN(4) == 0 {
			p = "*." + p
		}
		d := gen(nameChars, 10)
		got, want := matchWildcard(p, d), oldMatchWildcard(p, d)
		if got != want {
			t.Fatalf("matchWildcard(%q, %q) = %v, upstream %v", p, d, got, want)
		}
		if got {
			matches++
		}
	}
	if matches < 1000 {
		t.Fatalf("only %d random cases matched; the comparison is too weak", matches)
	}
}

// Upstream took about 9 s for 8 stars and hours for 12; the iterative
// matcher is linear in each.
func TestMatchWildcardNoBacktracking(t *testing.T) {
	pattern := strings.Repeat("*", MaxPatternStars) + "z."
	name := strings.Repeat("a", MaxPatternLen-1) + "."
	start := time.Now()
	for range 1000 {
		if matchWildcard(pattern, name) {
			t.Fatal("unexpected match")
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("1000 worst-case matches took %v", d)
	}
}

func TestCheckPattern(t *testing.T) {
	ok := []string{"*.example.com.", "host-0?.x", strings.Repeat("*", MaxPatternStars) + ".x", strings.Repeat("a", MaxPatternLen) + "."}
	for _, p := range ok {
		if err := CheckPattern(p); err != nil {
			t.Errorf("CheckPattern(%q): %v", p, err)
		}
	}
	bad := []string{"", ".", strings.Repeat("*", MaxPatternStars+1) + "z", strings.Repeat("a", MaxPatternLen+1)}
	for _, p := range bad {
		if err := CheckPattern(p); err == nil {
			t.Errorf("CheckPattern(%q) accepted", p)
		}
	}
}

func TestPatternLimitsWhereAccepted(t *testing.T) {
	s := NewDNSRecordStore()
	evil := strings.Repeat("*", MaxPatternStars+1) + "z"
	if err := s.AddRecord(evil, net.ParseIP("10.0.0.1"), 1); err == nil {
		t.Error("AddRecord accepted a pattern with too many stars")
	}
	if err := s.AddRecord("*.ok.internal", net.ParseIP("10.0.0.2"), 1); err != nil {
		t.Error(err)
	}
	if _, found := s.GetRecords("a.ok.internal", RecordTypeA); !found {
		t.Error("valid wildcard record not found")
	}

	got := ValidMatchDomains([]string{"*.a.internal", evil, strings.Repeat("b", 300)})
	if len(got) != 1 || got[0] != "*.a.internal" {
		t.Errorf("ValidMatchDomains kept %q", got)
	}
}
