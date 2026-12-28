package usage_test

import (
	"errors"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// newPair is two organisations, each with an account of its own and a person of
// its own who tracks their personal use.
func newPair(t *testing.T) (*usage.Group, *bench, *bench) {
	a, b := newBench(t), newBench(t)
	a.rules.Accounts, a.rules.Others = []string{"claude:org-a", "claude:org-a2"}, []string{"claude:org-b"}
	b.rules.Accounts, b.rules.Others = []string{"claude:org-b"}, []string{"claude:org-a", "claude:org-a2"}
	b.person = &usage.Person{Issuer: "other", Subject: "ada"}
	a.personal, b.personal = true, true
	g := &usage.Group{}
	g.Put("a", a.tracker)
	g.Put("b", b.tracker)
	return g, a, b
}

func TestAnOrganisationGetsNothingOfAnother(t *testing.T) {
	g, a, b := newPair(t)
	secret, err := g.Begin("claude")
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
	secret, err := g.Begin("claude")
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
	if _, err := g.Begin("claude"); !errors.Is(err, usage.ErrOff) {
		t.Errorf("%v", err)
	}
}

func TestAFailureOfOneOrganisationIsItsOwn(t *testing.T) {
	g, a, b := newPair(t)
	secret, err := g.Begin("claude")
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
	a.rules.Services = nil
	if !g.Reports("codex") {
		t.Error("codex is reported to b")
	}
	if secret, err = g.Begin("codex"); err != nil {
		t.Fatal(err)
	}
	if g.End(secret); g.Known(secret) {
		t.Error("it lives on")
	}
	a.rules.Services, b.failing = []string{"codex"}, errors.New("broken")
	if _, err := g.Begin("codex"); !errors.Is(err, b.failing) {
		t.Errorf("%v", err)
	}
	if err := g.Line("unknown", nil); !errors.Is(err, usage.ErrUnknown) {
		t.Error(err)
	}
}
