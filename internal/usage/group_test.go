package usage_test

import (
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// newPair is two organisations, each with an account of its own and a person of
// its own who tracks their personal use.
func newPair(t *testing.T) (*usage.Group, *bench, *bench) {
	a, b := newBench(t), newBench(t)
	a.rules.Accounts, a.rules.Others = []string{"claude:org-a", "claude:org-a2"}, []string{"claude:org-b"}
	b.rules.Accounts, b.rules.Others = []string{"claude:org-b"}, []string{"claude:org-a", "claude:org-a2"}
	a.tracker.Use(a.rules)
	b.tracker.Use(b.rules)
	b.person = &usage.Person{Issuer: "other", Subject: "ada"}
	a.personal, b.personal = true, true
	g := &usage.Group{}
	g.Put("a", a.tracker)
	g.Put("b", b.tracker)
	return g, a, b
}

func TestAnOrganisationGetsNothingOfAnother(t *testing.T) {
	g, a, b := newPair(t)
	secret, err := usagetest.Begin(g, "claude", a.now)
	if err != nil || !g.Known(secret) || len(a.named(usage.EventActive)) != 1 || len(b.named(usage.EventActive)) != 1 {
		t.Fatal(err)
	}
	for _, account := range []string{"org-a", "org-a2", "org-b"} {
		a.must(g.Line(secret, a.line(account, 40)))
		a.now, b.now = a.now.Add(1e9), b.now.Add(1e9)
		a.must(g.Metrics(secret, a.point(account, account, 7)))
	}
	if len(a.limits()) != 2 || len(b.limits()) != 1 {
		t.Errorf("limits: %v and %v", a.limits(), b.limits())
	}
	if len(a.named(usage.EventTokens)) != 0 || len(b.named(usage.EventTokens)) != 0 {
		t.Error("the use of a company's account counted as personal")
	}
	a.must(g.Metrics(secret, a.point("mine", "my-own", 7)))
	if len(a.named(usage.EventTokens)) != 1 || len(b.named(usage.EventTokens)) != 1 {
		t.Error("the person's own use is missing")
	}
}

func TestASessionOutlivesOneOrganisation(t *testing.T) {
	g, a, b := newPair(t)
	secret, err := usagetest.Begin(g, "claude", a.now)
	if err != nil {
		t.Fatal(err)
	}
	g.Remove("a")
	puts := a.puts
	a.must(g.Metrics(secret, a.point("mine", "my-own", 7)))
	if a.puts != puts || len(b.named(usage.EventTokens)) != 1 {
		t.Error("the message went to the wrong ones")
	}
	g.Remove("b")
	if g.Known(secret) || !errors.Is(g.Line(secret, []byte("{}")), usage.ErrUnknown) || g.Reports("claude") {
		t.Error("a session of nobody")
	}
	if _, err := usagetest.Begin(g, "claude", a.now); !errors.Is(err, usage.ErrOff) {
		t.Errorf("%v", err)
	}
}

// One sign-in that changed during a start is enough: no organisation gets anything.
func TestAStartWithAnotherSignInCountsForNobody(t *testing.T) {
	for name, change := range map[string]func(*usage.Group, *bench){
		"in the database": func(_ *usage.Group, b *bench) { b.person = &usage.Person{Issuer: "other", Subject: "bob"} },
		"and it was seen": func(g *usage.Group, _ *bench) { g.Remove("b") },
	} {
		for range 9 { // The order of the organisations is a random one.
			g, a, b := newPair(t)
			secret, err := g.Reserve("claude")
			a.must(err)
			change(g, b)
			if err := g.Confirm(secret, a.now); !errors.Is(err, usage.ErrOff) || g.Known(secret) || a.puts+b.puts != 0 {
				t.Errorf("%s: %v, %d", name, err, a.puts+b.puts)
			}
		}
	}
}

// The second sign-in changes when the first organisation has its day already. Its
// numbers of tokens do not go out then.
func TestARefusedStartLeavesNoTokens(t *testing.T) {
	for _, refused := range []bool{true, false} {
		a, b := newBench(t), newBench(t)
		b.person = &usage.Person{Issuer: "other", Subject: "ada"}
		g := &usage.Group{}
		for org, side := range map[string][2]*bench{"a": {a, b}, "b": {b, a}} {
			side[0].personal = true
			g.Put(org, usage.New(outboxFunc(func(rules usage.Rules, service string, build func(usage.Person, string) []usage.Event) error {
				err := side[0].Deliver(rules, service, build)
				if refused && side[0].puts > 0 {
					side[1].person = &usage.Person{Issuer: "other", Subject: "bob"}
				}
				return err
			}), tools.All(), side[0].rules, func() time.Time { return a.now }))
		}
		secret, err := g.Reserve("antigravity")
		a.must(err)
		a.must(g.Line(secret, usagetest.Antigravity("x", 0, 0, 0)))
		a.must(g.Line(secret, usagetest.Antigravity("x", 8, 100, 8)))
		err = g.Confirm(secret, a.now)
		tokens := len(a.named(usage.EventTokens)) + len(b.named(usage.EventTokens))
		if refused && (!errors.Is(err, usage.ErrOff) || tokens != 0 || g.Known(secret)) || !refused && (err != nil || tokens != 2) {
			t.Errorf("refused %v: %v, %d", refused, err, tokens)
		}
	}
}

func TestAFailureOfOneOrganisationIsItsOwn(t *testing.T) {
	g, a, b := newPair(t)
	secret, err := usagetest.Begin(g, "claude", a.now)
	if err != nil {
		t.Fatal(err)
	}
	message := a.point("mine", "my-own", 7)
	a.uncommit = errors.New("full")
	if err := g.Metrics(secret, message); !errors.Is(err, a.uncommit) || len(b.named(usage.EventTokens)) != 1 {
		t.Errorf("%v", err)
	}
	// The tool sends it again, and the other one counts it once.
	a.uncommit = nil
	a.must(g.Metrics(secret, message))
	if total, _ := b.tokens(); total != 7 {
		t.Errorf("counted %d", total)
	}
	if total, _ := a.tokens(); total != 7 {
		t.Errorf("counted %d", total)
	}
	// One that is not reported to by both begins for one.
	a.use(func(r *usage.Rules) { r.Services = nil })
	if !g.Reports("codex") {
		t.Error("codex is reported to b")
	}
	if secret, err = usagetest.Begin(g, "codex", a.now); err != nil {
		t.Fatal(err)
	}
	if g.End(secret); g.Known(secret) {
		t.Error("it lives on")
	}
	a.use(func(r *usage.Rules) { r.Services = []string{"codex"} })
	b.failing = errors.New("broken")
	if _, err := usagetest.Begin(g, "codex", a.now); !errors.Is(err, b.failing) {
		t.Errorf("%v", err)
	}
	if err := g.Line("unknown", nil); !errors.Is(err, usage.ErrUnknown) {
		t.Error(err)
	}
}

// An account that goes from one organisation to another is never of both, also not
// for a message that is under way.
func TestAnAccountMovesInOneStep(t *testing.T) {
	a, b := newBench(t), newBench(t)
	listed, others := a.rules, a.rules
	others.Accounts, others.Others = nil, listed.Accounts
	inside, release := make(chan string, 2), make(chan struct{})
	g, begun := &usage.Group{}, false
	for org, side := range map[string]struct {
		*bench
		rules usage.Rules
	}{"a": {a, listed}, "b": {b, others}} {
		slow := outboxFunc(func(rules usage.Rules, service string, build func(usage.Person, string) []usage.Event) error {
			if begun {
				inside <- org
				<-release
			}
			return side.Deliver(rules, service, build)
		})
		side.personal = true
		g.Put(org, usage.New(slow, tools.All(), side.rules, func() time.Time { return a.now }))
	}
	secret, err := usagetest.Begin(g, "claude", a.now)
	a.must(err)
	a.must(g.Line(secret, a.line("x", 40)))
	begun = true
	a.now = a.now.Add(time.Second)
	at := func(session, account string) usagetest.Point {
		return usagetest.Point{Session: session, Account: account, Kind: "input", Count: 1, Start: a.now, End: a.now}
	}
	message := usagetest.Claude(at("x", "org"), at("mine", "my-own")) // Both have something to store.
	sent, changed := make(chan error, 1), make(chan struct{})
	go func() { sent <- g.Metrics(secret, message) }()
	// One of them is storing, and the other one, which is changed, has not begun.
	next := map[string]usage.Rules{"a": others, "b": listed}
	delete(next, <-inside)
	go func() {
		g.Use(next)
		close(changed)
	}()
	select {
	case <-changed:
		t.Error("changed while a message was under way")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	a.must(<-sent)
	<-changed
	if len(a.limits()) != 1 || len(b.limits()) != 0 {
		t.Errorf("limits: %v and %v", a.limits(), b.limits())
	}
}
