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
type stopError struct{ reason string }

func (e *stopError) Error() string { return e.reason }

// laterError is an answer that asks to come again.
type laterError struct {
	status int
	after  time.Duration
}

func (e *laterError) Error() string {
	return fmt.Sprintf("the address cannot take reports now (status %d)", e.status)
}

// sender empties one queue. Only its own goroutine uses size.
type sender struct {
	name  Name
	ports Ports
	clock Clock
	logf  func(format string, args ...any)

	cancel context.CancelFunc
	done   chan struct{}
	resume chan struct{} // holds one Resume, so that none is lost
	size   int           // how many events the next request may have

	mu    sync.Mutex
	state State // without Waiting
}

func (s *sender) run(ctx context.Context) {
	failures := 0
	probe := false // the next step is the one request of a sender that stopped
	for ctx.Err() == nil {
		more, err := s.step(ctx, probe)
		if ctx.Err() != nil {
			return // What went wrong is only that it had to stop.
		}
		_, stopped := errors.AsType[*stopError](err)
		stopped = stopped || probe && err != nil
		probe = false
		s.note(err, stopped)
		if stopped {
			failures = 0
			select {
			case <-ctx.Done():
			case <-s.resume:
			case <-s.clock.After(atLeast(stoppedWait+rand.N(stoppedSpread), err)):
				probe = true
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
// on at once. It reads them again each time, so that nothing goes out after a
// sign-out or for somebody else. A probe is one request, without a second one when
// the token is not accepted.
func (s *sender) step(ctx context.Context, probe bool) (more bool, err error) {
	batch, err := s.ports.Queue.Next(s.size)
	if err != nil {
		return false, fmt.Errorf("the events that wait cannot be read: %w", err)
	}
	if len(batch.Items) == 0 {
		return false, nil
	}
	token, err := s.token(ctx, batch.Person, "")
	if err != nil {
		return false, err
	}
	answer, err := s.export(ctx, token, batch)
	if err == nil && answer.Status == http.StatusUnauthorized && !probe {
		if token, err = s.token(ctx, batch.Person, token); err != nil {
			return false, err
		}
		answer, err = s.export(ctx, token, batch)
	}
	if err != nil {
		return false, err
	}
	return true, s.settle(batch.Items, answer)
}

// token returns a token of the person whose events are to go out, and never one of
// anybody else: a sign-in can have come since the events were read.
func (s *sender) token(ctx context.Context, who usage.Person, refused string) (string, error) {
	token, err := s.ports.Tokens.Token(ctx, refused)
	switch {
	case errors.Is(err, ErrNoSignIn):
		return "", &stopError{ErrNoSignIn.Error()}
	case err != nil:
		return "", fmt.Errorf("there is no token for the reports: %w", err)
	case token.Value == "":
		return "", errors.New("there is no token for the reports")
	case token.Person != who:
		return "", errors.New("the events that wait are of another person than the sign-in")
	}
	return token.Value, nil
}

func (s *sender) export(ctx context.Context, token string, batch Batch) (Answer, error) {
	events := make([]usage.Event, len(batch.Items))
	for i, item := range batch.Items {
		events[i] = item.Event
	}
	return s.ports.Exporter.Export(ctx, token, events)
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
func (s *sender) settle(items []Item, answer Answer) error {
	n := len(items)
	success := answer.Status >= 200 && answer.Status <= 299
	if success && answer.Rejected < int64(n) {
		s.succeeded()
	}
	switch {
	case success && answer.Rejected <= 0:
		return s.mark(items, "")
	case success && (n == 1 || answer.Rejected == int64(n)):
		return s.mark(items, "the address left it out of a success")
	case success:
		s.size = n / 2
		return nil
	}
	switch answer.Status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &laterError{status: answer.Status, after: answer.RetryAfter}
	case http.StatusUnauthorized:
		return &stopError{"the address does not accept the sign-in (status 401)"}
	case http.StatusForbidden:
		return &stopError{"the address does not allow this person to report (status 403)"}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		// The address is wrong, and not the events.
		return &stopError{fmt.Sprintf("the address is not one that takes reports (status %d)", answer.Status)}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		if n > 1 {
			s.size = n / 2
			return nil
		}
	}
	if answer.Status < 400 {
		// A redirect says nothing about the events. No collector has seen them.
		return &stopError{fmt.Sprintf("the address does not answer as a collector does (status %d); a redirect is not followed", answer.Status)}
	}
	return s.mark(items, fmt.Sprintf("status %d", answer.Status))
}

// mark notes that events were sent, or why they were refused.
func (s *sender) mark(items []Item, refusal string) error {
	if err := s.ports.Queue.Mark(items, refusal != ""); err != nil {
		return fmt.Errorf("the answer to a report cannot be noted: %w", err)
	}
	s.size = min(2*s.size, maxBatch)
	if refusal != "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.state.Refused += len(items)
		s.state.LastRefusal = refusal
	}
	return nil
}

func (s *sender) succeeded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.LastSuccess = s.clock.Now()
}

// note keeps the problem for the state, and logs one that is new.
func (s *sender) note(err error, stopped bool) {
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	s.mu.Lock()
	before := s.state.Problem
	s.state.Problem, s.state.Stopped = problem, stopped
	s.mu.Unlock()
	if problem != "" && problem != before {
		s.logf("usage: the reports to an address of %s wait: %s", s.name.Org, problem)
	}
}

func (s *sender) now() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}
