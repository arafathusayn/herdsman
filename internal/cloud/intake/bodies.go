package intake

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	// maxHeld is the most bytes of bodies that are in memory at once, for all requests. A
	// body needs up to three times its bytes while it is read, and the collector lets the
	// memory grow to twice what is in use: together less than 512 MiB. docs/adr/0050 has
	// what was measured.
	maxHeld = 64 << 20
	// maxHeldEach is the part of it that one person can have: two of the largest requests.
	maxHeldEach = 16 << 20
	// maxWait is how long a request waits for its part. rc.1 ends a request after 30
	// seconds, and a server that stops gives 8 to those that run.
	maxWait = 5 * time.Second
)

var errBusy = errors.New("too many reports at once")

// bodies shares out the memory for bodies. The zero value is ready.
type bodies struct {
	mu      sync.Mutex
	held    int64
	of      map[string]int64 // by person, without those who have nothing
	waiting []*claim         // the first to come is the first to get, among those who may
}

type claim struct {
	person string
	size   int64
	given  chan struct{} // closed under the lock
}

// hold waits until a person can have so many bytes. The caller gives them back once.
func (b *bodies) hold(ctx context.Context, person string, size int64) (giveBack func(), err error) {
	c := &claim{person, size, make(chan struct{})}
	b.mu.Lock()
	b.waiting = append(b.waiting, c)
	b.share()
	b.mu.Unlock()
	late := time.NewTimer(maxWait)
	defer late.Stop()
	select {
	case <-c.given:
	case <-late.C:
		err = errBusy
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil && b.leave(c) {
		return nil, err
	}
	return func() { b.giveBack(c) }, nil
}

// leave ends the waiting of a claim, unless it was given its part in the meantime.
func (b *bodies) leave(c *claim) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.Index(b.waiting, c)
	if i < 0 {
		return false
	}
	b.waiting = slices.Delete(b.waiting, i, i+1)
	b.share() // Those behind a large one can fit now.
	return true
}

func (b *bodies) giveBack(c *claim) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held -= c.size
	if b.of[c.person] -= c.size; b.of[c.person] == 0 {
		delete(b.of, c.person)
	}
	b.share()
}

// share gives to those who wait, in their order. Somebody who has their own part already
// holds up nobody else. The first one for whom there is no memory holds up all behind it,
// or small requests would keep a large one out for good.
func (b *bodies) share() {
	if b.of == nil {
		b.of = map[string]int64{}
	}
	var still []*claim
	for i, c := range b.waiting {
		if b.of[c.person]+c.size > maxHeldEach {
			still = append(still, c)
			continue
		}
		if b.held+c.size > maxHeld {
			still = append(still, b.waiting[i:]...)
			break
		}
		b.held += c.size
		b.of[c.person] += c.size
		close(c.given)
	}
	b.waiting = still
}
