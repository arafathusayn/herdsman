package peopletest

import (
	"context"
	"strconv"
	"sync"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// BrowserClient is the provider's client for browsers.
const BrowserClient = "client-of-browsers"

// Site implements people.Site. What a browser signs in with there is a Visit.
type Site struct {
	Provider
	visits   sync.Map // *Visit by code
	mu       sync.Mutex
	asked    int
	question people.Question
	redeem   func()
}

// Visit is a browser that comes back from the provider. A test changes what it brings, or
// what the provider says about the person.
type Visit struct {
	people.Begun
	Back     people.Back
	Proof    people.Proof
	Refusal  error // What the check of the provider's token gives, if anything.
	verifier string
}

// Address implements people.Site.
func (s *Site) Address(q people.Question) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.question = q
	return Issuer + "/sign-in?state=" + q.State + "&nonce=" + q.Nonce
}

// Asked is how often a code was to be redeemed.
func (s *Site) Asked() int { s.mu.Lock(); defer s.mu.Unlock(); return s.asked }

// During is called in the middle of the next redeeming.
func (s *Site) During(fn func()) { s.mu.Lock(); defer s.mu.Unlock(); s.redeem = fn }

// Redeem implements people.Site. A code works more than once, so that the Cloud has to look
// itself.
func (s *Site) Redeem(_ context.Context, back people.Back, verifier string) (string, error) {
	s.mu.Lock()
	s.asked++
	during := s.redeem
	s.redeem = nil
	s.mu.Unlock()
	if during != nil {
		during()
	}
	v, ok := s.visits.Load(back.Code)
	if !ok || back.Issuer != Issuer || v.(*Visit).verifier != verifier {
		return "", people.Refusal{Reason: people.BadProof}
	}
	if err := v.(*Visit).Refusal; err != nil {
		return "", err
	}
	return s.Token(v.(*Visit).Proof), nil
}

// Visit begins a sign-in in a browser, in which this person says yes to the provider.
func (w *World) Visit(subject string) *Visit {
	w.T.Helper()
	begun, err := w.BeginBrowser()
	w.OK(err)
	return w.LastVisit(begun, subject)
}

// LastVisit is the same for the sign-in that was begun last.
func (w *World) LastVisit(begun people.Begun, subject string) *Visit {
	w.Site.mu.Lock()
	q := w.Site.question
	w.Site.mu.Unlock()
	return w.Site.visit(begun, q, w.Proof(subject, q.Nonce))
}

func (s *Site) visit(begun people.Begun, q people.Question, proof people.Proof) *Visit {
	proof.Client = BrowserClient
	n := 0
	s.visits.Range(func(any, any) bool { n++; return true })
	v := &Visit{Begun: begun, Back: people.Back{State: q.State, Issuer: Issuer, Code: "code-" + strconv.Itoa(n)}, Proof: proof, verifier: q.Verifier}
	s.visits.Store(v.Back.Code, v)
	return v
}
