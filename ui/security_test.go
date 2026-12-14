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
	consumed, err := scanLogLines(strings.NewReader(input), func(s string) { got = append(got, s) })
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
	consumed, _ = scanLogLines(strings.NewReader(long), func(s string) { got = append(got, s) })
	if consumed != int64(len(long)) || len(got) != 1 {
		t.Errorf("long partial: consumed %d, %d lines", consumed, len(got))
	}
}
