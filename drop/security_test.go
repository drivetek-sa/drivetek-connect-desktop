package drop

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	// Runs of spaces collapse, so padding can't hide anything; a device
	// name with spaces before its extension still gets its prefix.
	if got := SafeFileName("CON" + strings.Repeat(" ", 200) + "x"); got != "CON x" {
		t.Errorf("got %q, want CON x", got)
	}
	if got := SafeFileName("CON  .txt"); got != "_CON .txt" {
		t.Errorf("got %q, want _CON .txt", got)
	}
}

func TestSafeFileNameHidesInvisibleCharacters(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf" + strings.Repeat(" ", 80) + ".exe":  "report.pdf .exe",
		"a\u3000\u3000\u00A0b":                           "a b",
		"one space\u00A0kept":                            "one space\u00A0kept",
		"word\u2060joiner":                               "word_joiner",
		"tag\U000E0041\U000E007F":                        "tag__",
		"hangul\u3164filler\u115F\u1160\uFFA0":           "hangul_filler___",
		"interlinear\uFFF9x":                             "interlinear_x",
		"zwj\u200Dzwnj\u200Clrm\u200Erlm\u200Falm\u061C": "zwj\u200Dzwnj\u200Clrm\u200Erlm\u200Falm\u061C",
	} {
		if got := SafeFileName(in); got != want {
			t.Errorf("SafeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFailuresEvictOldestWhenFull(t *testing.T) {
	fails := &Failures{Max: 3, Hold: time.Hour}
	fail := func(entries ...Entry) {
		var errs []error
		for _, e := range entries {
			errs = append(errs, &FileError{Entry: e, Err: ErrHashMismatch})
		}
		fails.Record(nil, errors.Join(errs...))
	}
	var first []Entry
	for i := 0; i < MaxTrackedFailures; i++ {
		first = append(first, Entry{Name: fmt.Sprintf("f%d", i), Size: 1, Mtime: 1})
	}
	fail(first...)
	late := Entry{Name: "late", Size: 1, Mtime: 1}
	fail(late)
	if _, ok := fails.count[late.Key()]; !ok {
		t.Fatal("a new failure wasn't counted once full")
	}
	if _, ok := fails.count[first[0].Key()]; ok || len(fails.count) != MaxTrackedFailures {
		t.Fatalf("oldest kept; %d counted", len(fails.count))
	}
}

func TestRefusedRedirectIsNotANetworkError(t *testing.T) {
	req := func(u string) *http.Request {
		r, _ := http.NewRequest("GET", u, nil)
		return r
	}
	err := CheckRedirect(req("https://evil.example/x"), []*http.Request{req("https://drop.example/x")})
	if err == nil {
		t.Fatal("off-host redirect allowed")
	}
	wrapped := &url.Error{Op: "Get", URL: "https://drop.example/x", Err: err}
	if IsNetworkError(wrapped) {
		t.Error("a refused redirect counted as a network error")
	}
	if !IsNetworkError(&url.Error{Op: "Get", URL: "https://drop.example/x", Err: errors.New("connection refused")}) {
		t.Error("a connection failure no longer counts as a network error")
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

func TestSafeFileNameBlankAndIgnorableCharacters(t *testing.T) {
	england := "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F"
	scotland := "\U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F"
	wales := "\U0001F3F4\U000E0067\U000E0062\U000E0077\U000E006C\U000E0073\U000E007F"
	for in, want := range map[string]string{
		"report.pdf" + strings.Repeat("⠀", 40) + ".exe": "report.pdf .exe",
		"a⠀b":                       "a b",
		"cgj͏x":                     "cgj_x",
		"khmer឴឵":                   "khmer__",
		"mongolian᠋᠌᠍᠏":             "mongolian____",
		england + ".png":            england + ".png",
		"flags " + scotland + wales: "flags " + scotland + wales,
		// Other tag sequences, or tags without the flag, still go.
		"\U0001F3F4\U000E0078\U000E0078\U000E007F.png": "\U0001F3F4___.png",
		"x\U000E0067\U000E0062\U000E007F":              "x___",
		// An unfinished flag.
		"\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067": "\U0001F3F4_____",
		". notes.txt":   "notes.txt",
		" . .notes.txt": "notes.txt",
		"⠀notes":        "notes",
	} {
		if got := SafeFileName(in); got != want {
			t.Errorf("SafeFileName(%q) = %q, want %q", in, got, want)
		}
	}
}
