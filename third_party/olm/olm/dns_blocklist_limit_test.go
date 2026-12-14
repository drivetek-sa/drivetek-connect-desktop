package olm

// Drivetek: test for the inflated-size cap in decodeDNSBlocklist.

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/fosrl/olm/dns"
)

func TestDecodeDNSBlocklistCapsInflatedSize(t *testing.T) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	// Long comment lines, so the entry cap (TestDecodeDNSBlocklistCapsEntries)
	// doesn't trip first.
	line := append(append([]byte("#"), bytes.Repeat([]byte("x"), 4000)...), '\n')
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

// Drivetek: a list of more than dns.MaxBlocklistEntries entries is refused
// while reading, however small it compresses.
func TestDecodeDNSBlocklistCapsEntries(t *testing.T) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	line := []byte("a.example\n")
	chunk := bytes.Repeat(line, 4096)
	for n := 0; n <= dns.MaxBlocklistEntries; n += 4096 {
		zw.Write(chunk)
	}
	zw.Close()
	if _, err := decodeDNSBlocklist(base64.StdEncoding.EncodeToString(buf.Bytes())); !errors.Is(err, dns.ErrTooManyEntries) {
		t.Errorf("too many entries: %v, want dns.ErrTooManyEntries", err)
	}
}

// Drivetek: only the newest pending message is decoded; one that a newer
// message or clearDNSBlocklist made stale is dropped.
func TestBlocklistWorkerDropsStaleJobs(t *testing.T) {
	o := &Olm{}
	o.blocklistMu.Lock()
	old := &blocklistJob{Compressed: encodeForTest(t, "old.example\n"), seq: o.blocklistSeq.Add(1)}
	newest := &blocklistJob{Compressed: encodeForTest(t, "new.example\n"), seq: o.blocklistSeq.Add(1)}
	o.blocklistMu.Unlock()

	o.applyBlocklistJob(old)
	if o.blocklist != nil {
		t.Fatal("a stale job was applied")
	}
	o.applyBlocklistJob(newest)
	if !o.blocklist.Blocked("new.example") {
		t.Fatal("the newest job was not applied")
	}

	o.blocklistMu.Lock()
	o.blocklistPending = &blocklistJob{Compressed: encodeForTest(t, "pending.example\n"), seq: o.blocklistSeq.Add(1)}
	o.blocklistMu.Unlock()
	o.clearDNSBlocklist()
	o.runBlocklistWorker()
	if o.blocklist != nil || o.blocklistPending != nil || o.blocklistWorker {
		t.Error("clearDNSBlocklist must drop the pending job")
	}
}
