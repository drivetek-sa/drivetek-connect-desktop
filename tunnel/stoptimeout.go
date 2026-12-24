package tunnel

import (
	"bytes"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/fosrl/newt/logger"
)

// stopTunnelTimeout is how long destroyTunnel waits for olm to stop. A normal
// stop takes under a second. A stop that blocks inside olm would otherwise
// keep the tunnel process alive (drivetek-sa/drivetek-connect-desktop#5).
const stopTunnelTimeout = 4 * time.Second

// runWithin runs fn on its own goroutine and waits at most timeout for it to
// return. It reports whether fn returned in time; if not, fn keeps running.
func runWithin(timeout time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// logGoroutineStacks logs the stack of every goroutine, one log message each,
// so the call a stop is blocked in shows up in the tunnel log.
func logGoroutineStacks() {
	var buf bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&buf, 2); err != nil {
		logger.Error("Failed to collect goroutine stacks: %v", err)
		return
	}
	for _, stack := range strings.Split(strings.TrimSpace(buf.String()), "\n\n") {
		logger.Error("%s", stack)
	}
}
