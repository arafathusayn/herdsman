package send

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/arafathusayn/herdsman/internal/usage"
)

var (
	// ErrOff is an address that gets no reports now.
	ErrOff = errors.New("no reports go to this address now")
	// ErrChanged is a test that ended because the sign-in or the settings changed.
	ErrChanged = errors.New("the sign-in or the settings changed during the test")
)

// Test asks an address with an empty request whether it takes the reports of the
// person who is signed in. It changes nothing in the queue, and what it finds is not
// noted for the sender. An address without a sender is not asked.
//
// The request has the token of the sign-in. So may is asked right before it: it says
// who may be tested there, and its error is returned when nobody may. An interrupt
// ends a test as it ends a request with reports.
//
// The error is for a person, and FixOf says what helps.
func (g *Senders) Test(ctx context.Context, name Name, may func() (usage.Person, error)) error {
	g.mu.Lock()
	s, problem := g.senders[name], g.broken[name]
	g.mu.Unlock()
	switch {
	case problem != "":
		return &stopError{problem, FixAddress}
	case s == nil:
		return ErrOff
	}
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(g.ctx, cancel)()
	t := &trial{abort: cancel}
	defer s.testing(t)()
	if _, err := may(); err != nil { // Then nobody is asked for a token.
		return err
	}
	err := s.test(inner, t, may)
	if err != nil && inner.Err() != nil && ctx.Err() == nil {
		return ErrChanged
	}
	return err
}

// trial is a test that is under way. The lock of its sender guards fetched and stale,
// which are as those of a step.
type trial struct {
	abort          context.CancelFunc
	fetched, stale bool
}

func (s *sender) test(ctx context.Context, t *trial, may func() (usage.Person, error)) error {
	token, err := s.ports.Tokens.Token(ctx, "")
	switch {
	case errors.Is(err, ErrNoSignIn):
		return &stopError{ErrNoSignIn.Error(), FixSignIn}
	case err != nil:
		return &stopError{fmt.Sprintf("there is no token for the test: %v", err), FixLater}
	case token.Value == "":
		return &stopError{"there is no token for the test", FixLater}
	}
	who, err := may()
	switch {
	case !s.useToken(t):
		return ErrChanged
	case err != nil:
		return err
	case who != token.Person:
		return ErrChanged
	}
	answer, err := s.ports.Exporter.Export(ctx, token.Value, nil)
	switch {
	case errors.Is(err, ErrCertificate):
		return &stopError{err.Error(), FixCertificate}
	case err != nil:
		return &stopError{err.Error(), FixConnection}
	}
	if problem := inTheWay(answer); problem != nil {
		return problem
	}
	switch {
	case answer.Status >= http.StatusInternalServerError:
		return &stopError{fmt.Sprintf("the address has a problem of its own (status %d)", answer.Status), FixLater}
	case answer.Status >= http.StatusBadRequest:
		return &stopError{fmt.Sprintf("the address does not take an empty request as a collector does (status %d)", answer.Status), FixAddress}
	}
	return nil
}

// useToken says whether nothing has changed since the test began. From then on an
// interrupt ends it.
func (s *sender) useToken(t *trial) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.fetched = true
	return !t.stale
}

// testing lets an interrupt end a test, until the function that it returns is called.
func (s *sender) testing(t *trial) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trials == nil {
		s.trials = map[*trial]bool{}
	}
	s.trials[t] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.trials, t)
	}
}

// endTests ends the tests that are under way. One that fetches a token goes on with
// that, as a step does, and then does not use it. The caller has the lock.
func (s *sender) endTests() {
	for t := range s.trials {
		t.stale = true
		if t.fetched {
			t.abort()
		}
	}
}

// FixOf says what helps against an error of Test. It is empty when nothing was
// tested.
func FixOf(err error) Fix {
	if stop, ok := errors.AsType[*stopError](err); ok {
		return stop.fix
	}
	if _, ok := errors.AsType[*laterError](err); ok {
		return FixLater
	}
	return ""
}
