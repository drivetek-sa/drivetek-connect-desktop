package olm

// Drivetek: test for the inflated-size cap in decodeDNSBlocklist.

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"strings"
	"testing"
)

func TestDecodeDNSBlocklistCapsInflatedSize(t *testing.T) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	line := []byte("a.example\n")
	for written := 0; written <= maxInflatedBlocklist; written += len(line) * 1024 {
		zw.Write(bytes.Repeat(line, 1024))
	}
	zw.Close()
	if _, err := decodeDNSBlocklist(base64.StdEncoding.EncodeToString(buf.Bytes())); err == nil || !strings.Contains(err.Error(), "inflates past") {
		t.Errorf("oversized blocklist: %v, want an inflate-limit error", err)
	}

	buf.Reset()
	zw = zlib.NewWriter(&buf)
	zw.Write([]byte("ads.example\ntracker.example\n"))
	zw.Close()
	bl, err := decodeDNSBlocklist(base64.StdEncoding.EncodeToString(buf.Bytes()))
	if err != nil || bl == nil {
		t.Fatalf("small blocklist: %v", err)
	}
}
