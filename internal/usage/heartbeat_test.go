package usage_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var errBusy = errors.New("the disk is full")

// beats are organisations that share the heartbeat of a daemon, and a clock that only their
// own steps move on.
type beats struct {
	t     *testing.T
	group usage.Group
	orgs  map[string]*lane

	mu    sync.Mutex
	clock time.Time
	step  time.Duration // what a delivery takes
	tried []string      // the deliveries, in order
}

// lane is the outbox and the memory of one organisation.
type lane struct {
	usage.Memory
	b       *beats
	name    string
	tracker *usage.Tracker
	looks   int
	saves   int
	names   map[usage.SessionKey]string

	bad     map[string]error // for a delivery
	stuck   error            // for each Clear
	full    error            // for each Save
	refuse  usage.SessionKey // no Save for this one
	pending time.Duration    // what a look at the rows takes
	saving  time.Duration
	looking time.Duration
	nobody  bool
	during  func(id string) // is called in each delivery
}

func newBeats(t *testing.T, orgs ...string) *beats {
	b := &beats{t: t, orgs: map[string]*lane{}, clock: time.Date(2026, 12, 27, 23, 0, 0, 0, time.UTC)}
	b.group.Clock = b.now
	for _, name := range orgs {
		l := &lane{Memory: usage.InRAM(), b: b, name: name, bad: map[string]error{}, names: map[usage.SessionKey]string{}}
		l.tracker = usage.New(l, l, tools.All(), usage.Rules{Endpoints: []string{"https://a.example"}, Services: []string{"codex"}}, func() time.Time { return time.Date(2026, 12, 27, 23, 0, 0, 0, time.UTC) })
		l.tracker.Clock = b.now
		l.tracker.Elapsed = func() (string, time.Duration, error) { l.looks++; b.pass(l.looking); return "one", time.Hour, nil }
		b.orgs[name] = l
		b.group.Put(name, l.tracker)
	}
	return b
}

func (b *beats) now() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.clock }

func (b *beats) pass(d time.Duration) { b.mu.Lock(); defer b.mu.Unlock(); b.clock = b.clock.Add(d) }

func (b *beats) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

// beat is one heartbeat. It returns what was tried in it.
func (b *beats) beat() []string {
	b.t.Helper()
	b.tried = nil
	b.must(b.group.Flush())
	return b.tried
}

func (b *beats) want(what string, got []string, want ...string) {
	b.t.Helper()
	if !slices.Equal(got, want) {
		b.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func (l *lane) Binding(usage.Rules, string) (usage.Binding, error) {
	return usage.Binding{Person: usage.Person{Issuer: "i", Subject: "ada"}, Series: "yes"}, nil
}

func (l *lane) Deliver(_ usage.Rules, h usage.Handover) (bool, error) {
	id := h.Events[0].ID
	if name := l.names[h.Events[0].Origin.Session]; name != "" {
		id = name
	}
	l.b.pass(l.b.step)
	l.b.mu.Lock()
	l.b.tried = append(l.b.tried, l.name+" "+id)
	l.b.mu.Unlock()
	if l.during != nil {
		l.during(id)
	}
	if l.nobody {
		return false, usage.ErrNoSignIn
	}
	return true, l.bad[id]
}

func (l *lane) Save(records []usage.Record, keep func(usage.Handover) bool) error {
	l.saves++
	l.b.pass(l.saving)
	if l.full != nil {
		return l.full
	}
	for _, r := range records {
		if r.State != nil && r.State.Key == l.refuse {
			return errBusy
		}
	}
	return l.Memory.Save(records, keep)
}

func (l *lane) Clear(h usage.Handover) error {
	if l.stuck != nil {
		return l.stuck
	}
	return l.Memory.Clear(h)
}

func (l *lane) Pending(after int64, limit int) ([]usage.Handover, int64, error) {
	l.b.pass(l.pending)
	return l.Memory.Pending(after, limit)
}

func row(id string) usage.Handover {
	return usage.Handover{Service: "codex", Binding: usage.Binding{Person: usage.Person{Issuer: "i", Subject: "ada"}}, Events: []usage.Event{{ID: id, Service: "codex", To: []string{"https://a.example"}}}}
}

// rows stores reports that wait.
func (l *lane) rows(ids ...string) {
	l.b.t.Helper()
	for _, id := range ids {
		l.b.must(l.Memory.Save([]usage.Record{{Handover: row(id)}}, nil))
	}
}

func (l *lane) many(n int) {
	for i := range n {
		l.rows(fmt.Sprint(i))
	}
}

// begins starts a session that has nothing open.
func (l *lane) begins(name string) usage.SessionKey {
	l.b.t.Helper()
	secret, err := l.tracker.Reserve("codex")
	l.b.must(err)
	key := usage.KeyOf(secret)
	l.b.must(l.tracker.Confirm(key, l.b.now()))
	l.names[key] = name
	return key
}

func (l *lane) number(key usage.SessionKey) error {
	at := time.Date(2026, 12, 27, 22, 0, 0, 0, time.UTC)
	return l.tracker.Metrics(key, usagetest.Codex(2, usagetest.Point{Session: "x", Kind: "total", Count: 5, Start: at, End: at.Add(time.Minute)}))
}

// counts makes a number come that cannot be stored now.
func (l *lane) counts(key usage.SessionKey) {
	l.b.t.Helper()
	before := l.full
	l.full = errBusy
	if l.number(key) == nil {
		l.b.t.Fatal("no error")
	}
	l.full = before
}

// No organisation takes the heartbeat of the others.
func TestOrganisationsTakeTurns(t *testing.T) {
	b := newBeats(t, "a", "b", "c")
	for _, l := range b.orgs {
		l.many(200)
	}
	n := map[string]int{}
	for _, one := range b.beat() {
		n[one[:1]]++
	}
	if n["a"] != 34 || n["b"] != 33 || n["c"] != 33 {
		t.Errorf("%v", n)
	}
	b.want("the next one begins with b", b.beat()[:3], "b 33", "c 33", "a 34")
}

// With time for one step in a heartbeat each one still gets its turn.
func TestAHeartbeatGoesOnAfterTheLastOne(t *testing.T) {
	b := newBeats(t, "a", "b", "c")
	b.step = 2 * time.Second
	for _, l := range b.orgs {
		l.many(3)
	}
	for _, want := range []string{"a 0", "b 0", "c 0", "a 1"} {
		b.want("a step", b.beat(), want)
	}
	b.group.Remove("a")
	b.want("after a is removed", b.beat(), "b 1")
	b.group.Remove("b")
	b.want("after b is removed", b.beat(), "c 1")
	b.want("from the front", b.beat(), "c 2")
}

// One that has nothing, or that fails, can take all of the time.
func TestASlowOrganisationHoldsUpNobody(t *testing.T) {
	for name, slow := range map[string]func(l *lane){
		"it has nothing": func(l *lane) { l.pending = 3 * time.Second },
		"it cannot follow the settings": func(l *lane) {
			l.full, l.saving = errBusy, 3*time.Second
			if l.tracker.Use(usage.Rules{Services: []string{"codex"}}) == nil {
				l.b.t.Fatal("no error")
			}
		},
		"its report fails": func(l *lane) { l.rows("0"); l.bad["0"] = errBusy; l.b.step = 3 * time.Second },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBeats(t, "a", "b")
			slow(b.orgs["a"])
			b.orgs["b"].rows("good")
			_ = b.group.Flush()
			b.tried = nil
			_ = b.group.Flush()
			b.want("the second heartbeat", b.tried, "b good")
		})
	}
}

// A paused organisation still hands over what waits, and in its turn.
func TestAPausedOrganisationHasItsTurn(t *testing.T) {
	b := newBeats(t, "a", "b")
	b.orgs["a"].counts(b.orgs["a"].begins("session"))
	b.group.Pause("a")
	b.orgs["a"].rows("0", "1")
	b.orgs["b"].many(2)
	got := b.beat()
	if len(got) < 4 || got[0][:1] != "a" || got[1] != "b 0" || got[2][:1] != "a" || got[3] != "b 1" {
		t.Errorf("%q", got)
	}
	if waiting, _, err := b.orgs["a"].Memory.Pending(0, 9); err != nil || len(waiting) != 0 {
		t.Errorf("%d wait, %v", len(waiting), err)
	}
}

// A report that always fails ends the reports of its heartbeat, and not those of the next
// one. The sessions go on.
func TestABadReportHoldsUpNobody(t *testing.T) {
	for _, clear := range []bool{false, true} {
		t.Run(fmt.Sprintf("its clear fails: %v", clear), func(t *testing.T) {
			b := newBeats(t, "a")
			a := b.orgs["a"]
			a.many(21)
			if clear {
				a.stuck = errBusy
			} else {
				a.bad["0"] = errBusy
			}
			first, second := a.begins("session"), a.begins("session")
			a.counts(first)
			a.counts(second)
			b.tried = nil
			err := b.group.Flush()
			if a.stuck = nil; !errors.Is(err, errBusy) {
				t.Errorf("no error: %v", err)
			}
			if !clear { // Its own reports would wait too.
				b.want("the first", b.tried, "a session", "a 0", "a session")
			}
			b.tried = nil
			_ = b.group.Flush()
			got := slices.DeleteFunc(b.tried, func(one string) bool { return one == "a session" })
			if len(got) != 21 || got[0] != "a 1" || got[19] != "a 20" || got[20] != "a 0" {
				t.Errorf("the second: %q", got)
			}
			delete(a.bad, "0")
			_ = b.beat()
			if waiting, _, _ := a.Memory.Pending(0, 9); len(waiting) != 0 {
				t.Errorf("%d wait", len(waiting))
			}
		})
	}
}

// So does a session that can never be stored.
func TestABadSessionHoldsUpNobody(t *testing.T) {
	b := newBeats(t, "a")
	a := b.orgs["a"]
	keys := []usage.SessionKey{a.begins("session"), a.begins("session")}
	slices.SortFunc(keys, func(x, y usage.SessionKey) int { return bytes.Compare(x[:], y[:]) })
	a.names[keys[0]], a.names[keys[1]] = "bad", "good"
	for _, key := range keys {
		a.counts(key)
	}
	a.refuse, a.saving = keys[0], 2*time.Second
	b.want("the bad one", b.beat())
	b.want("the good one", b.beat(), "a good")
}

// The settings of before may still be in the memory, so nothing goes on without them.
func TestSettingsThatCannotBeStoredEndTheVisit(t *testing.T) {
	b := newBeats(t, "a", "b")
	a := b.orgs["a"]
	a.many(5)
	a.counts(a.begins("session"))
	a.full = errBusy
	if a.tracker.Use(usage.Rules{Endpoints: []string{"https://a.example"}, Services: []string{"codex"}, Others: []string{"codex:x"}}) == nil {
		t.Fatal("no error")
	}
	b.orgs["b"].many(200)
	a.saves, b.tried = 0, nil
	if err := b.group.Flush(); !errors.Is(err, errBusy) {
		t.Errorf("no error: %v", err)
	}
	if a.saves != 1 || len(b.tried) != 99 || slices.ContainsFunc(b.tried, func(one string) bool { return one[:1] == "a" }) {
		t.Errorf("%d writes, %d reports", a.saves, len(b.tried))
	}
}

// Nobody is signed in: the report stays the next one.
func TestAReportOfNobodyStaysTheNextOne(t *testing.T) {
	b := newBeats(t, "a", "b")
	a := b.orgs["a"]
	a.many(3)
	b.beat()
	a.many(3)
	a.nobody = true
	b.orgs["b"].many(200)
	got := b.beat()
	if n := len(got); n != 100 {
		t.Errorf("%d reports", n)
	}
	b.want("of nobody", slices.DeleteFunc(got, func(one string) bool { return one[:1] == "b" }), "a 0")
	a.nobody = false
	got = slices.DeleteFunc(b.beat(), func(one string) bool { return one[:1] == "b" })
	b.want("after the sign-in", got, "a 0", "a 1", "a 2")
}

// The place moves on with each new report, so without an end it would never come back.
func TestNewReportsDoNotHoldUpAnOldOne(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("the new ones fail: %v", fail), func(t *testing.T) {
			b := newBeats(t, "a")
			a := b.orgs["a"]
			b.step = 2 * time.Second
			a.rows("old", "1", "2")
			a.bad["old"] = errBusy
			_ = b.group.Flush()
			delete(a.bad, "old")
			b.tried = nil
			for n := 3; n < 3+usage.MaxWaiting; n++ {
				id := fmt.Sprint(n)
				a.rows(id)
				if fail {
					a.bad[fmt.Sprint(n-2)] = errBusy
				}
				_ = b.group.Flush()
				if fail { // The memory has no room for all of them.
					b.must(a.Memory.Clear(row(fmt.Sprint(n - 2))))
				}
			}
			if len(b.tried) != usage.MaxWaiting || !slices.Contains(b.tried, "a old") {
				t.Errorf("%d reports, and never the old one", len(b.tried))
			}
		})
	}
}

// Sessions and stored reports take turns, also when a heartbeat has time for one step.
func TestSessionsAndReportsTakeTurns(t *testing.T) {
	for name, flush := range map[string]func(b *beats) error{
		"the group":   func(b *beats) error { return b.group.Flush() },
		"the tracker": func(b *beats) error { return b.orgs["a"].tracker.Flush() },
	} {
		for _, bad := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, failing: %v", name, bad), func(t *testing.T) {
				b := newBeats(t, "a")
				a := b.orgs["a"]
				b.step = 2 * time.Second
				for range 2 {
					a.counts(a.begins("session"))
				}
				if a.rows("0", "1"); bad {
					a.bad["0"], a.bad["session"] = errBusy, errBusy
				}
				b.tried = nil
				for range 4 {
					_ = flush(b)
				}
				b.want("four heartbeats", b.tried, "a session", "a 0", "a session", "a 1")
			})
		}
	}
}

// A session with nothing open is only looked at, once in each heartbeat, also when there is
// no time for its organisation.
func TestIdleSessionsCostNothing(t *testing.T) {
	b := newBeats(t, "a", "b")
	for _, l := range b.orgs {
		for range 120 {
			l.begins("session")
		}
		l.looks = 0
	}
	b.orgs["a"].many(150)
	if n := len(b.beat()); n != 100 {
		t.Errorf("%d reports", n)
	}
	b.step = 2 * time.Second
	b.beat()
	if a, other := b.orgs["a"].looks, b.orgs["b"].looks; a != 240 || other != 240 {
		t.Errorf("%d and %d looks in two heartbeats", a, other)
	}
}

// The time can be over when a lock is free at last.
func TestNothingBeginsAfterALongWait(t *testing.T) {
	for _, next := range []string{"a report", "a session"} {
		t.Run(next, func(t *testing.T) {
			b := newBeats(t, "a", "b")
			a, other := b.orgs["a"], b.orgs["b"]
			key := other.begins("slow")
			other.counts(other.begins("session"))
			if next == "a report" {
				b.step = 2 * time.Second
				b.want("before", b.beat(), "b session")
				b.step = 0
				other.rows("0")
			}
			done := make(chan struct{})
			a.rows("0")
			other.during = func(id string) {
				if id == "slow" {
					time.Sleep(100 * time.Millisecond) // The heartbeat waits by then.
					b.pass(3 * time.Second)
				}
			}
			a.during = func(string) {
				a.during = nil
				go func() {
					defer close(done)
					_ = other.number(key)
				}()
				time.Sleep(50 * time.Millisecond) // It has the tracker by then.
			}
			b.tried = nil
			err := b.group.Flush()
			<-done
			b.must(err)
			b.want("the first", b.tried, "a 0", "b slow")
			b.want("the second", b.beat(), map[string]string{"a report": "b 0", "a session": "b session"}[next])
		})
	}
}

// A look at the clock waits for messages, and there is still time for a step after it.
func TestTheLooksTakeNoTimeFromTheWork(t *testing.T) {
	b := newBeats(t, "a")
	a := b.orgs["a"]
	a.begins("session")
	a.rows("0")
	a.looking = 3 * time.Second
	b.want("the heartbeat", b.beat(), "a 0")
}

// After Remove nothing goes out, also when the heartbeat knows the organisation already.
func TestARemovalDuringAHeartbeat(t *testing.T) {
	b := newBeats(t, "a", "b")
	b.orgs["a"].rows("0")
	b.orgs["b"].counts(b.orgs["b"].begins("session"))
	b.orgs["b"].rows("0")
	b.orgs["a"].during = func(string) { b.group.Remove("b") }
	b.tried = nil
	b.want("the heartbeat", b.beat(), "a 0")
}

// One that comes in between moves the place on for both, so the other session gets its turn.
func TestAFlushDuringAnother(t *testing.T) {
	b := newBeats(t, "a")
	a := b.orgs["a"]
	keys := []usage.SessionKey{a.begins("session"), a.begins("session")}
	slices.SortFunc(keys, func(x, y usage.SessionKey) int { return bytes.Compare(x[:], y[:]) })
	a.names[keys[0]], a.names[keys[1]] = "bad", "good"
	for _, key := range keys {
		a.counts(key)
	}
	a.refuse, a.saving = keys[0], 2*time.Second
	var once sync.Once
	a.tracker.Clock = func() time.Time { // It is read first when the sessions are known.
		once.Do(func() { b.want("the one in between", b.beat()) })
		return b.now()
	}
	b.must(a.tracker.Flush())
	b.want("the other one", b.tried, "a good")
}

// Two at once share the place.
func TestTwoFlushesAtOnce(t *testing.T) {
	b := newBeats(t, "a")
	b.orgs["a"].many(150)
	var both sync.WaitGroup
	for _, flush := range []func() error{b.group.Flush, b.orgs["a"].tracker.Flush} {
		both.Go(func() {
			if err := flush(); err != nil {
				t.Error(err)
			}
		})
	}
	both.Wait()
	if n := len(b.tried); n != 150 {
		t.Errorf("%d reports", n)
	}
	slices.Sort(b.tried)
	if twice := len(slices.Compact(b.tried)); twice != 150 {
		t.Errorf("only %d different ones: %s", twice, strings.Join(b.tried, ", "))
	}
}
