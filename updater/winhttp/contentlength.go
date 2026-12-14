package winhttp

import (
	"errors"
	"strconv"
	"unicode/utf16"
)

// parseContentLength parses the Content-Length header WinHttpQueryHeaders
// wrote into buf, byteLen being the length it reported, in bytes and
// without the terminating NUL. byteLen is bounded by buf, so a length
// larger than the buffer can't read past it.
func parseContentLength(buf []uint16, byteLen uint32) (uint64, error) {
	n := int(byteLen / 2)
	if n > len(buf) {
		return 0, errors.New("Content-Length is longer than its buffer")
	}
	s := buf[:n]
	for i, c := range s {
		if c == 0 {
			s = s[:i]
			break
		}
	}
	return strconv.ParseUint(string(utf16.Decode(s)), 10, 64)
}
