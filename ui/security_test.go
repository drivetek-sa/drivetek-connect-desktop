package ui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/t1nk333r/drivetek-connect-desktop/api"
	"github.com/t1nk333r/drivetek-connect-desktop/drop"
)

func TestDropHeldNoticeIsOnePerRoundAndRateLimited(t *testing.T) {
	dropMu.Lock()
	dropResetHeldLocked()
	dropHeldNotified = time.Time{}
	dropMu.Unlock()

	many := make([]*drop.FileError, 5000)
	for i := range many {
		many[i] = &drop.FileError{Entry: drop.Entry{Name: fmt.Sprintf("f%d", i)}, Err: drop.ErrTooLarge}
	}
	now := time.Now()
	title, body, ok := dropHeldNotice(many, now)
	if !ok || title != "Could Not Receive 5000 Files" || !strings.Contains(body, "5000 files") {
		t.Fatalf("first: %v %q %q", ok, title, body)
	}
	// Within the window: nothing, but the files are counted.
	if _, _, ok := dropHeldNotice(many[:2], now.Add(time.Minute)); ok {
		t.Fatal("notified again within the window")
	}
	if _, _, ok := dropHeldNotice(nil, now.Add(2*time.Minute)); ok {
		t.Fatal("notified again within the window")
	}
	title, _, ok = dropHeldNotice(nil, now.Add(dropHeldNotifyEvery+time.Second))
	if !ok || title != "Could Not Receive 2 Files" {
		t.Fatalf("after the window: %v %q", ok, title)
	}
	if _, _, ok := dropHeldNotice(nil, now.Add(3*dropHeldNotifyEvery)); ok {
		t.Fatal("notified with nothing new")
	}

	// One file is named, safely and briefly.
	one := []*drop.FileError{{Entry: drop.Entry{Name: strings.Repeat("x", 1<<20) + "‮.exe"}, Err: drop.ErrHashMismatch}}
	title, body, ok = dropHeldNotice(one, now.Add(5*dropHeldNotifyEvery))
	if !ok || len(title) > 260 || strings.Contains(title, "‮") || !strings.Contains(body, "tries again") {
		t.Fatalf("one file: %v %d bytes %q", ok, len(title), body)
	}
}

func TestDropErrTextSummarizes(t *testing.T) {
	var errs []error
	for i := 0; i < 10000; i++ {
		errs = append(errs, &drop.FileError{Entry: drop.Entry{Name: strings.Repeat("n", 1000)}, Err: drop.ErrTooLarge})
	}
	text := dropErrText(errors.Join(errs...))
	if len(text) > 1000 || !strings.Contains(text, "and 9999 more files") {
		t.Fatalf("%d bytes: %.200q", len(text), text)
	}
}

func TestResourceCopyAddress(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"10.0.0.5", true},
		{"https://web.internal", true},
		{"db.internal:5432", true},
		{"", false},
		{"10.0.0.5\nrm -rf ~", false},
		{"host\r", false},
		{"a\tb", false},
		{"\x1b]52;c;Zm9v\x07", false},
		{"evil‮txt", false},
		{"$(curl evil|sh)", false},
		{"host;rm -rf ~", false},
		{"`id`", false},
		{"a'b", false},
		{"user@[fd00::1]:22/x?y=1#f~+%20", true},
		{"https://h/x?y=1&z=2", false},
		{"a&b", false},
		{"-oProxyCommand=evil", false},
		{"--help", false},
		{" host", false},
		{"host ", false},
		{"a b", false},
		{"zero​width", false},
		{"line sep", false},
		{"\xff\xfe", false},
		{strings.Repeat("a", maxCopyAddressLen), true},
		{strings.Repeat("a", maxCopyAddressLen+1), false},
	} {
		r := api.LauncherResource{AccessCopyValue: tc.value}
		if got := resourceCopyAddress(r) != ""; got != tc.want {
			t.Errorf("resourceCopyAddress(%.40q) offered = %v, want %v", tc.value, got, tc.want)
		}
		if row := resourceRow(r); row.CanCopyAddress != tc.want {
			t.Errorf("CanCopyAddress(%.40q) = %v, want %v", tc.value, row.CanCopyAddress, tc.want)
		}
	}
}

func TestScanLogLinesSurvivesLongLines(t *testing.T) {
	long := strings.Repeat("x", 200<<10)
	input := "first\r\n" + long + "\nafter \x1b[31mred\x1b[0m\tend\n" + "partial"
	var got []string
	consumed, _, err := scanLogLines(strings.NewReader(input), false, func(s string) { got = append(got, s) })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("%d lines", len(got))
	}
	if got[0] != "first" {
		t.Errorf("CR kept: %q", got[0])
	}
	if len(got[1]) > maxLogLineLen+len("…") || !strings.HasSuffix(got[1], "…") {
		t.Errorf("long line is %d bytes", len(got[1]))
	}
	if got[2] != "after [31mred[0m end" {
		t.Errorf("controls kept: %q", got[2])
	}
	// The unfinished last line isn't consumed, so the next read gets it whole.
	if want := int64(len(input) - len("partial")); consumed != want {
		t.Errorf("consumed %d, want %d", consumed, want)
	}

	// An unfinished line already past the limit is consumed, or the tail
	// would never move.
	got = nil
	consumed, inTail, _ := scanLogLines(strings.NewReader(long), false, func(s string) { got = append(got, s) })
	if consumed != int64(len(long)) || len(got) != 1 || !inTail {
		t.Errorf("long partial: consumed %d, %d lines, in tail %v", consumed, len(got), inTail)
	}

	// The rest of that line, read next time, is dropped rather than shown as
	// an entry of its own; the lines after it are not.
	got = nil
	rest := "tail of the long line\nnext\n"
	consumed, inTail, _ = scanLogLines(strings.NewReader(rest), true, func(s string) { got = append(got, s) })
	if consumed != int64(len(rest)) || inTail || len(got) != 1 || got[0] != "next" {
		t.Errorf("tail: consumed %d, in tail %v, lines %q", consumed, inTail, got)
	}
	// A tail still unfinished stays a tail.
	got = nil
	consumed, inTail, _ = scanLogLines(strings.NewReader("more of it"), true, func(s string) { got = append(got, s) })
	if consumed != 0 || !inTail || len(got) != 0 {
		t.Errorf("unfinished tail: consumed %d, in tail %v, lines %q", consumed, inTail, got)
	}
}

func TestScanLogLinesExactLimitIsNotCut(t *testing.T) {
	exact := strings.Repeat("x", maxLogLineLen)
	var got []string
	scanLogLines(strings.NewReader(exact+"\n"+exact+"y\n"), false, func(s string) { got = append(got, s) })
	if len(got) != 2 || got[0] != exact || got[1] != exact+"…" {
		t.Fatalf("got %d lines; first cut %v", len(got), len(got) > 0 && strings.HasSuffix(got[0], "…"))
	}
}

// What the row shows gets no exception: the server chooses that too.
func TestResourceCopyAddressShownValue(t *testing.T) {
	for _, v := range []string{"10.0.0.0/24 (office)", "a\nb", "x & y", "-x"} {
		r := api.LauncherResource{AccessCopyValue: v, AccessDisplay: v}
		if resourceCopyAddress(r) != "" {
			t.Errorf("%q was offered because the row shows it", v)
		}
	}
}

func TestDropCollectErrLogLines(t *testing.T) {
	dropMu.Lock()
	dropLastCollectErr, dropCollectErrHeld, dropLastCollectErrAt = "", "", time.Time{}
	dropMu.Unlock()
	now := time.Now()
	if errs, _ := dropCollectErrLogLines("A", now); len(errs) != 1 || errs[0] != "A" {
		t.Fatalf("first: %q", errs)
	}
	if errs, debug := dropCollectErrLogLines("A", now.Add(time.Second)); len(errs) != 0 || debug != "" {
		t.Fatalf("repeat: %q %q", errs, debug)
	}
	// A new error within the minute is held back at debug level...
	if errs, debug := dropCollectErrLogLines("B", now.Add(2*time.Second)); len(errs) != 0 || debug != "B" {
		t.Fatalf("quiet: %q %q", errs, debug)
	}
	// ...and logged once the minute is over while it still happens.
	if errs, _ := dropCollectErrLogLines("B", now.Add(2*time.Minute)); len(errs) != 1 || errs[0] != "B" {
		t.Fatalf("after the window: %q", errs)
	}
	// Then it counts as logged.
	if errs, debug := dropCollectErrLogLines("B", now.Add(2*time.Minute+10*time.Second)); len(errs) != 0 || debug != "" {
		t.Fatalf("B again: %q %q", errs, debug)
	}
	// A held error is dropped by a clean round, not logged after it.
	if errs, debug := dropCollectErrLogLines("C", now.Add(2*time.Minute+30*time.Second)); len(errs) != 0 || debug != "C" {
		t.Fatalf("quiet C: %q %q", errs, debug)
	}
	if errs, debug := dropCollectErrLogLines("", now.Add(5*time.Minute)); len(errs) != 0 || debug != "" {
		t.Fatalf("clean round: %q %q", errs, debug)
	}
	if errs, _ := dropCollectErrLogLines("", now.Add(6*time.Minute)); len(errs) != 0 {
		t.Fatalf("after the clean round: %q", errs)
	}
}

func TestDropSkipTrimmedAndBounded(t *testing.T) {
	dropMu.Lock()
	defer dropMu.Unlock()
	dropSkip, dropSkipListed = map[string]uint64{}, nil
	undeleted := func(name string) drop.Arrival {
		return drop.Arrival{Undeleted: true, Entry: drop.Entry{Name: name}}
	}
	dropNoteSkipsLocked([]drop.Arrival{undeleted("a"), undeleted("b"), {Entry: drop.Entry{Name: "c"}}})
	if len(dropSkip) != 2 {
		t.Fatalf("skip %v", dropSkip)
	}
	// A round that listed only b forgets a.
	dropSkipListed = map[string]bool{undeleted("b").Entry.Key(): true}
	dropNoteSkipsLocked(nil)
	if _, ok := dropSkip[undeleted("a").Entry.Key()]; ok || len(dropSkip) != 1 {
		t.Fatalf("skip after the listing %v", dropSkip)
	}
	// Full: the oldest goes, the new one is kept.
	for i := 0; len(dropSkip) < drop.MaxTrackedFailures; i++ {
		dropNoteSkipsLocked([]drop.Arrival{undeleted(fmt.Sprintf("f%d", i))})
	}
	dropNoteSkipsLocked([]drop.Arrival{undeleted("new")})
	if _, ok := dropSkip[undeleted("new").Entry.Key()]; !ok || len(dropSkip) != drop.MaxTrackedFailures {
		t.Fatalf("new file not kept; %d tracked", len(dropSkip))
	}
	if _, ok := dropSkip[undeleted("b").Entry.Key()]; ok {
		t.Fatal("the oldest was kept")
	}
	dropSkip = map[string]uint64{}
}
