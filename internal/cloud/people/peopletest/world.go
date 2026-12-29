// Package peopletest has a small world to test package people in, and the tests that
// every store of it has to pass.
package peopletest

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
)

// Fixture is a store and what a test has to do around it.
type Fixture struct {
	Store people.Store
	// Note writes a line into the transaction that the context carries, as another
	// package does with its own rows. Without a transaction it gives an error.
	Note func(ctx context.Context, line string) error
	// Notes are the lines that are kept, in order.
	Notes func() []string
	// Restore does what a restore of a backup does to the installation: a new epoch
	// that began at this time.
	Restore func(since time.Time)
	// Changes writes down who ended what.
	Changes people.Changes
	// Rights tells of lost rights. Without it a test does that with World.Lose.
	Rights people.Rights
}

// losses tells of the losses that a test makes up.
type losses struct{ tell []func(people.Loss) }

func (l *losses) OnLoss(fn func(people.Loss)) { l.tell = append(l.tell, fn) }

// OnMemory is the fixture for a store in memory.
func OnMemory(s *memory.Store) Fixture {
	return Fixture{Store: s, Note: s.Note, Notes: s.Notes, Restore: s.Restore, Changes: s}
}

// Clock implements people.Clock. It moves only when it is told to, and calls what is due
// before Add returns.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	slept  time.Duration
	passed time.Duration // What the timers go by: neither Correct nor Sleep changes it.
	timers []timer
}

type timer struct {
	due     time.Duration
	fn      func()
	stopped *bool
}

// Now implements people.Clock.
func (c *Clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

// Elapsed implements people.Clock.
func (c *Clock) Elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.passed + c.slept
}

// AfterFunc implements people.Clock.
func (c *Clock) AfterFunc(d time.Duration, fn func()) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	stopped := new(bool)
	c.timers = append(c.timers, timer{due: c.passed + d, fn: fn, stopped: stopped})
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.timers = slices.DeleteFunc(c.timers, func(t timer) bool { return t.stopped == stopped })
	}
}

// Waiting is how many timers there are.
func (c *Clock) Waiting() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.timers) }

// Add lets time pass.
func (c *Clock) Add(d time.Duration) { c.add(d, func(fn func()) { fn() }) }

// AddBusy lets time pass while what is due can hang. It waits for nothing.
func (c *Clock) AddBusy(d time.Duration) { c.add(d, func(fn func()) { go fn() }) }

func (c *Clock) add(d time.Duration, call func(func())) {
	c.mu.Lock()
	end := c.passed + d
	for {
		next := -1
		for i, t := range c.timers {
			if t.due <= end && (next < 0 || t.due < c.timers[next].due) {
				next = i
			}
		}
		if next < 0 {
			break
		}
		t := c.timers[next]
		c.timers = slices.Delete(c.timers, next, next+1)
		if t.due > c.passed {
			c.now, c.passed = c.now.Add(t.due-c.passed), t.due
		}
		c.mu.Unlock()
		call(t.fn)
		c.mu.Lock()
	}
	c.now, c.passed = c.now.Add(end-c.passed), end
	c.mu.Unlock()
}

// Sleep lets time pass while the machine sleeps, so that all timers stand still.
func (c *Clock) Sleep(d time.Duration) {
	c.mu.Lock()
	c.now, c.slept = c.now.Add(d), c.slept+d
	c.mu.Unlock()
}

// Correct sets the clock forward or back. No time passes.
func (c *Clock) Correct(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// Provider implements people.Verifier for tokens that it made itself.
type Provider struct {
	name   string // Its tokens begin with this, or with google-.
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
	token := cmp.Or(p.name, "google-") + strconv.Itoa(len(p.proofs))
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

// Around stands for the rights and for the waiting work. What it writes is in the
// transaction of the store.
type Around struct {
	Last string // The last admin, who may not go.
	Fail error  // What every call gives from now on.
	on   Fixture
}

// ErrLastAdmin is what Around says about the last admin.
var ErrLastAdmin = errors.New("the last admin has to stay")

const adminNote, stopNote, grantNote = "admin ", "stop ", "grant "

// MakeFirst implements people.Admins.
func (a *Around) MakeFirst(ctx context.Context, p people.Person, _ time.Time) error {
	if a.Fail != nil {
		return a.Fail
	}
	return a.on.Note(ctx, adminNote+p.ID)
}

// MayGo implements people.Admins.
func (a *Around) MayGo(_ context.Context, person string) error {
	if a.Fail == nil && person == a.Last {
		return ErrLastAdmin
	}
	return a.Fail
}

// Stop implements people.Waiting.
func (a *Around) Stop(ctx context.Context, person string) error {
	if a.Fail != nil {
		return a.Fail
	}
	return a.on.Note(ctx, stopNote+person)
}

// Admins is who was made the first admin, in order.
func (a *Around) Admins() (people []string) {
	for _, note := range a.on.Notes() {
		if person, ok := strings.CutPrefix(note, adminNote); ok {
			people = append(people, person)
		}
	}
	return people
}

// StoppedFor says how often the work of a person was stopped.
func (a *Around) StoppedFor(person string) (n int) {
	for _, note := range a.on.Notes() {
		if note == stopNote+person {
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
	Computer   = "computer-0123456789abcdef"
)

// World is a Cloud with everything around it.
type World struct {
	*people.Service
	T      testing.TB
	Clock  *Clock
	Google *Provider
	Around *Around
	// Verifier checks the provider's tokens. It is Google unless a test changes it
	// before a Restart.
	Verifier people.Verifier
	// Site is the provider for a browser. It knows other tokens than Google.
	Site     *Site
	Fixture  Fixture
	Home     origin.Address
	Computer string // The one that Exchange is for.
	orders   int
	losses   losses
}

// NewWorld makes a world on a store. It is the year 2030 there.
func NewWorld(t testing.TB, on Fixture) *World {
	t.Helper()
	home, err := origin.Parse("https://cloud.example.org")
	if err != nil {
		t.Fatal(err)
	}
	w := &World{T: t, Clock: &Clock{now: time.Date(2030, 1, 2, 3, 4, 5, 678_900_000, time.UTC)}, Google: &Provider{}, Around: &Around{}, Home: home, Computer: Computer}
	w.Verifier, w.Site = w.Google, &Site{Provider: Provider{name: "site-"}}
	w.Restart(on)
	return w
}

// Restart makes a new Service on a store, as a new process does.
func (w *World) Restart(on Fixture) {
	w.T.Helper()
	w.Fixture, w.Around.on = on, on
	s, err := people.New(w.Options())
	if err != nil {
		w.T.Fatal(err)
	}
	w.Service = s
}

// Options are those of the Service.
func (w *World) Options() people.Options {
	var rights people.Rights = &w.losses
	if w.Fixture.Rights != nil {
		rights = w.Fixture.Rights
	}
	return people.Options{Address: w.Home, SignIn: w.Verifier, Usage: w.Verifier, Browser: w.Site, Store: w.Fixture.Store, Changes: w.Fixture.Changes, Admins: w.Around, Waiting: w.Around, Rights: rights,
		Time: people.StartTime(w.Clock), FirstAdminEmail: FirstEmail}
}

// Lose tells the Service that rights were lost.
func (w *World) Lose(l people.Loss) {
	for _, tell := range w.losses.tell {
		tell(l)
	}
}

// Challenge begins a sign-in.
func (w *World) Challenge() string {
	w.T.Helper()
	challenge, err := w.Service.Challenge()
	w.OK(err)
	return challenge
}

// Exchange finishes a sign-in on the computer of the world.
func (w *World) Exchange(ctx context.Context, challenge, token string) (people.Tokens, error) {
	return w.Service.Exchange(ctx, challenge, token, w.Computer)
}

// Order is a new one of an admin, who may do everything.
func (w *World) Order() people.Order {
	w.orders++
	return people.Order{Actor: "admin", Computer: Computer, ID: "order-" + strconv.Itoa(w.orders),
		Allowed: func(context.Context) (string, error) { return "test", nil }}
}

// EndAccess gives an order of its own.
func (w *World) EndAccess(ctx context.Context, id string) error {
	_, err := w.Service.EndAccess(ctx, w.Order(), id)
	return err
}

// Remove gives an order of its own.
func (w *World) Remove(ctx context.Context, id string) error {
	_, err := w.Service.Remove(ctx, w.Order(), id)
	return err
}

// TakeBack gives an order of its own.
func (w *World) TakeBack(ctx context.Context, id string) error {
	_, err := w.Service.TakeBack(ctx, w.Order(), id)
	return err
}

// Purge gives an order of its own.
func (w *World) Purge(ctx context.Context, id string) error {
	_, err := w.Service.Purge(ctx, w.Order(), id)
	return err
}

// Follow opens an answer, for tests that look only at its end.
func (w *World) Follow(ctx context.Context, who people.Subject) (context.Context, func(), error) {
	a, err := w.Service.Follow(ctx, who)
	if err != nil {
		return nil, nil, err
	}
	return a.Context, a.Close, nil
}

// Confirm asks as a use case does before it writes.
func (w *World) Confirm(who people.Subject) error {
	return w.Fixture.Store.Read(context.Background(), func(_ context.Context, v people.View) error { return w.Service.Confirm(v, who) })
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
