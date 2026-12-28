package send

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

const (
	// maxBatch is the most events of one request.
	maxBatch = 100
	// idle is how long an empty queue is left alone.
	idle = time.Minute
	// firstWait doubles with every failure, up to maxWait.
	firstWait = 5 * time.Second
	maxWait   = 15 * time.Minute
	// maxRetryAfter bounds what an address can ask for, so that a wrong number does
	// not end the reports for good.
	maxRetryAfter = 24 * time.Hour
	// stoppedWait is how long a sender that stopped leaves its address alone, with up
	// to stoppedSpread more by chance.
	stoppedWait   = time.Hour
	stoppedSpread = 6 * time.Minute
)

// stopError is a problem that somebody has to solve. The sender stops, and looks
// once an hour whether it is solved.
type stopError struct {
	reason string
	fix    Fix
}

func (e *stopError) Error() string { return e.reason }

// laterError is an answer that asks to come again.
type laterError struct {
	status int
	after  time.Duration
}

func (e *laterError) Error() string {
	return fmt.Sprintf("the address cannot take reports now (status %d)", e.status)
}

// sender empties one queue. Only its own goroutine uses size and probe.
type sender struct {
	name  Name
	ports Ports
	clock Clock
	logf  func(format string, args ...any)

	cancel context.CancelFunc
	done   chan struct{}
	resume chan struct{} // holds one Resume, so that none is lost
	size   int           // how many events the next request may have
	probe  bool          // the next step is the one request of a sender that stopped

	mu    sync.Mutex
	abort context.CancelFunc // of the last step
	// fetched is whether that step has a token, and stale whether an interrupt came
	// since it began.
	fetched, stale bool
	state          State // only Problem, Fix and Stopped
	past           *history
	trials         map[*trial]bool // the tests that are under way
}

func (s *sender) run(ctx context.Context) {
	failures := 0
	for ctx.Err() == nil {
		more, interrupted, err := s.try(ctx)
		if ctx.Err() != nil {
			return // What went wrong is only that it had to stop.
		}
		if interrupted {
			continue
		}
		_, stopped := errors.AsType[*stopError](err)
		stopped = stopped || s.probe && err != nil
		s.probe = false
		s.note(err, stopped)
		if stopped {
			failures = 0
			select {
			case <-ctx.Done():
			case <-s.resume:
			case <-s.clock.After(atLeast(stoppedWait+rand.N(stoppedSpread), err)):
				s.probe = true
			}
			continue
		}
		var wait time.Duration
		switch {
		case err != nil:
			wait = pause(failures, err)
			failures++
		case more:
			failures = 0
			continue
		default:
			wait, failures = idle, 0
		}
		select {
		case <-ctx.Done():
		case <-s.clock.After(wait):
		}
	}
}

// try is a step that interrupt can end.
func (s *sender) try(ctx context.Context) (more, interrupted bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	select {
	case <-s.resume: // It was for what the sender did before, and this step comes anyway.
		s.probe = false
	default:
	}
	s.abort, s.fetched, s.stale = cancel, false, false
	s.mu.Unlock()
	more, err = s.step(ctx)
	return more, err != nil && ctx.Err() != nil, err
}

// interrupt ends the step that is under way when it has a token, and so can have
// reports to send. While it fetches one, the fetch goes on: it can be what found the
// end of the sign-in, and its error is then an answer that needs its wait. A token
// that it brings is not used.
func (s *sender) interrupt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stale = true
	s.endTests()
	if s.fetched && s.abort != nil {
		s.abort()
	}
}

// wake ends the step that is under way in any case, and starts a sender that stopped.
// The two are one step: a wake that came later could be left over for a step that has
// the new sign-in already.
func (s *sender) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.resume <- struct{}{}:
	default:
	}
	s.endTests()
	if s.abort != nil {
		s.abort()
	}
}

// fetch notes whether the step has a token, and says whether it may use it.
func (s *sender) fetch(done bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetched = done
	if done && s.stale {
		s.abort()
	}
	return !s.stale
}

// pause is the wait after a failure that others came before. Half of it is by
// chance, so that machines which failed together do not come back together.
func pause(before int, err error) time.Duration {
	wait := min(firstWait<<min(before, 16), maxWait)
	return atLeast(wait/2+rand.N(wait/2+1), err)
}

// atLeast makes a wait as long as the address asked for.
func atLeast(wait time.Duration, err error) time.Duration {
	if later, ok := errors.AsType[*laterError](err); ok {
		wait = max(wait, min(later.after, maxRetryAfter))
	}
	return wait
}

// step sends one request with the events that wait first, and says whether to go
// on at once. When the token is not accepted there is one more request with a new
// one, but not for a probe.
func (s *sender) step(ctx context.Context) (more bool, err error) {
	first, err := s.next(1)
	if err != nil || len(first.Items) == 0 {
		return false, err // Without an event nobody is asked for a token.
	}
	refused := ""
	for {
		// A token can take long. So the events are read after it, right before they go
		// out: some can be gone by then, or be somebody else's.
		token, err := s.token(ctx, refused)
		if err != nil {
			return false, err
		}
		batch, err := s.next(s.size)
		if err != nil || len(batch.Items) == 0 {
			return false, err
		}
		if batch.Person != token.Person {
			return false, errors.New("the reports that wait are of another person than the sign-in")
		}
		events := make([]usage.Event, len(batch.Items))
		for i, item := range batch.Items {
			events[i] = item.Event
		}
		answer, err := s.ports.Exporter.Export(ctx, token.Value, events)
		if err != nil {
			return false, err
		}
		if answer.Status == http.StatusUnauthorized && refused == "" && !s.probe {
			refused = token.Value
			continue
		}
		return true, s.settle(batch, answer)
	}
}

func (s *sender) next(limit int) (Batch, error) {
	batch, err := s.ports.Queue.Next(limit)
	if err != nil {
		return Batch{}, fmt.Errorf("the reports that wait cannot be read: %w", err)
	}
	return batch, nil
}

func (s *sender) token(ctx context.Context, refused string) (Token, error) {
	s.fetch(false)
	token, err := s.ports.Tokens.Token(ctx, refused)
	switch {
	case errors.Is(err, ErrNoSignIn):
		return Token{}, &stopError{ErrNoSignIn.Error(), FixSignIn}
	case err != nil:
		return Token{}, fmt.Errorf("there is no token for the reports: %w", err)
	case token.Value == "":
		return Token{}, errors.New("there is no token for the reports")
	case !s.fetch(true):
		return Token{}, context.Canceled
	}
	return token, nil
}

// settle does what an answer asks for.
//
// A partial success says how many events were left out and not which. To call them
// all sent would hide the bad ones, and to call them all refused would count good
// ones as lost. So nothing is noted then, and the next request has half as many
// events. The good ones can arrive twice, which their event.id makes harmless.
// An answer about a single event is always clear. So every request either settles
// an event or halves the next one, and this comes to an end whatever the address
// answers. The same goes for a refusal of what a request holds, where one bad event
// can spoil it for the others.
//
// A success that cannot be read could have left events out. The same request would
// get the same answer, so the sender stops, and the events stay.
func (s *sender) settle(batch Batch, answer Answer) error {
	n := len(batch.Items)
	success := answer.Status >= 200 && answer.Status <= 299
	if success && answer.Unclear {
		return inTheWay(answer)
	}
	if success && answer.Rejected < int64(n) {
		s.remember(batch.Person, func(h *History) { h.LastSuccess = s.clock.Now() })
	}
	switch {
	case success && answer.Rejected <= 0:
		return s.mark(batch, "")
	case success && (n == 1 || answer.Rejected == int64(n)):
		return s.mark(batch, "the address left it out of a success")
	case success:
		s.size = n / 2
		return nil
	}
	if problem := inTheWay(answer); problem != nil {
		return problem
	}
	switch answer.Status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		if n > 1 {
			s.size = n / 2
			return nil
		}
	}
	return s.mark(batch, fmt.Sprintf("status %d", answer.Status))
}

// inTheWay says what an answer shows about the address or the person, whatever events
// it is about. It is nil for a clear success and for a refusal of the events.
func inTheWay(answer Answer) error {
	switch answer.Status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &laterError{status: answer.Status, after: answer.RetryAfter}
	case http.StatusUnauthorized:
		return &stopError{"the address does not accept the sign-in (status 401)", FixAccess}
	case http.StatusForbidden:
		return &stopError{"the address does not allow this person to report (status 403)", FixAccess}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		// The address is wrong, and not the events.
		return &stopError{fmt.Sprintf("the address is not one that takes reports (status %d)", answer.Status), FixAddress}
	}
	switch {
	case answer.Status >= 200 && answer.Status <= 299:
		if answer.Unclear {
			return &stopError{fmt.Sprintf("the address does not answer as a collector does: its answer (status %d) cannot be read", answer.Status), FixAddress}
		}
	case answer.Status < 400:
		// A redirect says nothing about the events. No collector has seen them.
		return &stopError{fmt.Sprintf("the address does not answer as a collector does (status %d); a redirect is not followed", answer.Status), FixAddress}
	}
	return nil
}

// mark notes that events were sent, or why they were refused.
func (s *sender) mark(batch Batch, refusal string) error {
	if err := s.ports.Queue.Mark(batch.Items, refusal != ""); err != nil {
		return fmt.Errorf("the answer to a report cannot be noted: %w", err)
	}
	s.size = min(2*s.size, maxBatch)
	if refusal != "" {
		s.remember(batch.Person, func(h *History) { h.Refused, h.LastRefusal = h.Refused+len(batch.Items), refusal })
	}
	return nil
}

// history is the History of one person. It outlives the sender, which goes whenever
// reporting is switched off. The one before and the one after can use it together.
type history struct {
	person usage.Person

	mu   sync.Mutex
	seen History
}

func (h *history) now() History {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen
}

// remember notes something about the reports of a person. An answer that comes after
// another one signed in is of no concern to them.
func (s *sender) remember(who usage.Person, change func(*History)) {
	s.mu.Lock()
	past := s.past
	s.mu.Unlock()
	if past.person != who {
		return
	}
	past.mu.Lock()
	defer past.mu.Unlock()
	change(&past.seen)
}

// goOn is the history from now on.
func (s *sender) goOn(past *history) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.past = past
}

// note keeps the problem for the state, and logs one that is new.
func (s *sender) note(err error, stopped bool) {
	problem, fix := "", Fix("")
	if err != nil {
		problem = err.Error()
	}
	if stop, ok := errors.AsType[*stopError](err); ok {
		fix = stop.fix
	}
	s.mu.Lock()
	before := s.state.Problem
	s.state.Problem, s.state.Fix, s.state.Stopped = problem, fix, stopped
	s.mu.Unlock()
	if problem != "" && problem != before {
		s.logf("usage: the reports to an address of %s wait: %s", s.name.Org, problem)
	}
}

func (s *sender) now() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.state
	state.History = s.past.now()
	return state
}
