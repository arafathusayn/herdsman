// Package peopletest has a small world to test package people in, and the tests that
// every store of it has to pass.
package peopletest

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Clock is a clock that moves only when it is told to.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// Now is the time.
func (c *Clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

// Add moves the clock, also back.
func (c *Clock) Add(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// Provider implements people.Verifier for tokens that it made itself.
type Provider struct {
	mu     sync.Mutex
	proofs map[string]people.Proof
	down   bool
	during func()
}

// Token makes a token that says this.
func (p *Provider) Token(proof people.Proof) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proofs == nil {
		p.proofs = map[string]people.Proof{}
	}
	token := "google-" + strconv.Itoa(len(p.proofs))
	p.proofs[token] = proof
	return token
}

// Down makes the provider unreachable, or reachable again.
func (p *Provider) Down(down bool) { p.mu.Lock(); p.down = down; p.mu.Unlock() }

// During is called in the middle of the next check.
func (p *Provider) During(fn func()) { p.mu.Lock(); p.during = fn; p.mu.Unlock() }

// Verify implements people.Verifier.
func (p *Provider) Verify(_ context.Context, token string) (people.Proof, error) {
	p.mu.Lock()
	proof, ok := p.proofs[token]
	down, during := p.down, p.during
	p.during = nil
	p.mu.Unlock()
	if during != nil {
		during()
	}
	switch {
	case down:
		return people.Proof{}, people.ErrUnavailable
	case !ok:
		return people.Proof{}, people.Refusal{Reason: people.BadProof}
	}
	return proof, nil
}

// Around stands for the rights and for the waiting work.
type Around struct {
	mu      sync.Mutex
	Admin   []string // Who was made the first admin, in order.
	Last    string   // The last admin, who may not go.
	Stopped []string // Whose work was stopped.
	Fail    error    // What every call gives from now on.
}

// ErrLastAdmin is what Around says about the last admin.
var ErrLastAdmin = errors.New("the last admin has to stay")

// MakeFirst implements people.Admins.
func (a *Around) MakeFirst(_ context.Context, person string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Fail == nil {
		a.Admin = append(a.Admin, person)
	}
	return a.Fail
}

// MayGo implements people.Admins.
func (a *Around) MayGo(_ context.Context, person string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Fail == nil && person == a.Last {
		return ErrLastAdmin
	}
	return a.Fail
}

// Stop implements people.Waiting.
func (a *Around) Stop(_ context.Context, person string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Fail == nil {
		a.Stopped = append(a.Stopped, person)
	}
	return a.Fail
}

// StoppedFor says how often the work of a person was stopped.
func (a *Around) StoppedFor(person string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, stopped := range a.Stopped {
		if stopped == person {
			n++
		}
	}
	return n
}

// The names in the world.
const (
	Issuer     = "https://accounts.example"
	Client     = "client-1"
	FirstEmail = "first@example.org"
)

// World is a Cloud with everything around it.
type World struct {
	*people.Service
	T      testing.TB
	Clock  *Clock
	Google *Provider
	Around *Around
	Store  people.Store
	Home   origin.Address
}

// NewWorld makes a world on a store.
func NewWorld(t testing.TB, store people.Store) *World {
	t.Helper()
	home, err := origin.Parse("https://cloud.example.org")
	if err != nil {
		t.Fatal(err)
	}
	w := &World{T: t, Clock: &Clock{now: time.Date(2030, 1, 2, 3, 4, 5, 678_900_000, time.UTC)}, Google: &Provider{}, Around: &Around{}, Store: store, Home: home}
	w.Restart(store)
	return w
}

// Restart makes a new Service on a store, as a new process does.
func (w *World) Restart(store people.Store) {
	w.T.Helper()
	s, err := people.New(people.Options{Address: w.Home, SignIn: w.Google, Usage: w.Google, Store: store, Admins: w.Around, Waiting: w.Around,
		Now: w.Clock.Now, FirstAdminEmail: FirstEmail})
	if err != nil {
		w.T.Fatal(err)
	}
	w.Store, w.Service = store, s
}

// Proof is what the provider says now about somebody. Its times are whole seconds.
func (w *World) Proof(subject, nonce string) people.Proof {
	issued := w.Clock.Now().Truncate(time.Second)
	return people.Proof{Identity: people.Identity{Issuer: Issuer, Subject: subject}, Email: subject + "@example.org", Client: Client, Nonce: nonce,
		Issued: issued, Expires: issued.Add(time.Hour)}
}

// Begin gets a challenge and the provider's token for it.
func (w *World) Begin(subject string) (challenge, token string) {
	challenge = w.Challenge()
	return challenge, w.Google.Token(w.Proof(subject, w.Home.Nonce(challenge)))
}

// SignIn signs somebody in.
func (w *World) SignIn(subject string) people.Tokens {
	w.T.Helper()
	got, err := w.Exchange(context.Background(), first(w.Begin(subject)), w.last())
	if err != nil {
		w.T.Fatalf("sign-in of %s: %v (%s)", subject, err, people.ReasonOf(err))
	}
	return got
}

func first(a, _ string) string { return a }

func (w *World) last() string {
	w.Google.mu.Lock()
	defer w.Google.mu.Unlock()
	return "google-" + strconv.Itoa(len(w.Google.proofs)-1)
}

// Who is the subject of an access token.
func (w *World) Who(t people.Tokens) people.Subject {
	w.T.Helper()
	who, err := w.Authenticate(context.Background(), t.Access)
	if err != nil {
		w.T.Fatalf("%v (%s)", err, people.ReasonOf(err))
	}
	return who
}

// Refused fails the test unless the error is a refusal for this reason. No reason means
// no error.
func (w *World) Refused(err error, want people.Reason) {
	w.T.Helper()
	if got := people.ReasonOf(err); got != want || want == "" && err != nil {
		w.T.Errorf("got %v (%q), want a refusal: %q", err, got, want)
	}
}

// OK fails the test on an error.
func (w *World) OK(err error) {
	w.T.Helper()
	if err != nil {
		w.T.Fatalf("%v (%s)", err, people.ReasonOf(err))
	}
}
