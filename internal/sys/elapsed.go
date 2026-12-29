package sys

import (
	"time"

	"golang.org/x/sys/unix"
)

// Elapsed is the time since a moment that does not matter, and counts the time that the
// machine slept. Go's own monotonic clock stands still then. Nobody can set it.
func Elapsed() (time.Duration, error) {
	var t unix.Timespec
	if err := unix.ClockGettime(elapsedClock, &t); err != nil {
		return 0, err
	}
	return time.Duration(t.Nano()), nil
}
