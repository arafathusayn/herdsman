package usage_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// bench is a tracker with everything around it in memory.
type bench struct {
	t        *testing.T
	tracker  *usage.Tracker
	now      time.Time
	person   *usage.Person
	personal bool
	series   string // of the yes, when personal
	rules    usage.Rules
	failing  error                  // before anything is asked
	uncommit error                  // after it
	events   map[string]usage.Event // the newest of each id
	puts     int
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t, now: time.Date(2026, 12, 27, 23, 50, 0, 0, time.UTC), person: &usage.Person{Issuer: "i", Subject: "ada"}, rules: usage.Rules{Services: []string{"claude", "codex", "antigravity"}, Accounts: []string{"claude:org"}}, events: map[string]usage.Event{}}
	b.tracker = usage.New(b, usage.NoMemory{}, tools.All(), b.rules, func() time.Time { return b.now })
	return b
}

// use changes the rules.
func (b *bench) use(change func(*usage.Rules)) {
	change(&b.rules)
	b.tracker.Use(b.rules)
}

func (b *bench) Binding(usage.Rules, string) (by usage.Binding, err error) {
	if b.failing != nil || b.person == nil {
		return by, b.failing
	}
	if by.Person = *b.person; b.personal {
		by.Series = "yes" + b.series
	}
	return by, nil
}

func (b *bench) Deliver(rules usage.Rules, h usage.Handover) (bool, error) {
	by, err := b.Binding(rules, h.Service)
	switch {
	case err != nil:
		return false, err
	case b.person == nil:
		return false, usage.ErrNoSignIn
	case !by.Person.Same(h.Binding.Person):
		return false, nil
	}
	if b.uncommit != nil {
		return false, b.uncommit
	}
	taken := true
	for _, e := range h.Events {
		if e.Personal && by != h.Binding {
			taken = false
			continue
		}
		if !rules.Allow(e.About) {
			b.t.Errorf("queued an event about the account of another: %+v", e)
		}
		b.events[e.ID] = e
		b.puts++
	}
	return taken, nil
}

func (b *bench) begin(service string) usage.SessionKey {
	b.t.Helper()
	s, err := usagetest.Begin(b.tracker, service, b.now)
	b.must(err)
	return s
}

func (b *bench) reserve(service string) usage.SessionKey {
	b.t.Helper()
	secret, err := b.tracker.Reserve(service)
	b.must(err)
	return usage.KeyOf(secret)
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

// Of two limits at most one replaces the other, and none of two that are the same.
func TestALimitReplacesOnlyALesserOne(t *testing.T) {
	limit := func(hour int, plan any) usage.Event {
		return usage.Event{Name: usage.EventLimit, Time: time.Date(2026, 12, 29, hour, 0, 0, 0, time.UTC), Attributes: map[string]any{"plan": plan}}
	}
	inOrder := []usage.Event{limit(0, nil), limit(0, "max"), limit(0, "pro"), limit(1, nil), limit(1, "max")}
	for i, e := range inOrder {
		for j, held := range inOrder {
			if got := e.Replaces(held); got != (i > j) {
				t.Errorf("%d replaces %d: %v", i, j, got)
			}
		}
	}
	elsewhere := inOrder[0]
	elsewhere.Time = elsewhere.Time.In(time.FixedZone("", 3600))
	if elsewhere.Replaces(inOrder[0]) || inOrder[0].Replaces(elsewhere) {
		t.Error("one moment in two zones is not the same")
	}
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
	b.use(func(r *usage.Rules) { r.Services = []string{"codex"} })
	if _, err := usagetest.Begin(b.tracker, "claude", b.now); !errors.Is(err, usage.ErrOff) {
		t.Errorf("a service that is not listed: %v", err)
	}
	b.person = nil
	if _, err := usagetest.Begin(b.tracker, "codex", b.now); !errors.Is(err, usage.ErrOff) {
		t.Errorf("nobody signed in: %v", err)
	}
	b.person = &usage.Person{Subject: "ada"}
	s := b.begin("codex")
	b.use(func(r *usage.Rules) { r.Services = nil })
	if err := b.tracker.Metrics(s, nil); !errors.Is(err, usage.ErrUnknown) || b.tracker.Known(s) {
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

func (b *bench) limits() (percent []any) {
	for _, e := range b.named(usage.EventLimit) {
		percent = append(percent, e.Attributes["limit.used_percent"])
	}
	return percent
}

func (b *bench) tokens() (total int64, complete bool) {
	complete = true
	for _, e := range b.named(usage.EventTokens) {
		total += e.Attributes["tokens.total"].(int64)
		complete = complete && e.Attributes["tokens.complete"] == true
	}
	return total, complete
}

func TestAnOldRequestDoesNotLabelANewReading(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	company := b.point("x", "org", 5)
	b.must(b.tracker.Metrics(s, company))
	b.must(b.tracker.Line(s, b.line("x", 67))) // after a change to a personal account
	b.must(b.tracker.Metrics(s, company))
	b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
	b.must(b.tracker.Metrics(s, company))
	b.must(b.tracker.Line(s, b.line("x", 85)))
	b.must(b.tracker.Metrics(s, company))
	if got := b.limits(); len(got) != 0 {
		t.Errorf("a personal reading went out as the company's: %v", got)
	}
}

// A company number that arrives late, and was not seen before, says nothing about
// a reading from after it.
func TestALateNumberDoesNotLabelANewReading(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	late := b.point("x", "org", 5)
	b.now = b.now.Add(time.Second)
	b.must(b.tracker.Line(s, b.line("x", 85)))
	b.must(b.tracker.Metrics(s, late))
	if got := b.limits(); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// Nor does it bring the account back, which would hide the next change.
func TestALateNumberDoesNotBringAnAccountBack(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	late := b.point("x", "org", 5)
	b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
	b.must(b.tracker.Metrics(s, late))
	b.must(b.tracker.Line(s, b.line("x", 85)))
	b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
	if got := b.limits(); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// Two accounts at one moment say nothing, in either order.
func TestTwoAccountsAtOnceLabelNothing(t *testing.T) {
	for _, accounts := range [][2]string{{"org", "home"}, {"home", "org"}} {
		for _, together := range []bool{true, false} {
			b := newBench(t)
			s := b.begin("claude")
			point := func(account string) usagetest.Point {
				return usagetest.Point{Session: "x", Account: account, Kind: "input", Count: 1, Start: b.now.Add(-time.Second), End: b.now}
			}
			if together {
				b.must(b.tracker.Metrics(s, usagetest.Claude(point(accounts[0]), point(accounts[1]))))
			} else {
				b.must(b.tracker.Metrics(s, usagetest.Claude(point(accounts[0]))))
				b.must(b.tracker.Metrics(s, usagetest.Claude(point(accounts[1]))))
			}
			b.now = b.now.Add(time.Second)
			b.must(b.tracker.Line(s, b.line("x", 65)))
			b.must(b.tracker.Metrics(s, b.point("x", "org", 1)))
			if got := b.limits(); len(got) != 0 {
				t.Errorf("%v, together %v: %v", accounts, together, got)
			}
			b.must(b.tracker.Line(s, b.line("x", 66)))
			b.must(b.tracker.Metrics(s, b.point("x", "org", 1)))
			if got := b.limits(); len(got) != 1 {
				t.Errorf("%v, together %v: no reading after the account was clear: %v", accounts, together, got)
			}
		}
	}
}

// A reading that is still here when its account turns out to be unsure goes.
func TestAConflictDropsAReadingThatWaits(t *testing.T) {
	for _, before := range []time.Duration{0, time.Millisecond} {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 64)))
		b.must(b.tracker.Line(s, b.line("y", 30)))
		b.now = b.now.Add(time.Second)
		b.failing = errors.New("the disk is full")
		for _, session := range []string{"x", "y"} { // y a second after x
			if err := b.tracker.Metrics(s, b.point(session, "org", 1)); err == nil {
				t.Fatal("no error")
			}
		}
		b.failing = nil
		end := b.now.Add(-time.Second - before)
		b.must(b.tracker.Metrics(s, usagetest.Claude(usagetest.Point{Session: "x", Account: "home", Kind: "input", Count: 1, Start: end, End: end})))
		if got := b.limits(); len(got) != 1 || got[0] != 30.0 {
			t.Errorf("%v before: %v", before, got)
		}
	}
}

// Nobody can tell whether such a total goes on or began again. It is refused, and
// the next one that says when it began has it all.
func TestATotalWithoutItsStart(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s, start := b.begin("codex"), b.now
	for _, count := range []int64{10, 15, 20} {
		b.now = b.now.Add(time.Second)
		raw := string(usagetest.Codex(2, usagetest.Point{Kind: "total", Count: count, Start: start, End: b.now}))
		if count == 15 {
			var bad *usage.BadMessageError
			if err := b.tracker.Metrics(s, []byte(strings.Replace(raw, `"startTimeUnixNano"`, `"other"`, 1))); !errors.As(err, &bad) {
				t.Errorf("it was taken: %v", err)
			}
			continue
		}
		b.must(b.tracker.Metrics(s, []byte(raw)))
	}
	if total, complete := b.tokens(); total != 20 || !complete {
		t.Errorf("%d, %v", total, complete)
	}
}

func TestADeltaAgainWithoutItsStart(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	raw := b.point("x", "home", 5)
	b.must(b.tracker.Metrics(s, raw))
	b.must(b.tracker.Metrics(s, []byte(strings.Replace(string(raw), `"startTimeUnixNano"`, `"other"`, 1))))
	if got := b.named(usage.EventTokens); len(got) != 1 || got[0].Attributes["tokens.total"] != int64(5) {
		t.Errorf("%+v", got)
	}
}

// More conversations than can be remembered: the day says that something is missing.
func TestTooManyConversations(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("antigravity")
	line := func(id string, output int64) []byte {
		return fmt.Appendf(nil, `{"session_id":%q,"context_window":{"total_output_tokens":%d,"current_usage":{"input_tokens":1,"output_tokens":%d}}}`, id, output, output)
	}
	for i := range 256 {
		b.must(b.tracker.Line(s, line(fmt.Sprint(i), 0)))
	}
	b.must(b.tracker.Line(s, line("0", 5)))
	if total, complete := b.tokens(); total != 6 || !complete {
		t.Fatal(total, complete)
	}
	b.must(b.tracker.Line(s, line("one more", 5)))
	if total, complete := b.tokens(); total != 6 || complete {
		t.Error(total, complete)
	}
}

func TestANumberOfTheSameMomentDoesNotLabel(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	raw := b.point("x", "org", 1)
	b.must(b.tracker.Line(s, b.line("x", 72)))
	b.must(b.tracker.Metrics(s, raw))
	if got := b.limits(); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

// A session has room for so many limits that wait. One more is lost, and that is noted. The
// same ones again need no room.
func TestTooManyLimitsOfASession(t *testing.T) {
	b := newBench(t)
	b.rules.Endpoints = []string{"https://a.example"}
	memory := usage.InRAM()
	b.tracker = usage.New(b, memory, tools.All(), b.rules, func() time.Time { return b.now })
	s := b.begin("claude")
	b.uncommit = errors.New("full")
	read := func(conversation string, percent float64) {
		_ = b.tracker.Line(s, b.line(conversation, percent))
		_ = b.tracker.Metrics(s, b.point(conversation, "org", 1))
	}
	wait := func(want int, lost bool) {
		t.Helper()
		since, err := b.tracker.Lost()
		b.must(err)
		waiting, _, err := memory.Pending(0, 1000)
		b.must(err)
		if len(waiting) != want || since.IsZero() == lost {
			t.Errorf("%d wait, want %d; a loss since %v", len(waiting), want, since)
		}
	}
	for i := range 256 {
		read(fmt.Sprint(i%64), float64(1+i/64))
	}
	wait(256, false)
	read("63", 4)
	wait(256, false)
	read("63", 5)
	wait(256, true)
}

func TestAnAccountThatCannotBeRememberedLabelsNothing(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	for i := range 256 {
		b.must(b.tracker.Metrics(s, b.point(fmt.Sprint(i), "home", 1)))
	}
	b.must(b.tracker.Metrics(s, b.point("x", "home", 1)))
	b.must(b.tracker.Line(s, b.line("x", 18)))
	b.must(b.tracker.Metrics(s, b.point("x", "org", 1)))
	if got := b.limits(); len(got) != 0 {
		t.Errorf("%v", got)
	}
}

func TestAReadingSurvivesAFailedWrite(t *testing.T) {
	for _, asked := range []bool{false, true} {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 28)))
		company, full := b.point("x", "org", 5), errors.New("the disk is full")
		if b.failing = full; asked {
			b.failing, b.uncommit = nil, full
		}
		if err := b.tracker.Metrics(s, company); !errors.Is(err, full) {
			t.Fatal(err)
		}
		b.failing, b.uncommit = nil, nil
		b.must(b.tracker.Metrics(s, company))
		if got := b.limits(); len(got) != 1 || got[0] != 28.0 {
			t.Errorf("asked %v: %v", asked, got)
		}
	}
}

func TestTokensAfterAFailedWrite(t *testing.T) {
	full := errors.New("the disk is full")
	t.Run("the person tracks their own use", func(t *testing.T) {
		b := newBench(t)
		b.personal = true
		s := b.begin("claude")
		first := b.point("x", "home", 5)
		b.uncommit = full
		if err := b.tracker.Metrics(s, first); !errors.Is(err, full) {
			t.Fatal(err)
		}
		b.uncommit = nil
		b.must(b.tracker.Metrics(s, first)) // The tool sends it again.
		if total, complete := b.tokens(); total != 5 || !complete {
			t.Errorf("%d, %v", total, complete)
		}
	})
	t.Run("nobody knows whether they do", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		before := b.point("x", "home", 41)
		b.failing = full
		if err := b.tracker.Metrics(s, before); !errors.Is(err, full) {
			t.Fatal(err)
		}
		b.failing, b.personal = nil, true
		b.must(b.tracker.Metrics(s, before))
		b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
		if total, complete := b.tokens(); total != 5 || complete {
			t.Errorf("%d, %v", total, complete)
		}
	})
}

// A loss belongs to its own day, also when nothing else comes on that day.
func TestALossIsOnItsOwnDay(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
	lost := b.point("x", "home", 11)
	b.failing = errors.New("the disk is full")
	if err := b.tracker.Metrics(s, lost); err == nil {
		t.Fatal("no error")
	}
	b.failing = nil
	b.must(b.tracker.Metrics(s, lost)) // The tool sends it again.
	if got := b.named(usage.EventTokens); len(got) != 1 || got[0].Attributes["tokens.complete"] != false {
		t.Errorf("after the last message of the day: %+v", got)
	}
	b.now = b.now.Add(20 * time.Minute)
	b.must(b.tracker.Metrics(s, b.point("x", "home", 8)))
	got := b.named(usage.EventTokens)
	if len(got) != 2 || got[0].Attributes["tokens.complete"] != false || got[0].Attributes["tokens.total"] != int64(5) || got[1].Attributes["tokens.complete"] != true {
		t.Errorf("%+v", got)
	}
}

// What was lost before the person switched it off is no part of what comes after.
func TestTheSwitchForgetsALoss(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	b.failing = errors.New("the disk is full")
	if err := b.tracker.Metrics(s, b.point("x", "home", 11)); err == nil {
		t.Fatal("no error")
	}
	b.failing = nil
	for _, on := range []bool{false, true} {
		b.personal = on
		b.now = b.now.Add(time.Second)
		b.must(b.tracker.Metrics(s, b.point("x", "home", 8)))
	}
	got := b.named(usage.EventTokens)
	if len(got) != 1 || got[0].Attributes["tokens.complete"] != true || got[0].Attributes["tokens.total"] != int64(8) {
		t.Errorf("%+v", got)
	}
}

func TestALateDeltaDoesNotReplaceItsDay(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	late := b.point("x", "home", 3)
	b.must(b.tracker.Metrics(s, b.point("x", "home", 50)))
	b.now = b.now.Add(73 * time.Hour)
	b.must(b.tracker.Metrics(s, b.point("x", "home", 8)))
	b.must(b.tracker.Metrics(s, late))
	got := b.named(usage.EventTokens)
	if len(got) != 2 || got[0].Attributes["tokens.total"] != int64(53) {
		t.Errorf("%+v", got)
	}
}

func TestDeltasInAnotherOrder(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	first, second := b.point("x", "home", 5), b.point("x", "home", 7)
	for _, raw := range [][]byte{second, first, first, second} {
		b.must(b.tracker.Metrics(s, raw))
	}
	if total, complete := b.tokens(); total != 12 || !complete {
		t.Errorf("%d, %v", total, complete)
	}
}

// What is older than everything that is remembered can have been counted.
func TestADeltaThatIsTooOldIsMissed(t *testing.T) {
	b := newBench(t)
	b.personal = true
	b.now = b.now.Add(20 * time.Minute) // one day for all of them
	s := b.begin("claude")
	late := b.point("x", "home", 1000)
	b.must(b.tracker.Metrics(s, b.point("x", "home", 1)))
	points := make([]usagetest.Point, 5000)
	for i := range points {
		end := b.now.Add(time.Duration(i+1) * time.Millisecond)
		points[i] = usagetest.Point{Session: "x", Account: "home", Kind: "input", Count: 1, Start: end.Add(-time.Millisecond), End: end}
	}
	b.now = b.now.Add(5 * time.Second)
	b.must(b.tracker.Metrics(s, usagetest.Claude(points...)))
	b.must(b.tracker.Metrics(s, late))
	b.must(b.tracker.Metrics(s, b.point("x", "home", 1)))
	if total, complete := b.tokens(); total != 5002 || complete {
		t.Errorf("%d, %v", total, complete)
	}
}

// slowTool stops in the middle of a metrics request until it is released.
type slowTool struct {
	usage.Tool
	inside, release chan struct{}
}

func (s slowTool) Metrics(raw []byte, now time.Time) (usage.Report, error) {
	close(s.inside)
	<-s.release
	return s.Tool.Metrics(raw, now)
}

func newSlowTool() slowTool {
	return slowTool{tools.All()["claude"], make(chan struct{}), make(chan struct{})}
}

// A message has the accounts and the addresses of one moment. A change waits for
// it, or the numbers of an account could reach the address of its next owner.
func TestAChangeWaitsForTheMessageThatIsUnderWay(t *testing.T) {
	b := newBench(t)
	b.rules.Endpoints = []string{"https://a.example"}
	slow, reached := newSlowTool(), []string{}
	tracker := usage.New(delivery{b, func(rules usage.Rules, h usage.Handover) (bool, error) {
		for _, e := range h.Events {
			if e.Name == usage.EventLimit {
				reached = append(reached, rules.Endpoints...)
			}
		}
		return b.Deliver(rules, h)
	}}, usage.NoMemory{}, map[string]usage.Tool{"claude": slow}, b.rules, func() time.Time { return b.now })
	s, err := usagetest.Begin(tracker, "claude", b.now)
	b.must(err)
	b.must(tracker.Line(s, b.line("x", 10)))
	raw := b.point("x", "org", 5)
	sent, changed := make(chan error, 1), make(chan struct{})
	go func() { sent <- tracker.Metrics(s, raw) }()
	<-slow.inside
	go func() {
		tracker.Use(usage.Rules{Services: b.rules.Services, Others: []string{"claude:org"}, Endpoints: []string{"https://b.example"}})
		close(changed)
	}()
	select {
	case <-changed:
		t.Error("changed while a message was under way")
	case <-time.After(50 * time.Millisecond):
	}
	close(slow.release)
	b.must(<-sent)
	<-changed
	if !slices.Equal(reached, []string{"https://a.example"}) {
		t.Errorf("the reading went to %v", reached)
	}
}

// Two organisations that list the same account both lose it.
func TestAnAccountOfTwoOrganisationsIsNobodys(t *testing.T) {
	b := newBench(t)
	b.personal = true
	b.use(func(r *usage.Rules) { r.Others = []string{"claude:org"} })
	s := b.begin("claude")
	b.must(b.tracker.Line(s, b.line("x", 10)))
	b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
	if len(b.limits()) != 0 || len(b.named(usage.EventTokens)) != 0 {
		t.Errorf("%+v", b.events)
	}
}

// What could not be stored is tried again only for who owns the account then.
func TestAFailedWriteIsForThePresentOwner(t *testing.T) {
	full := errors.New("the disk is full")
	t.Run("a limit", func(t *testing.T) {
		b := newBench(t)
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 28)))
		b.uncommit = full
		if err := b.tracker.Metrics(s, b.point("x", "org", 5)); !errors.Is(err, full) {
			t.Fatal(err)
		}
		b.uncommit = nil
		b.use(func(r *usage.Rules) { r.Accounts, r.Others = nil, []string{"claude:org"} })
		b.must(b.tracker.Metrics(s, b.point("x", "org", 5)))
		if got := b.limits(); len(got) != 0 {
			t.Errorf("%v", got)
		}
	})
	t.Run("personal use", func(t *testing.T) {
		b := newBench(t)
		b.personal = true
		s := b.begin("claude")
		b.must(b.tracker.Metrics(s, b.point("x", "home", 5)))
		b.uncommit = full
		if err := b.tracker.Metrics(s, b.point("y", "theirs", 100)); !errors.Is(err, full) {
			t.Fatal(err)
		}
		b.uncommit = nil
		b.use(func(r *usage.Rules) { r.Others = []string{"claude:theirs"} })
		b.must(b.tracker.Metrics(s, b.point("y", "theirs", 100)))
		b.must(b.tracker.Metrics(s, b.point("x", "home", 7)))
		if total, complete := b.tokens(); total != 12 || complete {
			t.Errorf("%d, %v", total, complete)
		}
	})
}

// An account that was a company's in a session is not the person's own in it,
// whatever the settings become.
func TestACompanysAccountDoesNotBecomePersonal(t *testing.T) {
	for name, listed := range map[string]func(*usage.Rules){
		"of another": func(r *usage.Rules) { r.Others = []string{"claude:x"} },
		"its own":    func(r *usage.Rules) { r.Accounts = []string{"claude:x"} },
	} {
		for _, before := range []bool{true, false} {
			b := newBench(t)
			b.personal = true
			if before {
				b.use(listed)
			}
			s := b.begin("claude")
			b.use(listed)
			b.use(func(r *usage.Rules) { r.Accounts, r.Others = nil, nil })
			b.must(b.tracker.Metrics(s, b.point("x", "x", 5)))
			if got := b.named(usage.EventTokens); len(got) != 0 {
				t.Errorf("%s, before the session %v: %+v", name, before, got)
			}
			b.must(b.tracker.Metrics(b.begin("claude"), b.point("x", "x", 5)))
			if total, _ := b.tokens(); total != 5 {
				t.Errorf("%s: a session after it counted %d", name, total)
			}
		}
	}
}

// The numbers are one recorded turn of five calls and the turn after it. The
// tool's own report said 44495 together.
func TestAntigravityCountsEachCallOnce(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("antigravity")
	send := func(session string, total, in, out int64) {
		t.Helper()
		b.must(b.tracker.Line(s, usagetest.Antigravity(session, total, in, out)))
	}
	send("", 0, 0, 0)
	send("a", 0, 0, 0)
	output := int64(0)
	for _, call := range [][2]int64{{17282, 144}, {2407, 61}, {2145, 61}, {2145, 61}, {2144, 36}, {17996, 13}} {
		output += call[1]
		send("a", output, call[0], call[1])
		send("a", output, call[0], call[1])
	}
	send("a", output-13, 2144, 36) // late
	if total, complete := b.tokens(); total != 44495 || !complete {
		t.Fatalf("%d, %v", total, complete)
	}
	send("new", 0, 0, 0)
	send("new", 50, 300, 20) // The call before it was not seen.
	if total, complete := b.tokens(); total != 44495+320 || complete {
		t.Errorf("a missed call: %d, %v", total, complete)
	}
}

// What was missed before the start is confirmed is missing in the first report.
func TestAMissBeforeTheConfirmationIsInTheFirstReport(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.reserve("antigravity")
	b.must(b.tracker.Line(s, usagetest.Antigravity("x", 0, 0, 0)))
	b.must(b.tracker.Line(s, usagetest.Antigravity("x", 8, 100, 8)))
	b.failing = errors.New("broken")
	if err := b.tracker.Line(s, usagetest.Antigravity("x", 16, 100, 8)); !errors.Is(err, b.failing) {
		t.Fatal(err)
	}
	b.failing = nil
	b.must(b.tracker.Confirm(s, b.now))
	if total, complete := b.tokens(); total != 108 || complete {
		t.Errorf("%d, %v", total, complete)
	}
}

// The first message of a conversation can be about an old call, or about one that is
// new and whose messages before it did not arrive.
func TestAConversationThatDoesNotBeginAtNothingIsNotComplete(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("antigravity") // ten minutes before midnight
	send := func(session string, total, in, out int64) {
		t.Helper()
		b.must(b.tracker.Line(s, usagetest.Antigravity(session, total, in, out)))
	}
	send("a", 0, 0, 0)
	send("a", 5, 10, 5)
	if total, complete := b.tokens(); total != 15 || !complete {
		t.Fatalf("%d, %v", total, complete)
	}
	b.now = b.now.Add(time.Hour)
	send("resumed", 23, 17254, 23)
	if total, complete := b.tokens(); total != 15 || complete {
		t.Errorf("an old call counts, or the day before is complete: %d, %v", total, complete)
	}
	send("resumed", 46, 100, 23)
	got := b.named(usage.EventTokens)
	if total, _ := b.tokens(); total != 15+123 || len(got) != 2 || got[0].Attributes["tokens.complete"] != false || got[1].Attributes["tokens.complete"] != false {
		t.Errorf("%d, %+v", total, got)
	}
}

// Between Reserve and Confirm nothing goes out, and only the sign-in of Reserve can
// confirm.
func TestASessionCountsOnlyWhenItIsConfirmed(t *testing.T) {
	line := func(b *bench, s usage.SessionKey, total int64) {
		b.t.Helper()
		b.must(b.tracker.Line(s, usagetest.Antigravity("a", total, 10, min(total, 5))))
	}
	for name, change := range map[string]func(*bench){
		"another person":  func(b *bench) { b.person = &usage.Person{Issuer: "i", Subject: "bob"} },
		"another sign-in": func(b *bench) { b.person = &usage.Person{Issuer: "i", Subject: "ada", SignIn: "2"} },
		"nobody":          func(b *bench) { b.person = nil },
		"another setting": func(b *bench) { b.use(func(r *usage.Rules) { r.Services = nil }) },
		"a failure":       func(b *bench) { b.uncommit = errors.New("full") },
	} {
		b := newBench(t)
		b.personal = true
		s := b.reserve("antigravity")
		if b.tracker.Heard(s) {
			t.Error("it was heard")
		}
		line(b, s, 0)
		line(b, s, 5)
		if !b.tracker.Heard(s) || b.puts != 0 {
			t.Errorf("%s: %d events before it is confirmed", name, b.puts)
		}
		change(b)
		if err := b.tracker.Confirm(s, b.now); err == nil || b.puts != 0 || b.tracker.Known(s) {
			t.Errorf("%s: %v, %d", name, err, b.puts)
		}
	}
	b := newBench(t)
	b.personal = true
	s := b.reserve("antigravity")
	line(b, s, 0)
	line(b, s, 5)
	b.must(b.tracker.Confirm(s, b.now))
	if total, complete := b.tokens(); total != 15 || !complete || len(b.named(usage.EventActive)) != 1 {
		t.Errorf("%d, %v", total, complete)
	}
	// The same person signs in again while it runs: it goes on.
	b.person = &usage.Person{Issuer: "i", Subject: "ada", SignIn: "2"}
	line(b, s, 10)
	if total, _ := b.tokens(); total != 30 {
		t.Error(total)
	}
}

func TestCloseWaitsForWhatIsOnItsWay(t *testing.T) {
	b := newBench(t)
	b.personal = true
	inside, release := make(chan struct{}), make(chan struct{})
	slow := delivery{b, func(rules usage.Rules, h usage.Handover) (bool, error) {
		if len(b.events) > 0 {
			close(inside)
			<-release
		}
		return b.Deliver(rules, h)
	}}
	tracker := usage.New(slow, usage.NoMemory{}, tools.All(), b.rules, func() time.Time { return b.now })
	s, err := usagetest.Begin(tracker, "claude", b.now)
	b.must(err)
	raw := b.point("x", "home", 43)
	sent, closed := make(chan error, 1), make(chan struct{})
	go func() { sent <- tracker.Metrics(s, raw) }()
	<-inside
	go func() { tracker.Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("closed while a write was under way")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	b.must(<-sent)
	<-closed
	if err := tracker.Metrics(s, raw); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("after the close: %v", err)
	}
	if _, err := usagetest.Begin(tracker, "claude", b.now); !errors.Is(err, usage.ErrOff) {
		t.Errorf("a session after the close: %v", err)
	}
}

// delivery is an outbox with another Deliver.
type delivery struct {
	usage.Outbox
	deliver func(usage.Rules, usage.Handover) (bool, error)
}

func (d delivery) Deliver(rules usage.Rules, h usage.Handover) (bool, error) {
	return d.deliver(rules, h)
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

// A day that has to go takes no other day with it.
func TestAnotherOwnerCostsOnlyTheDaysOfTheAccount(t *testing.T) {
	b := newBench(t)
	b.personal = true
	b.now = time.Date(2026, 12, 28, 23, 59, 0, 0, time.UTC)
	s := b.begin("claude")
	b.must(b.tracker.Metrics(s, b.point("x", "theirs", 5)))
	b.now = b.now.Add(time.Hour)
	b.uncommit = errors.New("the disk is full")
	seven := b.point("y", "home", 7)
	if b.tracker.Metrics(s, seven) == nil {
		t.Fatal("it was queued")
	}
	b.uncommit = nil
	b.events = map[string]usage.Event{}
	b.use(func(r *usage.Rules) { r.Others = []string{"claude:theirs"} })
	b.must(b.tracker.Metrics(s, seven))
	b.must(b.tracker.Metrics(s, b.point("y", "home", 2)))
	if total, complete := b.tokens(); total != 9 || !complete {
		t.Errorf("%d, %v", total, complete)
	}
}

// Off and on again starts at zero and with another id, also when no message came
// in between.
func TestANewYesStartsNewTotals(t *testing.T) {
	b := newBench(t)
	s := b.begin("claude")
	b.personal = true
	b.must(b.tracker.Metrics(s, b.point("x", "home", 7)))
	b.series = "again"
	b.must(b.tracker.Metrics(s, b.point("x", "home", 2)))
	got := b.named(usage.EventTokens)
	if len(got) != 2 || got[0].Attributes["tokens.total"] != int64(7) || got[1].Attributes["tokens.total"] != int64(2) {
		t.Errorf("%+v", got)
	}
}

// The outbox decides by these where an event may go.
func TestEventsSayWhoseUseTheyAreAbout(t *testing.T) {
	b := newBench(t)
	b.personal = true
	s := b.begin("claude")
	b.must(b.tracker.Metrics(s, b.point("x", "home", 7)))
	b.must(b.tracker.Line(s, b.line("y", 40)))
	b.must(b.tracker.Metrics(s, b.point("y", "org", 1)))
	for name, want := range map[string]usage.Event{usage.EventActive: {}, usage.EventLimit: {Service: "claude"}, usage.EventTokens: {Service: "claude", Personal: true}} {
		if got := b.named(name); len(got) != 1 || got[0].Service != want.Service || got[0].Personal != want.Personal {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
