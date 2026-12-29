package figures

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrBusy says that others are asked for before this question. Nothing was read for it.
var ErrBusy = errors.New("another list of usage is being read")

// longestWait is how long a question waits for its turn.
const longestWait = 5 * time.Second

// turns lets one list of usage at a time be read, because one can take seconds. Each person
// waits at most once, so nobody can fill the line. There is no strict order in it: whoever
// asks at the right moment can come before one who waits.
type turns struct {
	free    chan struct{} // It holds one thing while nobody has the turn.
	mu      sync.Mutex
	waiting map[string]bool // by person
}

func newTurns() *turns {
	t := &turns{free: make(chan struct{}, 1), waiting: map[string]bool{}}
	t.free <- struct{}{}
	return t
}

// take waits for the turn. Without an error, whoever has it calls back once, whatever became
// of the question.
func (t *turns) take(ctx context.Context, person string) (back func(), err error) {
	back = func() { t.free <- struct{}{} }
	select {
	case <-t.free:
		return back, nil
	default:
	}
	if !t.enter(person) {
		return nil, ErrBusy
	}
	defer t.leave(person)
	timer := time.NewTimer(longestWait)
	defer timer.Stop()
	select {
	case <-t.free:
		return back, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, ErrBusy
	}
}

func (t *turns) enter(person string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.waiting[person] {
		return false
	}
	t.waiting[person] = true
	return true
}

func (t *turns) leave(person string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.waiting, person)
}
