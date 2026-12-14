package config

import (
	"errors"
	"testing"
	"time"
)

func TestRetryWithBackoffStopsOnSuccess(t *testing.T) {
	var slept []time.Duration
	calls := 0
	err := retryWithBackoff(setAsideRetryDelays, func(d time.Duration) { slept = append(slept, d) }, func() error {
		calls++
		if calls < 3 {
			return errors.New("in use")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if calls != 3 || len(slept) != 2 || slept[0] != setAsideRetryDelays[0] || slept[1] != setAsideRetryDelays[1] {
		t.Fatalf("calls = %d, slept = %v", calls, slept)
	}
}

func TestRetryWithBackoffGivesUp(t *testing.T) {
	var total time.Duration
	calls := 0
	last := errors.New("still in use")
	err := retryWithBackoff(setAsideRetryDelays, func(d time.Duration) { total += d }, func() error {
		calls++
		return last
	})
	if !errors.Is(err, last) {
		t.Fatalf("err = %v, want %v", err, last)
	}
	if calls != len(setAsideRetryDelays)+1 {
		t.Fatalf("calls = %d, want %d", calls, len(setAsideRetryDelays)+1)
	}
	// About 5 s in all: long enough for a closing process, short enough
	// for the MSI waiting on the service to start.
	if total < 4*time.Second || total > 6*time.Second {
		t.Fatalf("total backoff = %v, want about 5s", total)
	}
}

func TestRetryWithBackoffFirstTry(t *testing.T) {
	calls := 0
	err := retryWithBackoff(setAsideRetryDelays, func(time.Duration) { t.Fatal("slept after success") }, func() error {
		calls++
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("err = %v, calls = %d", err, calls)
	}
}
