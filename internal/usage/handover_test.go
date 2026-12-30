package usage_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// step is a call on the way to the outbox.
type step struct {
	name     string
	handover usage.Handover
}

// keeper is a bench whose tracker has a memory.
type keeper struct {
	*bench
	steps   []step
	session usage.SessionKey // of the last step of the memory
	noSave  error
	noClear error
	saved   func() // is called once, between the memory and the outbox
}

func newKeeper(t *testing.T) *keeper {
	k := &keeper{bench: newBench(t)}
	k.personal = true
	k.tracker = usage.New(delivery{k.bench, func(rules usage.Rules, h usage.Handover) (bool, error) {
		k.steps = append(k.steps, step{"deliver", h})
		return k.bench.Deliver(rules, h)
	}}, k, tools.All(), k.rules, func() time.Time { return k.now })
	return k
}

func (k *keeper) Save(id usage.SessionKey, h usage.Handover) error {
	if k.noSave != nil {
		return k.noSave
	}
	k.steps, k.session = append(k.steps, step{"save", h}), id
	if then := k.saved; then != nil {
		k.saved = nil
		then()
	}
	return nil
}

func (k *keeper) Clear(id usage.SessionKey, h usage.Handover) error {
	if k.noClear != nil {
		return k.noClear
	}
	k.steps, k.session = append(k.steps, step{"clear", h}), id
	return nil
}

// took returns the names of the steps since the last call. Each clear has to be of what
// was saved last.
func (k *keeper) took() (names []string) {
	k.t.Helper()
	var kept usage.Handover
	for _, s := range k.steps {
		if s.name == "save" {
			kept = s.handover
		} else if !reflect.DeepEqual(s.handover, kept) {
			k.t.Errorf("%s: %+v, but %+v was kept", s.name, s.handover, kept)
		}
		names = append(names, s.name)
	}
	k.steps = nil
	return names
}

// both is a message about a company's account and about the person's own. The limits of
// the first one have to be there already.
func (k *keeper) both(count int64) []byte {
	k.now = k.now.Add(time.Second)
	at := usagetest.Point{Session: "x", Account: "org", Kind: "input", Count: 1, Start: k.now.Add(-time.Second), End: k.now}
	own := at
	own.Session, own.Account, own.Count = "mine", "home", count
	return usagetest.Claude(at, own)
}

func TestWhatGoesOutWasKeptBefore(t *testing.T) {
	k := newKeeper(t)
	way := []string{"save", "deliver", "clear"}
	s := k.begin("claude")
	if got := k.took(); !slices.Equal(got, way) || k.session != s {
		t.Errorf("the activity: %v", got)
	}
	k.must(k.tracker.Line(s, k.line("x", 10)))
	if got := k.took(); got != nil {
		t.Errorf("nothing to report: %v", got)
	}
	k.must(k.tracker.Metrics(s, k.both(7)))
	if got := k.took(); !slices.Equal(got, way) || k.session != s {
		t.Errorf("a message: %v", got)
	}
	if len(k.named(usage.EventLimit)) != 1 || len(k.named(usage.EventTokens)) != 1 {
		t.Errorf("%v", k.events)
	}
}

func TestNothingGoesOutThatIsNotKept(t *testing.T) {
	k := newKeeper(t)
	s := k.begin("claude")
	k.must(k.tracker.Line(s, k.line("x", 10)))
	puts, message := k.puts, k.both(7)
	k.noSave = errors.New("the disk is full")
	for range 2 { // The tool sends it again.
		if err := k.tracker.Metrics(s, message); !errors.Is(err, k.noSave) || k.puts != puts {
			t.Errorf("%v, %d events", err, k.puts-puts)
		}
	}
	if err := k.tracker.Metrics(s, k.both(3)); !errors.Is(err, k.noSave) || k.puts != puts {
		t.Errorf("%v, %d events", err, k.puts-puts)
	}
	// The same message brings everything once there is room, and counts once.
	k.noSave = nil
	k.must(k.tracker.Metrics(s, message))
	if total, complete := k.tokens(); total != 10 || !complete || len(k.named(usage.EventLimit)) != 1 {
		t.Errorf("%d, %v, %d limits", total, complete, len(k.named(usage.EventLimit)))
	}

	k = newKeeper(t)
	k.noSave = errors.New("the disk is full")
	s = k.reserve("claude")
	if err := k.tracker.Confirm(s, k.now); !errors.Is(err, k.noSave) || k.puts != 0 || k.tracker.Known(s) {
		t.Errorf("a start: %v, %d events", err, k.puts)
	}
}

// What was made under a binding goes out under no other one. The limits of a company do
// not need a yes, so they go out for the same person.
func TestAChangeBetweenTheMemoryAndTheOutbox(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*keeper)
		goesOn bool
	}{
		"nobody":         {func(k *keeper) { k.person = nil }, false},
		"another person": {func(k *keeper) { k.person = &usage.Person{Issuer: "i", Subject: "bob"} }, false},
		"the same person again": {func(k *keeper) {
			k.person = &usage.Person{Issuer: "i", Subject: "ada", SignIn: "2"}
			k.personal = false
		}, true},
		"the yes taken back": {func(k *keeper) { k.personal = false }, true},
		"another yes":        {func(k *keeper) { k.series = "2" }, true},
	} {
		t.Run(name, func(t *testing.T) {
			k := newKeeper(t)
			s := k.begin("claude")
			k.must(k.tracker.Line(s, k.line("x", 10)))
			k.took()
			k.saved = func() { c.change(k) }
			k.must(k.tracker.Metrics(s, k.both(7)))
			want, limits := []string{"save", "deliver", "clear"}, 0
			if c.goesOn {
				want, limits = append(want, want...), 1
			}
			if got := k.took(); !slices.Equal(got, want) {
				t.Errorf("%v", got)
			}
			if k.tracker.Known(s) != c.goesOn || len(k.named(usage.EventLimit)) != limits || len(k.named(usage.EventTokens)) != 0 {
				t.Errorf("known: %v, events: %v", k.tracker.Known(s), k.events)
			}
			if !c.goesOn {
				return
			}
			k.personal = true
			k.must(k.tracker.Metrics(s, k.both(2)))
			if total, complete := k.tokens(); total != 2 || !complete {
				t.Errorf("%d under the next yes, %v", total, complete)
			}
		})
	}
}

// The day of a start is the person's, whatever they say about their own use meanwhile.
func TestAYesDuringAStartDoesNotEndIt(t *testing.T) {
	k := newKeeper(t)
	k.personal = false
	k.saved = func() { k.personal = true }
	if s := k.begin("claude"); !k.tracker.Known(s) || len(k.named(usage.EventActive)) != 1 {
		t.Error("the start does not count")
	}
	k = newKeeper(t)
	k.saved = func() { k.person = &usage.Person{Issuer: "i", Subject: "bob"} }
	s := k.reserve("claude")
	if err := k.tracker.Confirm(s, k.now); !errors.Is(err, usage.ErrOff) || k.puts != 0 || k.tracker.Known(s) {
		t.Errorf("another person: %v, %d events", err, k.puts)
	}
}

// What the memory could not clear is handed over again, which changes nothing.
func TestWhatIsNotClearedGoesOutAgain(t *testing.T) {
	k := newKeeper(t)
	s := k.begin("claude")
	message := k.both(7)
	k.noClear = errors.New("the disk is full")
	if err := k.tracker.Metrics(s, message); !errors.Is(err, k.noClear) {
		t.Errorf("%v", err)
	}
	k.noClear = nil
	k.took()
	k.must(k.tracker.Metrics(s, message))
	if got := k.took(); !slices.Equal(got, []string{"save", "deliver", "clear"}) {
		t.Errorf("%v", got)
	}
	if total, complete := k.tokens(); total != 7 || !complete {
		t.Errorf("%d, %v", total, complete)
	}
}

// Changes that follow each other do not hold up the settings for ever, and cost no
// report that needs no yes.
func TestManyChangesInARow(t *testing.T) {
	for name, c := range map[string]struct {
		changes int
		passes  bool
	}{"they settle": {2, true}, "they do not": {1000, false}} {
		t.Run(name, func(t *testing.T) {
			k := newKeeper(t)
			s := k.begin("claude")
			k.must(k.tracker.Line(s, k.line("x", 10)))
			left := c.changes
			var change func()
			change = func() {
				k.series += "+"
				if left--; left > 0 {
					k.saved = change
				}
			}
			k.saved = change
			message := k.both(7)
			if err := k.tracker.Metrics(s, message); (err == nil) != c.passes || !k.tracker.Known(s) {
				t.Errorf("%v, known: %v", err, k.tracker.Known(s))
			}
			if !c.passes && (left == 0 || len(k.named(usage.EventLimit)) != 0) {
				t.Errorf("%d changes are left, events: %v", left, k.events)
			}
			k.saved = nil
			k.must(k.tracker.Metrics(s, message)) // The tool sends it again.
			if len(k.named(usage.EventLimit)) != 1 || len(k.named(usage.EventTokens)) != 0 {
				t.Errorf("events: %v", k.events)
			}
		})
	}
}

// slowLook is an outbox whose look at the sign-in takes a while.
type slowLook struct {
	usage.Outbox
	look func()
}

func (s slowLook) Binding(rules usage.Rules, service string) (usage.Binding, error) {
	s.look()
	return s.Outbox.Binding(rules, service)
}

// A tool's time counts when it is at most a minute before the reservation. The wait for
// the database is no part of that, or use of before midnight gets the next day.
func TestASessionStartsBeforeTheLookAtTheSignIn(t *testing.T) {
	b := newBench(t)
	b.personal = true
	b.now = time.Date(2026, 12, 28, 0, 0, 30, 0, time.UTC)
	wait := 30 * time.Second
	b.tracker = usage.New(slowLook{b, func() { b.now, wait = b.now.Add(wait), 0 }}, usage.NoMemory{}, tools.All(), b.rules, func() time.Time { return b.now })
	s := b.begin("claude")
	end := time.Date(2026, 12, 27, 23, 59, 40, 0, time.UTC)
	b.must(b.tracker.Metrics(s, usagetest.Claude(usagetest.Point{Session: "x", Account: "home", Kind: "input", Count: 7, Start: end.Add(-time.Second), End: end})))
	if got := b.named(usage.EventTokens); len(got) != 1 || got[0].Attributes["day"] != "2026-12-27" {
		t.Errorf("%+v", got)
	}
}
