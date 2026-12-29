// Package limit slows down callers who ask too often. It stores nothing outside of the memory,
// and one caller who is over their limit does not hold up another.
package limit

import (
	"sync"
	"time"
)

// mostCallers is how many callers have a count of their own. When there are more at one time,
// the new ones share one.
const mostCallers = 10_000

// Limit lets each caller ask a number of times at once, and then so often in a second. It is
// safe for several requests at once.
type Limit struct {
	atOnce, perSecond float64
	now               func() time.Time

	mu      sync.Mutex
	callers map[string]*count
	swept   time.Time
}

type count struct {
	left float64
	at   time.Time
	// kept is never forgotten.
	kept bool
}

// New makes a Limit.
func New(atOnce, perSecond int, now func() time.Time) *Limit {
	return &Limit{atOnce: float64(atOnce), perSecond: float64(perSecond), now: now, callers: map[string]*count{}}
}

// Reserve gives a caller a count that nobody else ever shares, also when there are too many
// callers for that.
func (l *Limit) Reserve(caller string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.callers[caller] = &count{left: l.atOnce, at: l.now(), kept: true}
}

// Take says whether this caller may ask now, and counts it.
func (l *Limit) Take(caller string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	c, ok := l.callers[caller]
	if !ok {
		if l.sweep(now); len(l.callers) >= mostCallers {
			caller = ""
			c = l.callers[caller]
		}
		if c == nil {
			c = &count{left: l.atOnce, at: now}
			l.callers[caller] = c
		}
	}
	c.left, c.at = l.filled(c, now), now
	if c.left < 1 {
		return false
	}
	c.left--
	return true
}

func (l *Limit) filled(c *count, now time.Time) float64 {
	return min(l.atOnce, c.left+max(0, now.Sub(c.at).Seconds())*l.perSecond)
}

// sweep forgets callers who may ask as often as a new one. It looks at all of them, so it does
// that once in a second at most.
func (l *Limit) sweep(now time.Time) {
	if len(l.callers) < mostCallers || now.Sub(l.swept) < time.Second && !l.swept.IsZero() {
		return
	}
	l.swept = now
	for name, c := range l.callers {
		if !c.kept && l.filled(c, now) >= l.atOnce {
			delete(l.callers, name)
		}
	}
}
