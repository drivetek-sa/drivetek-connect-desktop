package drop

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFailuresForgetFilesNoLongerListed(t *testing.T) {
	fails := &Failures{Max: 3, Hold: time.Hour}
	a := Entry{Name: "a.bin", Size: 1, Mtime: 1}
	b := Entry{Name: "a.bin", Size: 1, Mtime: 2} // a with a new mtime: a new key
	fails.Skip(a)
	fails.Record(nil, &FileError{Entry: a, Err: ErrHashMismatch})
	if fails.count[a.Key()] != 1 {
		t.Fatalf("count %v", fails.count)
	}
	fails.Skip(b)
	fails.Record(nil, &FileError{Entry: b, Err: ErrHashMismatch})
	if _, ok := fails.count[a.Key()]; ok || len(fails.count) != 1 {
		t.Fatalf("the old key wasn't forgotten: %v", fails.count)
	}
	// A round that saw no listing (the list request failed) forgets nothing.
	fails.Record(nil, nil)
	if len(fails.count) != 1 {
		t.Fatalf("forgot without a listing: %v", fails.count)
	}
}

func TestFailuresAreBounded(t *testing.T) {
	fails := &Failures{}
	var errs []error
	for i := 0; i < 3*MaxTrackedFailures; i++ {
		e := Entry{Name: fmt.Sprintf("f%d", i), Size: 5 << 30, Mtime: int64(i)}
		fails.Skip(e)
		errs = append(errs, &FileError{Entry: e, Err: ErrTooLarge})
	}
	held := fails.Record(nil, errors.Join(errs...))
	if len(fails.count) > MaxTrackedFailures || len(fails.until) > MaxTrackedFailures {
		t.Fatalf("%d counts, %d holds; want at most %d", len(fails.count), len(fails.until), MaxTrackedFailures)
	}
	if len(held) > MaxTrackedFailures {
		t.Fatalf("%d held", len(held))
	}
	if len(fails.listed) != 0 {
		t.Fatal("the listing wasn't cleared")
	}
}

func TestFailuresIgnoreNetworkErrors(t *testing.T) {
	fails := &Failures{Max: 1, Hold: time.Hour}
	e := Entry{Name: "a", Size: 1, Mtime: 1}
	for _, err := range []error{
		&url.Error{Op: "Get", URL: "https://drop/x", Err: errors.New("connection refused")},
		fmt.Errorf("%w for %v", ErrStalled, StallTimeout),
		context.DeadlineExceeded,
	} {
		fails.Skip(e)
		if held := fails.Record(nil, &FileError{Entry: e, Err: err}); len(held) != 0 || fails.Skip(e) {
			t.Errorf("%v put the file on hold", err)
		}
	}
	if len(fails.count) != 0 {
		t.Fatalf("network errors counted: %v", fails.count)
	}
	if IsNetworkError(ErrHashMismatch) || IsNetworkError(ErrTooLarge) {
		t.Fatal("file errors taken for network errors")
	}
}

func TestFileErrorIsBounded(t *testing.T) {
	name := strings.Repeat("n", 15<<20) + "\n‮forged"
	fe := &FileError{Entry: Entry{Name: name}, Err: &url.Error{Op: "Get", URL: "https://drop/" + name, Err: errors.New("EOF")}}
	msg := fe.Error()
	if len(msg) > 1000 {
		t.Fatalf("message is %d bytes", len(msg))
	}
	if strings.ContainsAny(msg, "\n\r‮") || !utf8.ValidString(msg) {
		t.Fatalf("unsafe message %q", msg)
	}
}

func TestSafeFileNameTrimsAfterTruncating(t *testing.T) {
	for _, in := range []string{
		strings.Repeat("a", 199) + " " + strings.Repeat("b", 20),
		strings.Repeat("a", 199) + "." + strings.Repeat("b", 150),
		strings.Repeat("a", 198) + ". " + strings.Repeat("b", 150),
	} {
		got := SafeFileName(in)
		if len(got) > 200 || strings.HasSuffix(got, ".") || strings.HasSuffix(got, " ") {
			t.Errorf("SafeFileName(%d bytes) = %q (%d bytes)", len(in), got, len(got))
		}
	}
	// A device name the cut leaves behind still gets its prefix.
	if got := SafeFileName("CON" + strings.Repeat(" ", 200) + "x"); got != "_CON" {
		t.Errorf("got %q, want _CON", got)
	}
}

func TestRenameNoReplace(t *testing.T) {
	for name, rename := range map[string]func(string, string) error{
		"renameNoReplace": renameNoReplace,
		"renameReserved":  renameReserved,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			from, taken, free := filepath.Join(dir, "tmp"), filepath.Join(dir, "taken"), filepath.Join(dir, "free")
			if err := os.WriteFile(from, []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(taken, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := rename(from, taken); !errors.Is(err, os.ErrExist) {
				t.Fatalf("onto an existing file: %v", err)
			}
			if b, _ := os.ReadFile(taken); string(b) != "old" {
				t.Fatalf("existing file replaced: %q", b)
			}
			if err := rename(from, free); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(free); string(b) != "new" {
				t.Fatalf("moved file reads %q", b)
			}
			if _, err := os.Stat(from); !os.IsNotExist(err) {
				t.Fatal("source still there")
			}
		})
	}
}

func TestInboxesKeepOnlyValidNames(t *testing.T) {
	f := newFakeDufs("ok-1", "s24", "Bad Name", "UPPER", "evil‮txt", "new\nline",
		strings.Repeat("x", 70), "a\x1b[2J")
	f.dirs[".hidden"] = true
	c := serve(t, f)
	got, err := c.Inboxes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "ok-1,s24" {
		t.Fatalf("inboxes %q", got)
	}

	many := newFakeDufs()
	for i := 0; i < MaxInboxes+50; i++ {
		many.dirs[fmt.Sprintf("d%03d", i)] = true
	}
	got, err = serve(t, many).Inboxes(context.Background())
	if err != nil || len(got) != MaxInboxes {
		t.Fatalf("%d inboxes, %v; want %d", len(got), err, MaxInboxes)
	}
}
