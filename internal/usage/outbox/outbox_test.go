package outbox

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

const (
	first  = "https://a.example"
	second = "https://b.example"
)

// office is one organisation with a real queue and a real session of a tool.
type office struct {
	t       *testing.T
	db      store.Conn
	box     *Outbox
	rules   usage.Rules
	tracker *usage.Tracker
	session usage.SessionKey
	now     time.Time
}

func open(t *testing.T) *office {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "a.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	o := &office{t: t, db: db, box: New(db, "acme"), now: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC), rules: usage.Rules{Endpoints: []string{first}, Services: []string{"claude"}, Accounts: []string{"claude:org"}}}
	o.signIn("ada")
	o.tracker = usage.New(o.box, usage.NoMemory{}, tools.All(), o.rules, func() time.Time { return o.now })
	if o.session, err = usagetest.Begin(o.tracker, "claude", o.now); err != nil {
		t.Fatal(err)
	}
	return o
}

func (o *office) must(err error) {
	o.t.Helper()
	if err != nil {
		o.t.Fatal(err)
	}
}

func (o *office) signIn(subject string) {
	o.t.Helper()
	o.must(store.SignInUsage(o.db, "acme", store.UsagePerson{Issuer: "https://id.example.org", Subject: subject, SignIn: rand.Text(), SignedIn: o.now}))
}

func (o *office) revision() string {
	o.t.Helper()
	_, signIn, err := o.box.Consents()
	o.must(err)
	return usage.Revision(signIn, o.rules.Endpoints)
}

func (o *office) agree() {
	o.t.Helper()
	o.must(o.box.Agree("claude", o.rules.Endpoints, o.revision()))
}

func (o *office) use(tokens int64) {
	o.t.Helper()
	o.now = o.now.Add(time.Second)
	o.must(o.tracker.Metrics(o.session, usagetest.Claude(usagetest.Point{Session: "x", Account: "home", Kind: "input", Count: tokens, Start: o.now.Add(-time.Second), End: o.now})))
}

func (o *office) follow(change func(*usage.Rules)) {
	o.t.Helper()
	change(&o.rules)
	o.tracker.Use(o.rules)
	o.must(o.db.Tx(func(tx store.Conn) error { return New(tx, "acme").Follow(o.rules) }))
}

// waits has the events of a name for an address, with their tokens.
func (o *office) waits(endpoint, name string) (tokens []float64) {
	o.t.Helper()
	events, err := store.WaitingUsageEvents(o.db, "acme", 0, 100)
	o.must(err)
	for _, e := range events {
		var body Body
		err := json.Unmarshal(e.Body, &body)
		o.must(err)
		if e.Queue.Endpoint == endpoint && body.Name == name {
			total, _ := body.Attributes["tokens.total"].(float64)
			tokens = append(tokens, total)
		}
	}
	return tokens
}

func (o *office) want(endpoint, name string, want ...float64) {
	o.t.Helper()
	if got := o.waits(endpoint, name); !slices.Equal(got, want) {
		o.t.Errorf("%s for %s: %v, want %v", name, endpoint, got, want)
	}
}

func TestALaterAddressGetsNothingUnderAnOldYes(t *testing.T) {
	o := open(t)
	o.agree()
	o.use(7)
	o.follow(func(r *usage.Rules) { r.Endpoints = []string{first, second} })
	o.use(2)
	o.want(first, usage.EventTokens, 9)
	o.want(second, usage.EventTokens)
	o.agree()
	o.use(3)
	o.want(first, usage.EventTokens, 9, 3)
	o.want(second, usage.EventTokens, 3) // Nothing of what was used before it was named.
}

func TestALaterSignInGetsNothingUnderAnOldYes(t *testing.T) {
	for _, subject := range []string{"ada", "bob"} {
		o := open(t)
		o.agree()
		o.use(7)
		before := o.revision()
		o.signIn(subject)
		o.want(first, usage.EventTokens) // What waited was agreed to in another sign-in.
		if subject == "ada" {
			o.use(2)
			o.want(first, usage.EventTokens)
		}
		if err := o.box.Agree("claude", o.rules.Endpoints, before); !errors.Is(err, usage.ErrOtherQuestion) {
			t.Errorf("%s: a yes to the question of before: %v", subject, err)
		}
	}
	o := open(t)
	revision := o.revision()
	o.must(store.EndUsage(o.db, "acme"))
	if err := o.box.Agree("claude", o.rules.Endpoints, revision); !errors.Is(err, usage.ErrNoSignIn) {
		t.Errorf("a yes after the sign-in ended: %v", err)
	}
}

func TestOffAndOnStartsAtZero(t *testing.T) {
	o := open(t)
	o.agree()
	o.use(7)
	o.must(o.box.Withdraw("claude"))
	o.want(first, usage.EventTokens)
	o.agree()
	o.use(2)
	o.want(first, usage.EventTokens, 2)
}

func TestARemovedServiceLosesItsWaitingReports(t *testing.T) {
	o := open(t)
	o.agree()
	o.use(7)
	o.must(usagetest.Queue(o.box, o.rules, "claude", usage.Event{ID: "limit", Name: usage.EventLimit, Service: "claude"}, usage.Event{ID: "other", Name: usage.EventLimit, Service: "codex"}))
	o.follow(func(r *usage.Rules) { r.Services = []string{"codex"} })
	o.want(first, usage.EventTokens)
	o.want(first, usage.EventLimit, 0) // the one of codex
	o.want(first, usage.EventActive, 0)
	// Nothing of before comes back with the service.
	o.follow(func(r *usage.Rules) { r.Services = []string{"codex", "claude"} })
	o.use(2)
	o.want(first, usage.EventTokens, 2)
}

func TestReadingsAreThoseOfThePersonSignedIn(t *testing.T) {
	limit := func(o *office) {
		o.must(usagetest.Queue(o.box, o.rules, "claude", usage.Event{ID: "limit", Name: usage.EventLimit, Service: "claude", Time: o.now, Attributes: map[string]any{"service": "claude", "limit.name": "five_hour", "limit.used_percent": 77.0, "limit.resets_at": o.now.Add(time.Hour).Format(time.RFC3339Nano)}}))
		events, err := store.NextUsageEvents(o.db, store.UsageQueue{Org: "acme", Endpoint: first}, 10)
		o.must(err)
		for i, e := range events {
			_, err := store.MarkUsageEvent(o.db, e.Seq, []store.UsageState{store.UsageSent, store.UsageRefused}[i%2], e.Digest)
			o.must(err)
		}
	}
	for name, c := range map[string]struct {
		then func(o *office) error
		want int
	}{
		"the same person again": {func(o *office) error { o.signIn("ada"); return nil }, 1},
		"another person":        {func(o *office) error { o.signIn("bob"); return nil }, 0},
		"signed out":            {func(o *office) error { return store.SignOutUsage(o.db, "acme") }, 0},
	} {
		o := open(t)
		limit(o)
		o.must(c.then(o))
		if got, err := o.box.Readings(o.now); err != nil || len(got) != c.want {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

// Whatever changes between the look at the sign-in and the delivery, what is personal goes
// out only under the same sign-in and yes. The rest needs only the same person.
func TestADeliveryUnderAnotherBinding(t *testing.T) {
	for name, c := range map[string]struct {
		change     func(o *office) error
		own, limit int
		err        error
		noYes      bool
	}{
		"nothing":                       {func(*office) error { return nil }, 1, 1, nil, false},
		"another service":               {func(o *office) error { return o.box.Agree("codex", o.rules.Endpoints, o.revision()) }, 1, 1, nil, false},
		"signed out":                    {func(o *office) error { return store.SignOutUsage(o.db, "acme") }, 0, 0, usage.ErrNoSignIn, false},
		"the sign-in ended":             {func(o *office) error { return store.EndUsage(o.db, "acme") }, 0, 0, usage.ErrNoSignIn, false},
		"another person":                {func(o *office) error { o.signIn("bob"); return nil }, 0, 0, nil, false},
		"the same person again":         {func(o *office) error { o.signIn("ada"); return nil }, 0, 1, nil, false},
		"the yes taken back":            {func(o *office) error { return o.box.Withdraw("claude") }, 0, 1, nil, false},
		"another person, no yes":        {func(o *office) error { o.signIn("bob"); return nil }, 0, 0, nil, true},
		"the same person again, no yes": {func(o *office) error { o.signIn("ada"); return nil }, 0, 1, nil, true},
		"another yes":                   {func(o *office) error { o.must(o.box.Withdraw("claude")); o.agree(); return nil }, 0, 1, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			o := open(t)
			if !c.noYes {
				o.agree()
			}
			by, err := o.box.Binding(o.rules, "claude")
			o.must(err)
			o.must(c.change(o))
			taken, err := o.box.Deliver(o.rules, usage.Handover{Service: "claude", Binding: by, Events: []usage.Event{
				{ID: "own", Name: usage.EventTokens, Service: "claude", Personal: true, To: o.rules.Endpoints}, {ID: "limit", Name: usage.EventLimit, Service: "claude", To: o.rules.Endpoints},
			}})
			if !errors.Is(err, c.err) || taken != (c.own == 1) {
				t.Errorf("taken: %v, %v", taken, err)
			}
			if own, limits := len(o.waits(first, usage.EventTokens)), len(o.waits(first, usage.EventLimit)); own != c.own || limits != c.limit {
				t.Errorf("%d totals and %d limits wait", own, limits)
			}
		})
	}
}

func TestNobodyDeliversNothing(t *testing.T) {
	for name, end := range map[string]func(store.Conn, string) error{"signed out": store.SignOutUsage, "the sign-in ended": store.EndUsage} {
		o := open(t)
		o.must(end(o.db, "acme"))
		taken, err := o.box.Deliver(o.rules, usage.Handover{Service: "claude", Events: []usage.Event{{ID: "limit", Name: usage.EventLimit, Service: "claude", To: o.rules.Endpoints}}})
		if !errors.Is(err, usage.ErrNoSignIn) || taken || len(o.waits(first, usage.EventLimit)) != 0 {
			t.Errorf("%s: taken %v, %v", name, taken, err)
		}
	}
}
