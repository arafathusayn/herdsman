package transport

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// openAtOnce and openPerPayer are the most requests that wait for an answer.
	openAtOnce   = 32
	openPerPayer = 4
	// shortPause is how long a payer waits after "too many" without a time.
	shortPause = time.Minute
	// longestPause keeps a tool from stopping a payer for good with a wrong number.
	longestPause = 24 * time.Hour
	// manyBudgets is when budgets that say nothing any more are looked for.
	manyBudgets = 256
)

// meter is the state of one Limit.
type meter struct {
	most int64
	// rest is what is left in the present stretch, without regard to open turns.
	rest int64
	// open is what turns without an answer have reserved. That much of rest is not free.
	open int64
	// until is when the stretch ends by our clock.
	until time.Time
	// stretch counts the stretches, so that an answer is known to be from an earlier one.
	stretch int
	// told says that rest comes from the tool. From then on it only falls in a stretch,
	// because answers can overtake each other.
	told bool
	// reset is the end of the last stretch that the tool named, by its own clock, zero
	// before the first. passed says that this end is behind us.
	reset  time.Time
	passed bool
}

// budget is what one payer may still ask of a tool.
type budget struct {
	slots chan struct{}
	// users counts those that hold a slot or wait for one.
	users  int
	meters []meter
	// pause is when the tool wants to be asked again.
	pause time.Time
}

// account names a budget.
type account struct{ tool, payer string }

type budgets struct {
	mu   sync.Mutex
	all  chan struct{}
	each map[account]*budget
}

func newBudgets() *budgets {
	return &budgets{all: make(chan struct{}, openAtOnce), each: map[account]*budget{}}
}

// enter waits until the payer may have one more open request.
func (b *budgets) enter(ctx context.Context, now time.Time, a account, limits []Limit) (*budget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	c := b.each[a]
	if c == nil {
		b.sweep(now)
		c = &budget{slots: make(chan struct{}, openPerPayer)}
		for _, l := range limits {
			c.meters = append(c.meters, meter{most: int64(l.Most)})
		}
		b.each[a] = c
	}
	c.users++
	b.mu.Unlock()
	for _, slots := range []chan struct{}{c.slots, b.all} {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			if slots == b.all {
				<-c.slots
			}
			b.mu.Lock()
			c.users--
			b.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	return c, nil
}

func (b *budgets) leave(c *budget) {
	<-b.all
	<-c.slots
	b.mu.Lock()
	c.users--
	b.mu.Unlock()
}

// sweep drops budgets that are full again and that nobody uses.
func (b *budgets) sweep(now time.Time) {
	if len(b.each) < manyBudgets {
		return
	}
	for name, c := range b.each {
		busy := c.users > 0 || now.Before(c.pause)
		for _, m := range c.meters {
			busy = busy || now.Before(m.until)
		}
		if !busy {
			delete(b.each, name)
		}
	}
}

// turn is what take reserved, with the stretch of each meter.
type turn struct{ stretches []int }

// take reserves the cost of an operation in each meter, or in none and says when there will
// be enough.
func (b *budgets) take(c *budget, now time.Time, limits []Limit, o Operation) (turn, time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(c.pause) {
		return turn{}, c.pause, false
	}
	for i := range c.meters {
		m := &c.meters[i]
		if !now.Before(m.until) {
			m.rest, m.until, m.told, m.passed = m.most, now.Add(limits[i].Per), false, true
			m.stretch++
		}
		// The tool can have named a total that is less than one operation costs.
		if m.rest-m.open < min(limits[i].cost(o), m.most) {
			return turn{}, m.until, false
		}
	}
	var t turn
	for i := range c.meters {
		c.meters[i].open += limits[i].cost(o)
		t.stretches = append(t.stretches, c.meters[i].stretch)
	}
	return t, time.Time{}, true
}

// paused says until when nothing may leave, also with a turn from before.
func (b *budgets) paused(c *budget, now time.Time) (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.pause, now.Before(c.pause)
}

// finish ends what take began, and gives the time from which the tool wants to be asked
// again. What was not sent has cost nothing.
func (b *budgets) finish(c *budget, now time.Time, limits []Limit, o Operation, t turn, answer *http.Response, sent bool) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range c.meters {
		m, l := &c.meters[i], limits[i]
		m.open -= l.cost(o)
		if sent && (answer == nil || !m.learn(now, l, t.stretches[i], answer.Header)) {
			m.rest -= l.cost(o)
		}
	}
	if answer == nil {
		return c.pause
	}
	if wait, ok := retryAfter(now, answer.Header); ok {
		c.pause = later(c.pause, now.Add(wait))
	} else if answer.StatusCode == http.StatusTooManyRequests {
		c.pause = later(c.pause, c.next(now))
	}
	return c.pause
}

// next is when a payer may go on that was refused without a time.
func (c *budget) next(now time.Time) time.Time {
	next := now.Add(shortPause)
	for _, m := range c.meters {
		if m.rest <= m.open && now.Before(m.until) {
			next = later(next, m.until)
		}
	}
	return next
}

// learn takes over what the tool says itself, which also counts requests of others. It says
// whether that includes the request of this answer, which was reserved in stretch.
func (m *meter) learn(now time.Time, l Limit, stretch int, h http.Header) bool {
	if total, ok := number(h, l.Total); ok && total > 0 {
		m.most = total
		m.rest = min(m.rest, m.most)
	}
	left, ok := number(h, l.Left)
	left = min(left, m.most)
	reset, named := l.reset(h)
	// The time is one of the tool's clock.
	wait := reset.Sub(toolTime(now, h))
	switch {
	case !named || wait <= 0:
		// Without an end, only our own count tells the stretches apart.
		ok = ok && stretch == m.stretch
	case reset.After(m.reset):
		m.reset, m.passed, m.told = reset, false, false
		m.until = now.Add(min(wait, l.Per))
	case reset.Before(m.reset):
		return true // It was counted in an earlier stretch.
	default:
		ok = ok && !m.passed
	}
	if !ok {
		return false
	}
	if m.told {
		left = min(left, m.rest)
	}
	m.rest, m.told = left, true
	return true
}

// reset gives the end of a stretch that an answer names.
func (l Limit) reset(h http.Header) (time.Time, bool) {
	n, ok := number(h, l.Reset)
	if l.Milliseconds {
		return time.UnixMilli(n), ok
	}
	return time.Unix(n, 0), ok
}

func number(h http.Header, name string) (int64, bool) {
	if name == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(h.Get(name), 10, 64)
	return n, err == nil && n >= 0
}

// toolTime is the time of an answer by the tool's clock, or ours when it says none.
func toolTime(now time.Time, h http.Header) time.Time {
	if at, err := http.ParseTime(h.Get("Date")); err == nil {
		return at
	}
	return now
}

func retryAfter(now time.Time, h http.Header) (time.Duration, bool) {
	text := h.Get("Retry-After")
	if seconds, err := strconv.ParseInt(text, 10, 64); err == nil && seconds >= 0 {
		return time.Duration(min(seconds, int64(longestPause/time.Second))) * time.Second, true
	}
	at, err := http.ParseTime(text)
	if err != nil {
		return 0, false
	}
	return min(max(at.Sub(toolTime(now, h)), 0), longestPause), true
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
