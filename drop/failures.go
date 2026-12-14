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
	// MaxTrackedFailures bounds how many files Failures remembers. Past it,
	// the file that first failed longest ago (in an earlier round) is
	// forgotten to make room, so a server listing a huge number of failing
	// files can't grow the memory, and new failures still count.
	MaxTrackedFailures = 1024
)

// Failures counts each file's failed collects in a row (by Entry.Key), so a
// file that keeps failing, such as one too large for the disk, isn't
// downloaded again every round. After Max failures the file is on hold: Skip
// leaves it out for Hold, then it gets one more try. A file over the size
// limit goes on hold at once, since trying again can't help. Network failures
// don't count (see IsNetworkError). The zero value uses DefaultMaxFailures and
// DefaultFailureHold.
//
// Only files in the server's current listing are remembered: Collect calls
// skip for every listed file, so Skip notes which files are listed, and
// Record then forgets the others. A file whose size or mtime changed is a new
// key, and the old one goes. At most MaxTrackedFailures files are remembered;
// past that the oldest is forgotten.
type Failures struct {
	Max  int
	Hold time.Duration
	// now is time.Now; tests replace it.
	now func() time.Time

	mu    sync.Mutex
	count map[string]int
	until map[string]time.Time
	// order is when each counted key was first counted (a sequence number,
	// next is the next one), for evicting the oldest.
	order map[string]uint64
	next  uint64
	// listed holds the keys Skip saw since the last Record; nil when no
	// listing was seen, which keeps everything.
	listed map[string]bool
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

// Skip reports whether e is on hold; use it as Collect's skip (call it for
// every listed file, before any other skip check, so Record knows the
// listing).
func (f *Failures) Skip(e Entry) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := e.Key()
	if f.listed == nil {
		f.listed = map[string]bool{}
	}
	f.listed[key] = true
	return f.clock().Before(f.until[key])
}

// Record notes the outcome of a Collect: arrivals clear their file's count,
// failures add to it, and files no longer listed are forgotten. It returns
// the failures that have just put their file on hold for the first time, for
// the caller to report once rather than every round. A canceled collect, a
// network failure, and a file saved but not deleted (the caller skips those
// itself), don't count.
func (f *Failures) Record(got []Arrival, err error) []*FileError {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.count == nil {
		f.count, f.until, f.order = map[string]int{}, map[string]time.Time{}, map[string]uint64{}
	}
	if f.listed != nil {
		for key := range f.count {
			if !f.listed[key] {
				f.forgetLocked(key)
			}
		}
		for key := range f.until {
			if !f.listed[key] {
				delete(f.until, key)
			}
		}
		f.listed = nil
	}
	for _, a := range got {
		if !a.Undeleted {
			f.forgetLocked(a.Entry.Key())
		}
	}
	var held []*FileError
	// Keys first counted in this Record aren't evicted to make room for
	// others in it: past MaxTrackedFailures new ones a round, the rest
	// aren't counted this time.
	added := map[string]bool{}
	for _, fe := range FileErrors(err) {
		if errors.Is(fe.Err, ErrNotDeleted) || errors.Is(fe.Err, context.Canceled) || IsNetworkError(fe.Err) {
			continue
		}
		key := fe.Entry.Key()
		if _, known := f.count[key]; !known {
			if len(f.count) >= MaxTrackedFailures && !f.evictOldestLocked(added) {
				continue
			}
			added[key] = true
			f.order[key] = f.next
			f.next++
		}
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

// forgetLocked forgets key. Caller holds f.mu.
func (f *Failures) forgetLocked(key string) {
	delete(f.count, key)
	delete(f.until, key)
	delete(f.order, key)
}

// evictOldestLocked forgets the key first counted longest ago, other than
// those in keep, and reports whether there was one. Caller holds f.mu.
func (f *Failures) evictOldestLocked(keep map[string]bool) bool {
	oldest, found := "", false
	for key, seq := range f.order {
		if !keep[key] && (!found || seq < f.order[oldest]) {
			oldest, found = key, true
		}
	}
	if found {
		f.forgetLocked(oldest)
	}
	return found
}

// Reset forgets every count, e.g. when the server changes.
func (f *Failures) Reset() {
	f.mu.Lock()
	f.count, f.until, f.order, f.listed = nil, nil, nil, nil
	f.mu.Unlock()
}
