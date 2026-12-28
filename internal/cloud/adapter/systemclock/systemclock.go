// Package systemclock is the clock of the machine for package people.
package systemclock

import (
	"math"
	"time"

	"github.com/arafathusayn/herdsman/internal/sys"
)

// Clock implements people.Clock.
type Clock struct{}

// New makes a Clock, if this machine has one that counts its sleep.
func New() (Clock, error) {
	_, err := sys.Elapsed()
	return Clock{}, err
}

// Now implements people.Clock.
func (Clock) Now() time.Time { return time.Now() }

// Elapsed implements people.Clock. If the machine does not tell, it is a time that agrees
// with no time of day, so that nobody is let in.
func (Clock) Elapsed() time.Duration {
	d, err := sys.Elapsed()
	if err != nil {
		return math.MinInt64 / 2
	}
	return d
}

// AfterFunc implements people.Clock. Its timers stand still while the machine sleeps.
func (Clock) AfterFunc(d time.Duration, fn func()) func() {
	timer := time.AfterFunc(d, fn)
	return func() { timer.Stop() }
}
