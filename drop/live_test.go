package drop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLiveRoundTrip sends a throwaway file to an inbox on a real Drop server
// and collects it back, touching nothing else in the inbox. It only runs with
// DROP_TEST_URL and DROP_TEST_INBOX set, e.g.
//
//	DROP_TEST_URL=https://drop.example.com DROP_TEST_INBOX=luna go test -run Live ./drop/
//
// Use this device's own inbox: another receiver on it (pgdrop's) may collect
// the file first, which the test reports instead of failing.
func TestLiveRoundTrip(t *testing.T) {
	base, inbox := os.Getenv("DROP_TEST_URL"), os.Getenv("DROP_TEST_INBOX")
	if base == "" || inbox == "" {
		t.Skip("set DROP_TEST_URL and DROP_TEST_INBOX to run against a real server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := NewClient(base)

	inboxes, err := c.Inboxes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("inboxes: %v", inboxes)

	tag := make([]byte, 4)
	_, _ = rand.Read(tag)
	name := "drivetek-drop-test-" + hex.EncodeToString(tag) + ".txt"
	content := []byte("Drivetek Connect Drop test " + time.Now().Format(time.RFC3339Nano) + "\n")
	src := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(src, content, 0o600); err != nil {
		t.Fatal(err)
	}
	sent, err := c.Send(ctx, inbox, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sent %s", sent)
	// Whatever happens, leave nothing on the server.
	defer func() { _ = c.Delete(context.Background(), inbox, sent) }()

	ours := func(e Entry) bool { return e.Name == sent }
	dir := t.TempDir()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		got, err := c.collect(ctx, inbox, dir, time.Now(), ours)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 1 {
			data, _ := os.ReadFile(got[0].Path)
			if !bytes.Equal(data, content) {
				t.Fatalf("collected %s with other contents", got[0].Path)
			}
			if ok, _ := c.Exists(ctx, inbox, sent); ok {
				t.Fatal("still on the server after collecting")
			}
			t.Logf("collected %s intact and removed it from the server", got[0].Name)
			return
		}
		if ok, _ := c.Exists(ctx, inbox, sent); !ok {
			t.Skipf("another receiver collected %s first", sent)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s was never ready to collect", sent)
}
