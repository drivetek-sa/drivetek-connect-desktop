package tunnel

import (
	"testing"
	"time"
)

func TestRunWithinReturnsTrueWhenFnFinishes(t *testing.T) {
	ran := false
	if !runWithin(time.Second, func() { ran = true }) {
		t.Fatal("runWithin reported a timeout for a function that returned")
	}
	if !ran {
		t.Fatal("fn did not run")
	}
}

func TestRunWithinGivesUpOnABlockedFn(t *testing.T) {
	block := make(chan struct{})
	defer close(block)

	start := time.Now()
	if runWithin(50*time.Millisecond, func() { <-block }) {
		t.Fatal("runWithin reported success for a function that never returned")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("runWithin waited %v, want about 50ms", elapsed)
	}
}
