package agent

import (
	"sync/atomic"
	"time"
)

// clock is the package's single source of "now". Production code always
// uses the wall clock. The simulator (internal/sim) swaps in a virtual
// one so a whole network can be replayed deterministically and faster
// than real time. The clock is process-wide: run one simulation at a
// time per process.
var clock atomic.Pointer[func() time.Time]

func timeNow() time.Time {
	if f := clock.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

func timeSince(t time.Time) time.Duration { return timeNow().Sub(t) }

// SetClock replaces the package clock; nil restores the wall clock.
func SetClock(f func() time.Time) {
	if f == nil {
		clock.Store(nil)
		return
	}
	clock.Store(&f)
}
