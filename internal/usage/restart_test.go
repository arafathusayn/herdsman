package usage_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// restarted is a pair whose daemon stopped, and the group of the next one. Nobody knows yet
// whether its session goes on.
type restarted struct {
	*usage.Group
	a, b *bench
	id   usage.SessionKey
}

func (r *restarted) put(org string, side *bench, p usage.Part) {
	side.tracker = usage.New(side, usage.Left(p), tools.All(), side.rules, func() time.Time { return side.now })
	side.tracker.Elapsed = func() (string, time.Duration, error) { return "a boot", time.Hour, nil }
	side.tracker.Hold()
	r.Put(org, side.tracker)
}

func (r *restarted) pass(d time.Duration) { r.a.now, r.b.now = r.a.now.Add(d), r.b.now.Add(d) }

// use sends what the person used.
func (r *restarted) use(tokens int) error {
	r.pass(time.Second)
	return r.Metrics(r.id, r.a.point("mine", "my-own", int64(tokens)))
}

// again is a clean stop and the next start.
func (r *restarted) again(t *testing.T) {
	t.Helper()
	parts, links, err := r.Leave()
	if err != nil {
		t.Fatal(err)
	}
	r.Group = &usage.Group{}
	r.put("a", r.a, parts["a"])
	r.put("b", r.b, parts["b"])
	r.Take(links)
}

func restart(t *testing.T) *restarted {
	t.Helper()
	_, a, b := newPair(t)
	a.rules.Endpoints, b.rules.Endpoints = []string{"https://a.example"}, []string{"https://b.example"}
	r := &restarted{Group: &usage.Group{}, a: a, b: b}
	r.put("a", a, usage.Part{})
	r.put("b", b, usage.Part{})
	r.Open("a")
	r.Open("b")
	var err error
	if r.id, err = usagetest.Begin(r.Group, "claude", a.now); err != nil {
		t.Fatal(err)
	}
	a.must(r.use(5))
	r.again(t)
	return r
}

// check says that the sign-in of an organisation holds, and takes the session up there.
func (r *restarted) check(t *testing.T, org string) {
	t.Helper()
	if !r.Open(org) {
		t.Fatal("no tracker")
	}
	if err := r.Resume(r.id, org); err != nil {
		t.Fatal(err)
	}
}

func tokens(side *bench) (n float64) {
	for _, e := range side.named(usage.EventTokens) {
		switch v := e.Attributes["tokens.total"].(type) {
		case int64:
			n = max(n, float64(v))
		case float64:
			n = max(n, v)
		}
	}
	return n
}

// A message that one organisation took and another did not would come again to neither.
func TestAMessageWaitsForEveryOrganisation(t *testing.T) {
	r := restart(t)
	if err := r.use(7); !errors.Is(err, usage.ErrWaiting) || !r.Known(r.id) {
		t.Errorf("before any check: %v", err)
	}
	r.check(t, "a")
	if err := r.use(7); !errors.Is(err, usage.ErrWaiting) || !r.Known(r.id) || tokens(r.a) != 5 {
		t.Errorf("before the second: %v, %v tokens", err, tokens(r.a))
	}
	r.check(t, "b")
	if err := r.use(7); err != nil || tokens(r.a) != 12 || tokens(r.b) != 12 {
		t.Errorf("%v, %v and %v tokens", err, tokens(r.a), tokens(r.b))
	}
	if err := r.Resume(r.id, "b"); err != nil {
		t.Errorf("a second time: %v", err)
	}
}

// Nobody waits for good, and the late one says that it missed something.
func TestAnOrganisationThatComesInLater(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.Proceed("b")
	if err := r.use(7); err != nil || tokens(r.a) != 12 {
		t.Errorf("%v, %v tokens", err, tokens(r.a))
	}
	r.pass(24 * time.Hour)
	r.check(t, "b")
	if err := r.use(8); err != nil || tokens(r.a) != 12 || tokens(r.b) != 8 {
		t.Errorf("%v, %v and %v tokens", err, tokens(r.a), tokens(r.b))
	}
	missed := false
	for _, e := range r.b.named(usage.EventTokens) {
		missed = missed || e.Attributes["tokens.complete"] == false
	}
	if !missed {
		t.Error("each day says that it is complete")
	}
}

// With nobody else there the tool has to try again, or its numbers would be gone.
func TestASessionOfNobodyYetIsNotUnknown(t *testing.T) {
	r := restart(t)
	r.Proceed("a", "b")
	if err := r.use(7); !errors.Is(err, usage.ErrWaiting) || !r.Known(r.id) {
		t.Errorf("%v", err)
	}
}

// The heartbeats and another clean stop leave alone what waits for a check.
func TestAnOrganisationThatWaitsTakesPartInNothing(t *testing.T) {
	r := restart(t)
	r.b.uncommit = errors.New("the queue is full")
	r.check(t, "a")
	r.check(t, "b")
	if r.use(3) == nil {
		t.Fatal("no error")
	}
	r.again(t)
	r.b.uncommit = nil
	puts := r.b.puts
	if waiting := r.Waiting(); !slices.Equal(waiting, []string{"b"}) {
		t.Fatalf("reports wait for %v", waiting)
	}
	r.check(t, "a")
	for range 3 {
		r.a.must(r.Flush())
	}
	r.a.must(r.Use(map[string]usage.Rules{"a": r.a.rules, "b": r.b.rules}))
	if r.b.puts != puts || r.Reports("claude") != true {
		t.Errorf("%d reports went out before the check", r.b.puts-puts)
	}
	if _, err := usagetest.Begin(r.Group, "claude", r.a.now); err != nil || r.b.puts != puts {
		t.Errorf("a new session: %v, %d reports", err, r.b.puts-puts)
	}
	r.again(t)
	if r.b.puts != puts {
		t.Errorf("%d reports went out at the stop", r.b.puts-puts)
	}
	r.check(t, "a")
	r.check(t, "b")
	r.a.must(r.Flush())
	r.a.must(r.use(4))
	if tokens(r.a) != 12 || tokens(r.b) != 12 {
		t.Errorf("%v and %v tokens", tokens(r.a), tokens(r.b))
	}
}

// A pause, a removal and a sign-out reach what waits. The other organisation goes on.
func TestAnOrganisationThatWaitsCanEnd(t *testing.T) {
	for name, end := range map[string]func(*restarted){
		"a pause":    func(r *restarted) { r.Pause("b") },
		"a removal":  func(r *restarted) { r.Remove("b") },
		"a sign-out": func(r *restarted) { r.a.must(r.Purge("b")) },
	} {
		t.Run(name, func(t *testing.T) {
			r := restart(t)
			r.check(t, "a")
			end(r)
			if err := r.use(7); err != nil || tokens(r.a) != 12 || tokens(r.b) != 5 {
				t.Errorf("%v, %v and %v tokens", err, tokens(r.a), tokens(r.b))
			}
			r.Open("b")
			if err := r.Resume(r.id, "b"); !errors.Is(err, usage.ErrUnknown) {
				t.Errorf("it comes back: %v", err)
			}
			if since := r.Lost()["b"]; since.IsZero() == (name == "a pause") {
				t.Errorf("a loss is noted since %v", since)
			}
			parts, links, err := r.Leave()
			if err != nil || len(parts["b"].States) != 0 || len(links) != 1 || len(links[r.id]) != 1 {
				t.Errorf("the next daemon gets %+v and %v, %v", parts["b"], links, err)
			}
		})
	}
	t.Run("the tool", func(t *testing.T) {
		r := restart(t)
		r.check(t, "a")
		r.End(r.id)
		if err := r.Resume(r.id, "b"); !errors.Is(err, usage.ErrUnknown) || r.Known(r.id) {
			t.Errorf("%v", err)
		}
		if parts, links, err := r.Leave(); err != nil || len(parts["a"].States)+len(parts["b"].States)+len(links) != 0 {
			t.Errorf("the next daemon gets %+v and %v, %v", parts, links, err)
		}
	})
}

// A pause says nothing about the sign-in, and neither does another start.
func TestAPauseIsNoCheck(t *testing.T) {
	r := restart(t)
	r.b.uncommit = errors.New("the queue is full")
	r.check(t, "b")
	r.again(t)
	r.b.uncommit = nil
	puts := r.b.puts
	held := func(what string) {
		t.Helper()
		r.a.must(r.Flush())
		r.a.must(r.b.tracker.Drain())
		if waiting := r.Waiting(); r.b.puts != puts || !slices.Contains(waiting, "b") {
			t.Errorf("%s: %d reports went out, and reports wait for %v", what, r.b.puts-puts, waiting)
		}
	}
	r.Pause("b")
	held("after a pause")
	r.again(t)
	held("after another start")
	r.Pause("b")
	held("after a pause again")
	r.Open("b")
	r.Pause("b") // It is checked now, and what waits goes out as in any pause.
	r.a.must(r.Flush())
	if waiting := r.Waiting(); r.b.puts == puts || slices.Contains(waiting, "b") {
		t.Errorf("checked: %d reports went out, and reports wait for %v", r.b.puts-puts, waiting)
	}
}

// The tool can end while its session is taken up.
func TestAnEndDuringTheCheck(t *testing.T) {
	r := restart(t)
	r.Open("b")
	ended := make(chan struct{})
	r.b.tracker.Elapsed = func() (string, time.Duration, error) {
		r.b.tracker.Elapsed = nil
		go func() { r.End(r.id); close(ended) }()
		for r.Known(r.id) {
			time.Sleep(time.Millisecond)
		}
		return "a boot", time.Hour, nil
	}
	if err := r.Resume(r.id, "b"); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("%v", err)
	}
	<-ended
	if parts, _, err := r.Leave(); err != nil || len(parts["b"].States) != 0 {
		t.Errorf("the next daemon gets %+v, %v", parts["b"], err)
	}
}

// Two can find the same session waiting. It goes on for both.
func TestTwoTakeUpTheSameSession(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.Open("b")
	second := make(chan error, 1)
	r.b.tracker.Elapsed = func() (string, time.Duration, error) {
		r.b.tracker.Elapsed = nil
		go func() { second <- r.Resume(r.id, "b") }()
		time.Sleep(50 * time.Millisecond) // It is on its way by then.
		return "a boot", time.Hour, nil
	}
	if err := errors.Join(r.Resume(r.id, "b"), <-second); err != nil {
		t.Error(err)
	}
	if err := r.use(7); err != nil || tokens(r.a) != 12 || tokens(r.b) != 12 {
		t.Errorf("%v, %v and %v tokens", err, tokens(r.a), tokens(r.b))
	}
}

// The days of a session that goes on are marked at a pause, so nothing is missing without a sign.
func TestAPauseAfterACheckIsNoLoss(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.Pause("a")
	if since := r.Lost()["a"]; !since.IsZero() {
		t.Errorf("a loss is noted since %v", since)
	}
}

// A session that is not over yet is asked about again.
func TestACheckThatFailedIsRepeated(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.Open("b")
	r.b.tracker.Elapsed = func() (string, time.Duration, error) { return "", 0, errors.New("no clock") }
	if err := r.Resume(r.id, "b"); err == nil || errors.Is(err, usage.ErrUnknown) {
		t.Errorf("%v", err)
	}
	r.b.tracker.Elapsed = func() (string, time.Duration, error) { return "another boot", 0, nil }
	if err := r.Resume(r.id, "b"); !errors.Is(err, usage.ErrOff) {
		t.Errorf("%v", err)
	}
	if err := r.use(7); err != nil || tokens(r.a) != 12 {
		t.Errorf("%v, %v tokens", err, tokens(r.a))
	}
}

// Whoever only reserved a session has no tool that could go on.
func TestAStopLeavesNoStartBehind(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.check(t, "b")
	r.End(r.id)
	if _, err := r.Reserve("claude"); err != nil {
		t.Fatal(err)
	}
	parts, links, err := r.Leave()
	if err != nil || len(links) != 0 || len(parts["a"].States) != 0 {
		t.Errorf("%+v, %v, %v", parts, links, err)
	}
	if err := r.use(7); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("a message after the stop: %v", err)
	}
}

// A session that was quiet since the sign-in was renewed has the one of before in its state.
func TestAQuietSessionGoesOnUnderARenewedSignIn(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.check(t, "b")
	r.a.must(r.use(1))
	r.a.person = &usage.Person{Issuer: "i", Subject: "ada", SignIn: "the next one"}
	r.again(t)
	r.check(t, "a")
	r.check(t, "b")
	if err := r.use(7); err != nil || tokens(r.a) != 13 || tokens(r.b) != 13 {
		t.Errorf("%v, %v and %v tokens", err, tokens(r.a), tokens(r.b))
	}
	r.a.person = &usage.Person{Issuer: "i", Subject: "bob"}
	r.again(t)
	r.Open("a")
	if err := r.Resume(r.id, "a"); !errors.Is(err, usage.ErrOff) {
		t.Errorf("for another person: %v", err)
	}
}

// The next number of a conversation shows what was missed. The last one has no next one.
func TestTheLastMessageCanBeMissed(t *testing.T) {
	r := restart(t)
	r.End(r.id)
	r.open(t)
	var err error
	if r.id, err = usagetest.Begin(r.Group, "antigravity", r.a.now); err != nil {
		t.Fatal(err)
	}
	r.a.must(r.Line(r.id, usagetest.Antigravity("x", 0, 0, 0)))
	r.pass(time.Second)
	r.a.must(r.Line(r.id, usagetest.Antigravity("x", 8, 100, 8)))
	r.again(t)
	r.check(t, "a")
	for _, e := range r.a.named(usage.EventTokens) {
		if e.Attributes["service"] == "antigravity" && e.Attributes["tokens.complete"] != false {
			t.Errorf("%v says that it is complete", e.Attributes)
		}
	}
}

// open lets both organisations take new sessions.
func (r *restarted) open(t *testing.T) {
	t.Helper()
	if !r.Open("a") || !r.Open("b") {
		t.Fatal("no tracker")
	}
}

// A tool that ended counts for nobody any more, and each organisation notes at its own check that
// something is missing.
func TestAnEndReachesWhoWaits(t *testing.T) {
	r := restart(t)
	r.check(t, "a")
	r.Proceed("b")
	r.End(r.id)
	if err := r.use(7); !errors.Is(err, usage.ErrUnknown) || r.Known(r.id) || tokens(r.a) != 5 {
		t.Errorf("%v, %v tokens", err, tokens(r.a))
	}
	r.again(t)
	r.End(r.id)
	r.Open("b")
	if err := r.Resume(r.id, "b"); !errors.Is(err, usage.ErrUnknown) {
		t.Error(err)
	}
	days := r.b.named(usage.EventTokens)
	if len(days) == 0 || days[len(days)-1].Attributes["tokens.complete"] != false || tokens(r.b) != 5 {
		t.Errorf("%+v", days)
	}
	if parts, links, err := r.Leave(); err != nil || len(parts["b"].States)+len(links) != 0 {
		t.Errorf("%+v, %v, %v", parts["b"], links, err)
	}
}
