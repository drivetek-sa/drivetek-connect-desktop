package drop

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// DefaultMaxFailures is how many failures in a row put a file on hold.
	DefaultMaxFailures = 3
	// DefaultFailureHold is how long a file on hold is left alone before one
	// more try.
	DefaultFailureHold = 30 * time.Minute
)

// Failures counts each file's failed collects in a row (by Entry.Key), so a
// file that keeps failing, such as one too large for the disk, isn't
// downloaded again every round. After Max failures the file is on hold: Skip
// leaves it out for Hold, then it gets one more try. A file over the size
// limit goes on hold at once, since trying again can't help. The zero value
// uses DefaultMaxFailures and DefaultFailureHold.
type Failures struct {
	Max  int
	Hold time.Duration
	// now is time.Now; tests replace it.
	now func() time.Time

	mu    sync.Mutex
	count map[string]int
	until map[string]time.Time
}

func (f *Failures) max() int {
	if f.Max > 0 {
		return f.Max
	}
	return DefaultMaxFailures
}

func (f *Failures) hold() time.Duration {
	if f.Hold > 0 {
		return f.Hold
	}
	return DefaultFailureHold
}

func (f *Failures) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

// Skip reports whether e is on hold; use it as Collect's skip.
func (f *Failures) Skip(e Entry) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock().Before(f.until[e.Key()])
}

// Record notes the outcome of a Collect: arrivals clear their file's count,
// failures add to it. It returns the failures that have just put their file
// on hold for the first time, for the caller to report once rather than every
// round. A canceled collect, and a file saved but not deleted (the caller
// skips those itself), don't count.
func (f *Failures) Record(got []Arrival, err error) []*FileError {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.count == nil {
		f.count, f.until = map[string]int{}, map[string]time.Time{}
	}
	for _, a := range got {
		if !a.Undeleted {
			delete(f.count, a.Entry.Key())
			delete(f.until, a.Entry.Key())
		}
	}
	var held []*FileError
	for _, fe := range FileErrors(err) {
		if errors.Is(fe.Err, ErrNotDeleted) || errors.Is(fe.Err, context.Canceled) {
			continue
		}
		key := fe.Entry.Key()
		n := f.count[key] + 1
		if errors.Is(fe.Err, ErrTooLarge) && n < f.max() {
			n = f.max()
		}
		f.count[key] = n
		if n >= f.max() {
			f.until[key] = f.clock().Add(f.hold())
			if n == f.max() {
				held = append(held, fe)
			}
		}
	}
	return held
}

// Reset forgets every count, e.g. when the server changes.
func (f *Failures) Reset() {
	f.mu.Lock()
	f.count, f.until = nil, nil
	f.mu.Unlock()
}
