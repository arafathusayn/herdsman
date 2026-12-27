package usage_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/subusage"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// bench is a tracker with everything around it in memory.
type bench struct {
	t        *testing.T
	tracker  *usage.Tracker
	now      time.Time
	person   *usage.Person
	personal bool
	services []string
	failing  error
	events   map[string]usage.Event // the newest of each id
	puts     int
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, now: time.Date(2026, 12, 27, 23, 50, 0, 0, time.UTC), person: &usage.Person{Issuer: "i", Subject: "ada"}, services: []string{"claude", "codex", "antigravity"}, events: map[string]usage.Event{}}
	b.tracker = usage.New(b, subusage.Tools, b, func() time.Time { return b.now })
	return b
}

func (b *bench) Reports(service string) bool          { return slices.Contains(b.services, service) }
func (b *bench) Company(service, account string) bool { return service+":"+account == "claude:org" }

func (b *bench) Deliver(_ string, build func(usage.Person, bool) []usage.Event) error {
	if b.failing != nil || b.person == nil {
		return b.failing
	}
	for _, e := range build(*b.person, b.personal) {
		b.events[e.ID] = e
		b.puts++
	}
	return nil
}

func (b *bench) begin(service string) string {
	b.t.Helper()
	secret, err := b.tracker.Begin(service)
	if err != nil {
		b.t.Fatal(err)
	}
	return secret
}

func (b *bench) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) named(name string) (out []usage.Event) {
	for _, e := range b.events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(x, y usage.Event) int { return x.Time.Compare(y.Time) })
	return out
}

func (b *bench) point(session, account string, count int64) []byte {
	b.now = b.now.Add(time.Second)
	return usagetest.Claude(usagetest.Point{Session: session, Account: account, Kind: "input", Count: count, Start: b.now.Add(-time.Second), End: b.now})
}

func (b *bench) line(session string, percent float64) []byte {
	return usagetest.ClaudeLine(session, percent, time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC))
}

func TestActiveOncePerPersonAndDay(t *testing.T) {
	b := newBench(t)
	b.begin("claude")
	b.begin("codex")
	if got := b.named(usage.EventActive); len(got) != 1 {
		t.Fatalf("%d events on one day", len(got))
	}
	b.now = b.now.Add(time.Hour)
	b.begin("claude")
	b.person = &usage.Person{Issuer: "i", Subject: "bob"}
	b.begin("claude")
	if got := b.named(usage.EventActive); len(got) != 3 {
		t.Errorf("%d events for two days and another person", len(got))
	}
}

func TestNothingIsTrackedUnasked(t *testing.T) {
	b := newBench(t)
	b.services = []string{"codex"}
	if _, err := b.tracker.Begin("claude"); !errors.Is(err, usage.ErrOff) {
		t.Errorf("a service that is not listed: %v", err)
	}
	b.person = nil
	if _, err := b.tracker.Begin("codex"); !errors.Is(err, usage.ErrOff) {
		t.Errorf("nobody signed in: %v", err)
	}
	b.person = &usage.Person{Subject: "ada"}
	secret := b.begin("codex")
	b.services = nil
	if err := b.tracker.Metrics(secret, nil); !errors.Is(err, usage.ErrUnknown) || b.tracker.Known(secret) {
		t.Errorf("a service that was taken off the list: %v", err)
	}
}

// A reading belongs to the account that metrics name after it, and to no other.
func TestAReadingWaitsForItsAccount(t *testing.T) {
	limits := func(b *bench) int { return len(b.named(usage.EventLimit)) }
	t.Run("company", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 10)))
		b.must(b.tracker.Line(s, b.line("x", 12)))
		if limits(b) != 0 {
			t.Fatal("sent before the account was known")
		}
		b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
		got := b.named(usage.EventLimit)
		if len(got) != 1 || got[0].Attributes["limit.used_percent"] != 12.0 || got[0].Attributes["account.kind"] != "company" || got[0].Attributes["limit.window_seconds"] != int64(18000) {
			t.Fatalf("%+v", got)
		}
		if n := len(b.named(usage.EventTokens)); n != 0 {
			t.Errorf("%d token events of a company account", n)
		}
	})
	t.Run("another session's account", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 10)))
		b.must(b.tracker.Metrics(s, b.point("y", "org", 5)))
		if limits(b) != 0 {
			t.Error("sent")
		}
	})
	t.Run("personal", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 10)))
		b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
		b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
		if limits(b) != 0 {
			t.Error("a personal reading was sent as the company's")
		}
	})
	t.Run("the account changed", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
		b.must(b.tracker.Line(s, b.line("x", 10)))
		b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
		if limits(b) != 0 {
			t.Fatal("a reading from around the change was sent")
		}
		b.must(b.tracker.Line(s, b.line("x", 11)))
		b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
		if limits(b) != 1 {
			t.Error("the new account does not count from then on")
		}
	})
	t.Run("too late", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 10)))
		b.now = b.now.Add(11 * time.Minute)
		b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
		if limits(b) != 0 {
			t.Error("sent after more than ten minutes")
		}
	})
}

func TestPersonalTokensAreADaysTotal(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	b.must(b.tracker.Metrics(s, b.point("x", "home", 1000))) // before the switch
	b.personal = true
	b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
	again := b.point("x", "home", 7)
	b.must(b.tracker.Metrics(s, again))
	b.must(b.tracker.Metrics(s, again))
	b.must(b.tracker.Metrics(s, b.point("x", "org", 100)))
	b.must(b.tracker.Metrics(s, b.point("x", "", 100)))
	b.now = b.now.Add(20 * time.Minute) // the next day
	b.must(b.tracker.Metrics(s, b.point("x", "home", 3)))
	got := b.named(usage.EventTokens)
	if len(got) != 2 || got[0].Attributes["tokens.total"] != int64(12) || got[0].Attributes["day"] != "2026-12-27" || got[1].Attributes["tokens.input"] != int64(3) {
		t.Fatalf("%+v", got)
	}
	if got[0].Attributes["account.kind"] != "personal" || got[0].Attributes["tokens.complete"] != true {
		t.Errorf("%+v", got[0].Attributes)
	}
}

func TestTheSwitchDoesNotReplaceWhatWasReported(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	for _, use := range []struct {
		personal bool
		count    int64
	}{{true, 100}, {false, 1000}, {true, 5}} {
		b.personal = use.personal
		b.must(b.tracker.Metrics(s, b.point("x", "home", use.count)))
	}
	total := int64(0)
	for _, e := range b.named(usage.EventTokens) {
		total += e.Attributes["tokens.total"].(int64)
	}
	if total != 105 {
		t.Errorf("reported %d", total)
	}
}

func TestARunningTotalCountsWhatItGrew(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("codex")
	start := b.now
	send := func(start time.Time, count int64) {
		b.now = b.now.Add(time.Second)
		b.must(b.tracker.Metrics(s, usagetest.Codex(2, usagetest.Point{Kind: "total", Count: count, Start: start, End: b.now})))
	}
	send(start, 10)
	send(start, 25)
	send(b.now, 4) // the counter began again
	if got := b.named(usage.EventTokens); len(got) != 1 || got[0].Attributes["tokens.total"] != int64(29) {
		t.Errorf("%+v", got)
	}
}

func TestWhatCouldNotBeStoredIsNotLost(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	first := b.point("x", "home", 5)
	b.failing = errors.New("the disk is full")
	if err := b.tracker.Metrics(s, first); !errors.Is(err, b.failing) {
		t.Fatal(err)
	}
	b.failing = nil
	b.must(b.tracker.Metrics(s, first)) // the tool sends it again
	if got := b.named(usage.EventTokens); len(got) != 1 || got[0].Attributes["tokens.total"] != int64(5) {
		t.Errorf("%+v", got)
	}
}

func TestAnotherPersonGetsNothingOfASession(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	b.person = &usage.Person{Issuer: "i", Subject: "bob"}
	b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
	if len(b.named(usage.EventTokens)) != 0 || b.tracker.Known(s) {
		t.Error("the session went on under another name")
	}
}

func TestABadMessageChangesNothing(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	puts := b.puts
	for _, err := range []error{b.tracker.Metrics(s, []byte("{")), b.tracker.Line(s, []byte("[]"))} {
		if _, bad := errors.AsType[*usage.BadMessageError](err); !bad {
			t.Errorf("%v", err)
		}
	}
	if b.puts != puts {
		t.Error("something was stored")
	}
	b.tracker.End(s)
	if err := b.tracker.Line(s, b.line("x", 1)); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("after the end: %v", err)
	}
}
