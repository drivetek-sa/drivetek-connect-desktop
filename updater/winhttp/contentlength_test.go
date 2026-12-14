package winhttp

import (
	"testing"
	"unicode/utf16"
)

func TestParseContentLength(t *testing.T) {
	buf := func(s string) []uint16 {
		b := make([]uint16, 22)
		copy(b, utf16.Encode([]rune(s)))
		return b
	}

	if n, err := parseContentLength(buf("12345"), 10); err != nil || n != 12345 {
		t.Errorf("12345: %d, %v", n, err)
	}
	// The old code sliced by the byte count, so it read 10 units for "12345"
	// and parsed the NULs after it.
	if n, err := parseContentLength(buf("18446744073709551615"), 40); err != nil || n != 18446744073709551615 {
		t.Errorf("max uint64: %d, %v", n, err)
	}
	// A reported length past the buffer must not panic.
	if _, err := parseContentLength(buf("1"), 1000); err == nil {
		t.Error("a length past the buffer was accepted")
	}
	if _, err := parseContentLength(buf(""), 0); err == nil {
		t.Error("an empty header was accepted")
	}
	if _, err := parseContentLength(buf("-1"), 4); err == nil {
		t.Error("a negative length was accepted")
	}
}
