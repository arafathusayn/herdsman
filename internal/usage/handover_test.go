package usage_test

import (
	"errors"
	"fmt"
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
	usage.NoMemory
	steps   []step
	session usage.SessionKey // of the last step of the memory
	noSave  error
	noClear error
	noEnd   error
	saved   func() // is called once, between the memory and the outbox
	ended   func() // is called when the memory forgot a session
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

// Save tells a handover from a state that brings no event.
func (k *keeper) Save(records []usage.Record, _ func(usage.Handover) bool) error {
	if k.noSave != nil {
		return k.noSave
	}
	if len(records) == 0 {
		return nil // Only the settings changed.
	}
	h := records[0].Handover
	if state := records[0].State; state != nil {
		k.session = state.Key
	}
	if len(h.Events) == 0 {
		k.steps = append(k.steps, step{"state", h})
		return nil
	}
	k.steps = append(k.steps, step{"save", h})
	if then := k.saved; then != nil {
		k.saved = nil
		then()
	}
	return nil
}

func (k *keeper) Clear(h usage.Handover) error {
	if k.noClear != nil {
		return k.noClear
	}
	k.steps = append(k.steps, step{"clear", h})
	return nil
}

func (k *keeper) End(id usage.SessionKey) error {
	if k.noEnd != nil {
		return k.noEnd
	}
	k.steps = append(k.steps, step{name: "end"})
	if k.ended != nil {
		k.ended()
	}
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
		} else if s.name != "state" && s.name != "end" && !reflect.DeepEqual(s.handover, kept) {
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
	if got := k.took(); !slices.Equal(got, append(way[:3:3], "state")) || k.session != s {
		t.Errorf("the activity, and then the session: %v", got)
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
			} else {
				want = append(want, "end")
			}
			if k.person == nil {
				want = []string{"save", "deliver", "state", "end"} // What is saved waits for the same person.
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

// Another yes holds up no report that needs none, however often it comes.
func TestManyChangesInARow(t *testing.T) {
	for _, changes := range []int{2, 1000} {
		t.Run(fmt.Sprint(changes), func(t *testing.T) {
			k := newKeeper(t)
			s := k.begin("claude")
			k.must(k.tracker.Line(s, k.line("x", 10)))
			left := changes
			var change func()
			change = func() {
				k.series += "+"
				if left--; left > 0 {
					k.saved = change
				}
			}
			k.saved = change
			message := k.both(7)
			if err := k.tracker.Metrics(s, message); err != nil || !k.tracker.Known(s) || len(k.named(usage.EventLimit)) != 1 {
				t.Errorf("%v, known: %v", err, k.tracker.Known(s))
			}
			k.saved = nil
			k.must(k.tracker.Metrics(s, message)) // The tool sends it again.
			if len(k.named(usage.EventLimit)) != 1 || len(k.named(usage.EventTokens)) != 0 {
				t.Errorf("events: %v", k.events)
			}
		})
	}
}

// A sign-in that comes and goes does not hold up the settings for ever, and what waits is
// there after it, also when the tool ended meanwhile.
func TestASignInThatComesAndGoes(t *testing.T) {
	for _, over := range []bool{false, true} {
		b := newBench(t)
		b.personal, b.rules.Endpoints = true, []string{"https://a.example"}
		tries, gone := 0, false
		b.tracker = usage.New(delivery{b, func(rules usage.Rules, h usage.Handover) (bool, error) {
			if gone {
				tries++
				return false, usage.ErrNoSignIn
			}
			return b.Deliver(rules, h)
		}}, usage.InRAM(), tools.All(), b.rules, func() time.Time { return b.now })
		s := b.begin("claude")
		b.must(b.tracker.Line(s, b.line("x", 10)))
		gone = true
		if err := b.tracker.Metrics(s, b.point("x", "org", 1)); err == nil || !b.tracker.Known(s) || !b.tracker.Held() {
			t.Errorf("%v", err)
		}
		if tries != 3 {
			t.Errorf("%d tries", tries)
		}
		if over {
			b.tracker.End(s)
		}
		gone = false
		b.must(b.tracker.Flush())
		if len(b.named(usage.EventLimit)) != 1 || b.tracker.Held() {
			t.Errorf("over: %v, events: %v", over, b.events)
		}
	}
}

// What waits when a sign-in ends is there for the same person. What a tool says after that
// is of nobody.
func TestAMessageOfNobodyIsNotKept(t *testing.T) {
	b := newBench(t)
	b.rules.Endpoints = []string{"https://a.example"}
	b.tracker = usage.New(b, usage.InRAM(), tools.All(), b.rules, func() time.Time { return b.now })
	s := b.begin("claude")
	b.uncommit = errors.New("full")
	b.must(b.tracker.Line(s, b.line("x", 10)))
	if b.tracker.Metrics(s, b.point("x", "org", 1)) == nil {
		t.Fatal("no error")
	}
	_ = b.tracker.Line(s, b.line("y", 20))
	b.uncommit, b.person = nil, nil
	b.must(b.tracker.Metrics(s, b.point("y", "org", 1)))
	b.person = &usage.Person{Issuer: "i", Subject: "ada", SignIn: "2"}
	b.must(b.tracker.Flush())
	if got := b.named(usage.EventLimit); len(got) != 1 || got[0].Attributes["limit.used_percent"] != 10.0 || b.tracker.Known(s) {
		t.Errorf("%+v", got)
	}
}

// Whoever asks whether something waits does not read a session that the settings change.
func TestTheQuestionWhatWaitsIsSafe(t *testing.T) {
	b := newBench(t)
	b.personal = true
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				b.tracker.Waits()
			}
		}
	}()
	for range 100 {
		s := b.begin("claude")
		b.must(b.tracker.Metrics(s, b.point("mine", "home", 5)))
		b.use(func(r *usage.Rules) { r.Others = []string{"claude:home"} }) // It deletes the day.
		b.tracker.End(s)
		b.use(func(r *usage.Rules) { r.Others = nil })
	}
	close(stop)
	<-done
	if b.tracker.Waits() {
		t.Error("something waits")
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

// total sends a running total of Codex that began with the bench.
func (k *keeper) total(s usage.SessionKey, count int64) error {
	k.now = k.now.Add(time.Second)
	return k.tracker.Metrics(s, k.totalAt(count, k.now))
}

func (k *keeper) totalAt(count int64, end time.Time) []byte {
	return usagetest.Codex(2, usagetest.Point{Kind: "total", Count: count, Start: time.Date(2026, 12, 27, 23, 49, 0, 0, time.UTC), End: end})
}

// 80 is no use that was given back, and the way from 80 to 100 is not used twice.
func TestACounterThatGoesBackKeepsItsHighest(t *testing.T) {
	k := newKeeper(t)
	s := k.begin("codex")
	for _, count := range []int64{100, 80, 100} {
		k.must(k.total(s, count))
	}
	if total, complete := k.tokens(); total != 100 || complete {
		t.Errorf("%d, complete: %v", total, complete)
	}
	k.must(k.total(s, 130))
	if total, _ := k.tokens(); total != 130 {
		t.Errorf("then %d", total)
	}
}

// A message can change what a session knows and make no event.
func TestAStateWithoutAnEventIsStored(t *testing.T) {
	k := newKeeper(t)
	k.personal = false
	s := k.begin("codex")
	k.took()
	k.must(k.total(s, 10))
	if got := k.took(); !slices.Equal(got, []string{"state"}) {
		t.Errorf("a first reading: %v", got)
	}
	k.must(k.tracker.Metrics(s, k.totalAt(10, k.now)))
	if got := k.took(); got != nil {
		t.Errorf("the same again: %v", got)
	}
	// The yes comes back as another one between the two steps, and no day is left.
	k.personal = true
	k.saved = func() { k.series = "2" }
	k.must(k.total(s, 15))
	if got := k.took(); !slices.Equal(got, []string{"save", "deliver", "clear", "state"}) {
		t.Errorf("a second try: %v", got)
	}
}

func TestAStateThatIsNotStoredIsTriedAgain(t *testing.T) {
	full := errors.New("the disk is full")
	start := func(t *testing.T) (*keeper, usage.SessionKey) {
		k := newKeeper(t)
		s := k.begin("codex")
		k.noSave = full
		if err := k.total(s, 10); !errors.Is(err, full) || !k.tracker.Held() {
			t.Fatalf("%v, held: %v", err, k.tracker.Held())
		}
		k.took()
		return k, s
	}
	for name, again := range map[string]func(*keeper, usage.SessionKey){
		"the same message": func(k *keeper, s usage.SessionKey) { k.must(k.tracker.Metrics(s, k.totalAt(10, k.now))) },
		"a heartbeat":      func(k *keeper, _ usage.SessionKey) { k.tracker.Flush() },
		"the end":          func(k *keeper, s usage.SessionKey) { k.tracker.End(s) },
	} {
		t.Run(name, func(t *testing.T) {
			k, s := start(t)
			k.noSave = nil
			again(k, s)
			if got := k.took(); len(got) < 3 || got[0] != "save" || k.tracker.Held() {
				t.Errorf("%v, held: %v", got, k.tracker.Held())
			}
			if total, complete := k.tokens(); total != 10 || !complete {
				t.Errorf("%d, %v", total, complete)
			}
		})
	}
	t.Run("a state without an event", func(t *testing.T) {
		k := newKeeper(t)
		k.personal = false
		s := k.begin("codex")
		k.took()
		k.noSave = full
		if err := k.total(s, 10); !errors.Is(err, full) {
			t.Errorf("%v", err)
		}
		k.noSave = nil
		k.must(k.tracker.Metrics(s, k.totalAt(10, k.now)))
		if got := k.took(); !slices.Equal(got, []string{"state"}) {
			t.Errorf("%v", got)
		}
	})
	t.Run("after the end", func(t *testing.T) {
		k, s := start(t)
		k.tracker.End(s)
		if k.tracker.Known(s) || !k.tracker.Held() || k.puts != 1 {
			t.Errorf("known: %v, held: %v, %d events", k.tracker.Known(s), k.tracker.Held(), k.puts)
		}
		k.noSave, k.noEnd = nil, full
		k.tracker.Flush()
		if total, _ := k.tokens(); total != 10 || !k.tracker.Held() {
			t.Errorf("%d, held: %v", total, k.tracker.Held())
		}
		k.noEnd = nil
		k.took()
		k.tracker.Flush()
		if got := k.took(); !slices.Equal(got, []string{"end"}) || k.tracker.Held() {
			t.Errorf("%v, held: %v", got, k.tracker.Held())
		}
	})
}

// The end waits for a write that is under way, and no write comes after it.
func TestAnEndComesAfterTheSaveThatRuns(t *testing.T) {
	k := newKeeper(t)
	s := k.begin("codex")
	k.took()
	inside, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	k.saved = func() { close(inside); <-release }
	go func() { done <- k.total(s, 10) }()
	<-inside
	ended := make(chan struct{})
	go func() { k.tracker.End(s); close(ended) }()
	select {
	case <-ended:
		t.Error("it ended during a save")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	k.must(<-done)
	<-ended
	if got := k.took(); !slices.Equal(got, []string{"save", "deliver", "clear", "end"}) {
		t.Errorf("%v", got)
	}
	if err := k.total(s, 20); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("%v", err)
	}
}

// A message that waited for another one, which ended the session, brings nothing back.
func TestAMessageThatWaitedForTheEndIsRefused(t *testing.T) {
	k := newKeeper(t)
	s := k.begin("codex")
	first, second := k.totalAt(10, k.now.Add(time.Second)), k.totalAt(20, k.now.Add(2*time.Second))
	k.now = k.now.Add(3 * time.Second)
	ada, waited := k.person, make(chan error, 1)
	k.saved = func() {
		k.person = nil
		go func() { waited <- k.tracker.Metrics(s, second) }()
		time.Sleep(50 * time.Millisecond) // It has the session by then, and waits for it.
	}
	k.ended = func() { k.person = ada }
	k.must(k.tracker.Metrics(s, first))
	if err := <-waited; !errors.Is(err, usage.ErrUnknown) || len(k.named(usage.EventTokens)) != 0 {
		t.Errorf("%v, %v", err, k.events)
	}
}

// The outbox has the activity by then, so the tool counts.
func TestAStartOutlivesAFailedClear(t *testing.T) {
	k := newKeeper(t)
	k.noClear = errors.New("the disk is full")
	if s := k.begin("codex"); !k.tracker.Known(s) || len(k.named(usage.EventActive)) != 1 {
		t.Error("the start does not count")
	}
}

// undated is a tool whose running total does not say when it began.
type undated struct {
	usage.Tool
	end time.Time
}

func (u undated) Metrics([]byte, time.Time) (usage.Report, error) {
	return usage.Report{Numbers: []usage.Number{{Counter: "c", Kind: usage.KindTotal, Count: 5, Running: true, End: u.end}}}, nil
}

func TestATotalWithoutAStartIsNoGap(t *testing.T) {
	k := newKeeper(t)
	k.tracker = usage.New(k.bench, k, map[string]usage.Tool{"codex": undated{tools.All()["codex"], k.now}}, k.rules, func() time.Time { return k.now })
	s := k.begin("codex")
	k.must(k.tracker.Metrics(s, nil))
	if total, complete := k.tokens(); total != 5 || !complete {
		t.Errorf("%d, complete: %v", total, complete)
	}
}

// No message comes any more, so the next flush has to bring what is left.
func TestAnEndAmongManyChangesLosesNothing(t *testing.T) {
	k := newKeeper(t)
	s := k.begin("claude")
	k.must(k.tracker.Line(s, k.line("x", 10)))
	k.noSave = errors.New("the disk is full")
	if k.tracker.Metrics(s, k.both(7)) == nil {
		t.Fatal("no error")
	}
	k.noSave = nil
	var change func()
	change = func() { k.series, k.saved = k.series+"+", change }
	k.saved = change
	k.tracker.End(s)
	k.saved = nil
	k.must(k.tracker.Flush())
	if n := len(k.named(usage.EventLimit)); n != 1 {
		t.Errorf("%d limits, want 1", n)
	}
}
