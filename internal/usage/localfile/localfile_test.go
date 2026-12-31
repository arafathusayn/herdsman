package localfile

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

const (
	org     = "acme"
	address = "https://a.example"
)

var errDead = errors.New("the daemon is dead")

// rig is a daemon's part of the reports, with the file and a real outbox. It can die after
// each step of a message and start again from what is stored.
type rig struct {
	t       *testing.T
	dir     string
	account store.Conn
	box     *outbox.Outbox
	file    *File
	tracker *usage.Tracker
	rules   usage.Rules
	changes *outbox.Changes
	how     string // how the organisation is in the settings: "" is on, and else "off", "missing", "removed", or "client" for another client
	ram     bool   // the daemon has no file
	memory  usage.Memory
	person  string            // who is signed in; empty for nobody
	ended   bool              // the sign-in is of no use any more
	purge   bool              // what is stored is of before a sign-out or a removal
	see     func(usage.Event) // is called for what comes to the memory or the outbox

	secret  string
	session usage.SessionKey
	now     time.Time
	elapsed time.Duration
	boot    string

	dieAfter string // the step after which nothing is done any more
	dead     bool
	after    map[string]func() // is called once, after a step
	fail     map[string]error  // instead of a step
	did      map[string]int    // how often
	handed   []usage.Event     // what the outbox took
}

func newRig(t *testing.T, service string) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, dir: dir, boot: "one", now: time.Date(2026, 12, 27, 23, 0, 0, 0, time.UTC), elapsed: time.Hour, after: map[string]func(){}, fail: map[string]error{}, did: map[string]int{},
		rules: usage.Rules{Endpoints: []string{address}, Services: []string{"claude", "codex", "antigravity"}, Accounts: []string{"claude:the-company"}}}
	r.must(os.Chmod(dir, 0o700))
	db, err := store.Open(filepath.Join(dir, "account.db"), store.Writer, store.KindAccount)
	r.must(err)
	t.Cleanup(func() { _ = db.Close(); _ = r.file.Close() })
	r.account, r.box = db, outbox.New(db, org)
	r.signIn()
	r.agree(service)
	r.open()
	r.secret, err = r.tracker.Reserve(service)
	r.must(err)
	r.session = usage.KeyOf(r.secret)
	r.must(r.tracker.Confirm(r.session, r.now))
	return r
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) signIn() { r.t.Helper(); r.signInAs("ada") }

func (r *rig) signInAs(subject string) {
	r.t.Helper()
	another := r.person != subject
	r.person, r.ended = subject, false
	r.must(store.SignInUsage(r.account, org, store.UsagePerson{Issuer: "https://id.example.org", Subject: subject, SignIn: rand.Text(), SignedIn: r.now}))
	if another {
		r.forget()
	}
}

func (r *rig) agree(service string) {
	r.t.Helper()
	_, signIn, err := r.box.Consents()
	r.must(err)
	r.must(r.box.Agree(service, r.rules.Endpoints, usage.Revision(signIn, r.rules.Endpoints)))
}

// another gives another yes in place of the one of now.
func (r *rig) another(service string) {
	r.t.Helper()
	r.must(r.box.Withdraw(service))
	r.agree(service)
}

func (r *rig) path() string { return filepath.Join(r.dir, "usage.db") }

// open makes a new tracker over the file, as a daemon that starts.
func (r *rig) open() {
	r.t.Helper()
	r.openFile()
	if r.tracker = r.newTracker(); r.purge {
		r.forget()
	}
	r.changes.Add(r.settings())
	_, err := r.changes.Follow(r.account)
	r.must(err)
}

// openFile begins with what is stored, and nothing else.
func (r *rig) openFile() {
	r.t.Helper()
	if r.file != nil {
		r.must(r.file.Close())
	}
	file, err := Open(r.path(), "test")
	r.must(err)
	r.file, r.dieAfter, r.dead = file, "", false
	r.changes = &outbox.Changes{}
	r.tracker = nil
	r.remember()
	r.refuse("DELETE", false)
	r.refuse("INSERT", false)
}

func (r *rig) remember() {
	if r.memory = r.file.Of(org); r.ram {
		r.memory = usage.InRAM()
	}
}

func (r *rig) newTracker() *usage.Tracker {
	r.remember()
	tracker := usage.New(steps{r, r.changes.Outbox(r.account, org), nil}, steps{r, nil, r.memory}, tools.All(), r.rules, func() time.Time { return r.now })
	tracker.Elapsed = func() (string, time.Duration, error) { return r.boot, r.elapsed, nil }
	return tracker
}

// restart starts again after the daemon died. The error is that of the session.
func (r *rig) restart() error {
	r.t.Helper()
	r.pass(time.Second)
	r.open()
	r.must(r.tracker.Drain())
	return r.tracker.Resume(r.session)
}

// refuse makes the account database refuse the queue a DELETE or an INSERT.
func (r *rig) refuse(change string, on bool) {
	r.t.Helper()
	sql := "DROP TRIGGER IF EXISTS refused_" + change
	if on {
		sql = "CREATE TRIGGER IF NOT EXISTS refused_" + change + " BEFORE " + change + " ON usage_outbox BEGIN SELECT RAISE(ABORT, 'the disk is full'); END"
	}
	_, err := r.account.Exec(sql)
	r.must(err)
}

func (r *rig) pass(d time.Duration) { r.now, r.elapsed = r.now.Add(d), r.elapsed+d }

// steps counts, fails and ends what goes to the outbox and to the memory.
type steps struct {
	r *rig
	usage.Outbox
	usage.Memory
}

func (r *rig) sees(e usage.Event) {
	if r.see != nil {
		r.see(e)
	}
}

func (s steps) step(name string, do func() error) error {
	r := s.r
	if r.dead {
		return errDead
	}
	if err := r.fail[name]; err != nil {
		return err
	}
	err := do()
	r.did[name]++
	if r.dieAfter == name {
		r.dead = true // Written only then: a purge beside the message reads it.
	}
	if then := r.after[name]; then != nil {
		delete(r.after, name)
		then()
	}
	return err
}

func (s steps) Binding(rules usage.Rules, service string) (by usage.Binding, err error) {
	err = s.step("binding", func() (err error) { by, err = s.Outbox.Binding(rules, service); return err })
	return by, err
}

func (s steps) Deliver(rules usage.Rules, h usage.Handover) (taken bool, err error) {
	for _, e := range h.Events {
		s.r.sees(e)
	}
	err = s.step("deliver", func() (err error) { taken, err = s.Outbox.Deliver(rules, h); return err })
	if err == nil {
		s.r.handed = append(s.r.handed, h.Events...)
	}
	return taken, err
}

func (s steps) Clear(h usage.Handover) error {
	return s.step("clear", func() error { return s.Memory.Clear(h) })
}

func (s steps) End(id usage.SessionKey) error {
	return s.step("end", func() error { return s.Memory.End(id) })
}

// total sends a running total of Codex a second later.
func (r *rig) total(count int64) error {
	r.pass(time.Second)
	return r.tracker.Metrics(r.session, usagetest.Codex(2, usagetest.Point{Session: "the-conversation", Kind: "total", Count: count, Start: time.Date(2026, 12, 27, 22, 59, 0, 0, time.UTC), End: r.now}))
}

// delta sends what Claude Code used between two moments.
func (r *rig) delta(count int64, start, end time.Time) error {
	return r.tracker.Metrics(r.session, usagetest.Claude(usagetest.Point{Session: "the-conversation", Account: "my-own-account", Kind: "input", Count: count, Start: start, End: end, Extra: map[string]string{"prompt": "what-the-person-wrote"}}))
}

type total struct {
	tokens   int64
	complete bool
}

// days has the newest report of each day, and fails when a day has two.
func (r *rig) days() map[string]total {
	r.t.Helper()
	events, err := store.LatestUsageEvents(r.account, org, 1000)
	r.must(err)
	out := map[string]total{}
	for _, e := range events {
		var body outbox.Body
		r.must(json.Unmarshal(e.Body, &body))
		if body.Name != usage.EventTokens {
			continue
		}
		day := body.Attributes["day"].(string)
		if _, twice := out[day]; twice {
			r.t.Errorf("two reports for %s", day)
		}
		out[day] = total{int64(body.Attributes["tokens.total"].(float64)), body.Attributes["tokens.complete"].(bool)}
	}
	return out
}

func (r *rig) sum() (all total) {
	r.t.Helper()
	all.complete = true
	for _, d := range r.days() {
		all.tokens, all.complete = all.tokens+d.tokens, all.complete && d.complete
	}
	return all
}

func (r *rig) want(what string, want total) {
	r.t.Helper()
	if got := r.sum(); got != want {
		r.t.Errorf("%s: %+v, want %+v", what, got, want)
	}
}

func (r *rig) waits(what string, want int) {
	r.t.Helper()
	held, _, err := r.memory.Pending(0, 1<<20) // the file, or that of a daemon without one
	r.must(err)
	if len(held) != want {
		r.t.Errorf("%s: %d reports are pending, want %d", what, len(held), want)
	}
}

func TestACrashAfterEachStep(t *testing.T) {
	for _, step := range []string{"binding", "save", "deliver", "clear"} {
		stored := step != "binding"
		for name, c := range map[string]struct {
			between func(*rig)
			first   int64 // what is reported right after the start
			resumed error
			then    total // after a total of 130 and one of 150
		}{
			"nothing":     {func(*rig) {}, 100, nil, total{150, false}},
			"no more yes": {func(r *rig) { r.must(r.box.Withdraw("codex")) }, 0, nil, total{0, true}},
			"another yes": {func(r *rig) { r.another("codex") }, 0, nil, total{20, false}},
			"a sign-out":  {(*rig).signOut, 0, usage.ErrUnknown, total{0, true}},
			"a sign-in":   {func(r *rig) { r.signIn(); r.agree("codex") }, 0, usage.ErrOff, total{0, true}},
		} {
			t.Run(step+"/"+name, func(t *testing.T) {
				r := newRig(t, "codex")
				r.dieAfter = step
				err := r.total(100)
				if step != "clear" && !errors.Is(err, errDead) {
					t.Fatalf("%v", err)
				}
				c.between(r)
				if err := r.restart(); !errors.Is(err, c.resumed) {
					t.Fatalf("the session: %v", err)
				}
				first := total{c.first, true}
				if !stored {
					first.tokens = 0
				} else if c.first > 0 {
					first.complete = false // Nobody saw what was used meanwhile.
				}
				r.want("after the start", first)
				r.waits("after the start", 0)
				for _, count := range []int64{130, 150} {
					r.pass(time.Minute)
					if err := r.total(count); (err == nil) != (c.resumed == nil) {
						t.Errorf("%d: %v", count, err)
					}
				}
				r.want("at the end", c.then)
			})
		}
	}
}

// A report outlives its session, also when the tool ends before the daemon is back.
func TestAPendingReportOutlivesItsSession(t *testing.T) {
	r := newRig(t, "codex")
	r.fail["deliver"] = errors.New("the account database is busy")
	if r.total(100) == nil {
		t.Fatal("no error")
	}
	r.tracker.End(r.session)
	r.waits("after the end", 1)
	delete(r.fail, "deliver")
	if err := r.restart(); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("the session is still stored: %v", err)
	}
	r.want("after the start", total{100, true})
	r.waits("after the start", 0)
}

// What waits goes out under the settings of now, and only to whom it was made for.
func TestAPendingReportFitsTheSettingsOfNow(t *testing.T) {
	const later = "https://b.example"
	for name, c := range map[string]struct {
		change func(*usage.Rules)
		want   total
	}{
		"the same settings":      {func(*usage.Rules) {}, total{5, true}},
		"another address too":    {func(r *usage.Rules) { r.Endpoints = []string{address, later} }, total{5, true}},
		"another address":        {func(r *usage.Rules) { r.Endpoints = []string{later} }, total{0, true}},
		"a service that is off":  {func(r *usage.Rules) { r.Services = []string{"codex"} }, total{0, true}},
		"the account of another": {func(r *usage.Rules) { r.Others = []string{"claude:my-own-account"} }, total{0, true}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "claude")
			r.dieAfter = "save"
			_ = r.delta(5, r.now, r.now.Add(time.Second))
			// One that needs no yes, so that only the address can hold it back.
			by, err := r.box.Binding(r.rules, "claude")
			r.must(err)
			r.must(keep(r.file.Of(org), nil, usage.Handover{Service: "claude", Binding: by, Events: []usage.Event{{ID: "a start", Name: usage.EventActive, To: r.rules.Endpoints}}}))
			c.change(&r.rules)
			r.open()
			r.must(r.tracker.Drain())
			r.want("after the start", c.want)
			r.waits("after the start", 0)
			if n, err := store.CountUsageEvents(r.account, store.UsageQueue{Org: org, Endpoint: later}); n != 0 || err != nil {
				t.Errorf("%d reports for an address that they were not made for, %v", n, err)
			}
		})
	}
}

// 100 + 30 or 0 + 130, and never 100 + 130.
func TestAFailedSaveBeforeMidnight(t *testing.T) {
	r := newRig(t, "codex")
	r.pass(58 * time.Minute)
	r.fail["save"] = errors.New("the disk is full")
	if r.total(100) == nil {
		t.Fatal("no error")
	}
	r.want("before midnight", total{0, true})
	r.dead = true
	delete(r.fail, "save")
	r.pass(8 * time.Hour)
	r.must(r.restart())
	r.must(r.total(130))
	r.want("in the morning", total{130, false})
}

// The day of the first total after a start is known, and those of its parts are not.
func TestATotalThatIsReadADayAfterTheStart(t *testing.T) {
	r := newRig(t, "codex")
	r.must(r.total(100))
	r.must(r.restart())
	r.pass(20 * time.Hour)
	r.must(r.total(130))
	if got := r.days()["2026-12-28"]; got != (total{30, false}) {
		t.Errorf("%+v", got)
	}
	r.pass(24 * time.Hour)
	r.must(r.total(150))
	if got := r.days()["2026-12-29"]; got != (total{20, true}) {
		t.Errorf("the day after: %+v", got)
	}
}

func TestAnOldRowCannotWin(t *testing.T) {
	r := newRig(t, "codex")
	r.fail["clear"] = errors.New("the disk is full")
	if r.total(100) == nil {
		t.Fatal("no error")
	}
	r.waits("100", 1)
	delete(r.fail, "clear")
	r.must(r.total(130))
	r.waits("130", 0)
	r.tracker.End(r.session)
	_ = r.restart()
	r.want("after the start", total{130, true})

	// A late clear of 100 leaves 130 alone.
	m := r.file.Of(org)
	h := func(count int64) usage.Handover {
		return usage.Handover{Service: "codex", Events: []usage.Event{{ID: "one", To: []string{address}, Attributes: map[string]any{"tokens.total": count}}}}
	}
	r.must(keep(m, nil, h(100)))
	r.must(keep(m, nil, h(130)))
	r.waits("two versions", 1)
	r.must(m.Clear(h(100)))
	r.waits("the older one cleared", 1)
	r.must(m.Clear(h(130)))
	r.waits("the newer one cleared", 0)
}

func TestASignOutBetweenTheSaveAndTheHandover(t *testing.T) {
	r := newRig(t, "codex")
	r.after["save"] = func() { r.must(store.SignOutUsage(r.account, org)) }
	r.must(r.total(100))
	r.forget() // It waited for the message.
	r.want("after the sign-out", total{0, true})
	r.waits("after the sign-out", 0)
	if r.tracker.Known(r.session) {
		t.Error("the session goes on")
	}
	r.signIn()
	r.agree("codex")
	if err := r.restart(); !errors.Is(err, usage.ErrUnknown) {
		t.Errorf("the session is stored: %v", err)
	}
	r.want("after the next sign-in", total{0, true})
}

// Stored is 100. 140 is read while the reports are off, and is lost with the daemon.
func TestAnotherYesSinceTheLastWrite(t *testing.T) {
	r := newRig(t, "codex")
	r.must(r.total(100))
	r.must(r.box.Withdraw("codex"))
	r.fail["save"] = errors.New("the disk is full")
	if r.total(140) == nil {
		t.Fatal("no error")
	}
	r.dead = true
	delete(r.fail, "save")
	r.agree("codex")
	r.must(r.restart())
	r.pass(time.Minute)
	r.must(r.total(150))
	r.want("the first number", total{0, true})
	r.must(r.total(170))
	r.want("the next one", total{20, false})

	t.Run("the same yes", func(t *testing.T) {
		r := newRig(t, "codex")
		r.must(r.total(100))
		r.must(r.restart())
		r.must(r.total(150))
		r.want("the first number", total{150, false})
	})
	t.Run("no yes at the start, and one after it", func(t *testing.T) {
		r := newRig(t, "codex")
		r.must(r.total(100))
		r.must(r.box.Withdraw("codex"))
		r.must(r.restart())
		r.pass(time.Minute)
		r.agree("codex")
		r.must(r.total(150))
		r.must(r.total(170))
		r.want("under the yes", total{20, false})
	})
	t.Run("a second start", func(t *testing.T) {
		r := newRig(t, "codex")
		r.must(r.total(100))
		r.another("codex")
		r.must(r.restart())
		r.must(r.restart())
		r.pass(time.Minute)
		r.must(r.total(150))
		r.want("under the yes", total{0, true})
	})
	t.Run("a late difference", func(t *testing.T) {
		r := newRig(t, "claude")
		r.must(r.delta(5, r.now, r.now.Add(time.Second)))
		old := r.now.Add(2 * time.Second)
		r.pass(time.Minute)
		r.another("claude")
		r.must(r.restart())
		r.pass(time.Minute)
		r.must(r.delta(40, old, old.Add(time.Second)))
		r.must(r.delta(41, old, r.now)) // It ends after the yes.
		r.want("work from before", total{0, true})
		r.must(r.delta(7, r.now, r.now.Add(time.Second)))
		r.want("work from after", total{7, false})
	})
	t.Run("a conversation", func(t *testing.T) {
		r := newRig(t, "antigravity")
		line := func(output, last int64) {
			r.pass(time.Minute)
			r.must(r.tracker.Line(r.session, usagetest.Antigravity("the-conversation", output, 1, last)))
		}
		line(0, 0)
		line(9, 9)
		r.want("before", total{10, true})
		r.another("antigravity")
		r.must(r.restart())
		line(9, 9) // The same again says nothing of when the next call ran.
		line(20, 11)
		line(25, 5)
		r.want("calls without a time", total{0, true})
	})
}

// A tool dates its work by the time of day. Work from before a yes can carry a later time
// than the yes, when the clock was ahead and somebody set it back.
func TestAClockThatWasSetBackHidesNoOldWork(t *testing.T) {
	for name, c := range map[string]struct {
		step  time.Duration
		times int
		// uncertain is how long the clock needs to be past all that it showed before.
		uncertain time.Duration
	}{"one step": {time.Hour, 1, time.Hour}, "small steps": {600 * time.Millisecond, 5, 3 * time.Second}} {
		for _, looks := range []bool{true, false} { // Without one, only the work shows it.
			t.Run(fmt.Sprintf("%s, looks: %v", name, looks), func(t *testing.T) {
				r := newRig(t, "claude")
				look := func() {
					if r.pass(time.Second); looks {
						r.tracker.Flush()
					}
				}
				for range c.times {
					r.now = r.now.Add(c.step)
					look()
				}
				old := r.now
				for range c.times {
					r.now = r.now.Add(-c.step)
					look()
				}
				if !looks {
					r.must(r.delta(3, old.Add(-time.Second), old)) // It arrives after the clock was set back.
				}
				r.another("claude")
				r.must(r.restart())
				if !old.After(r.now) && name == "one step" {
					t.Fatal("the old work does not look new")
				}
				r.pass(5 * time.Second)
				r.must(r.delta(40, old, old.Add(100*time.Millisecond)))
				r.want("old work", total{0, true})
				r.pass(c.uncertain + 5*time.Second)
				r.must(r.delta(7, r.now.Add(-time.Second), r.now))
				if got := r.sum(); got.tokens != 7 {
					t.Errorf("later work: %+v", got)
				}
			})
		}
	}
}

func TestAClockThatDriftsGoesOnCounting(t *testing.T) {
	r := newRig(t, "claude")
	saves := r.did["save"]
	for range 100 { // An hour and a half, with an adjustment of 1 ms in each minute.
		r.pass(time.Minute)
		r.now = r.now.Add(time.Millisecond)
		r.tracker.Flush()
	}
	if got := r.did["save"]; got != saves {
		t.Errorf("the drift was written %d times", got-saves)
	}
	r.another("claude")
	r.must(r.restart())
	r.pass(3 * time.Second)
	r.must(r.delta(7, r.now.Add(-time.Second), r.now))
	if got := r.sum(); got.tokens != 7 {
		t.Errorf("%+v", got)
	}
}

// The elapsed time begins anew with a boot, and no tool lives on.
func TestNoSessionLivesOnAfterABoot(t *testing.T) {
	r := newRig(t, "codex")
	r.dieAfter = "save"
	_ = r.total(100)
	r.boot, r.elapsed = "two", 0
	if err := r.restart(); !errors.Is(err, usage.ErrOff) {
		t.Errorf("%v", err)
	}
	r.want("what was pending", total{100, true})

	r = newRig(t, "codex")
	r.pass(time.Second)
	r.open()
	broken := errors.New("no clock")
	r.tracker.Elapsed = func() (string, time.Duration, error) { return "", 0, broken }
	if err := r.tracker.Resume(r.session); !errors.Is(err, broken) {
		t.Errorf("without a clock: %v", err)
	}
	r.must(r.restart()) // It was not deleted.
}

// A disk without space holds the reports back, and loses and doubles nothing.
func TestAFullDisk(t *testing.T) {
	r := newRig(t, "claude")
	limit := func(pages int64) {
		_, err := r.file.db.Exec(fmt.Sprintf("PRAGMA max_page_count = %d", pages))
		r.must(err)
	}
	limit(1) // SQLite takes the number of pages that there are.
	sent := int64(0)
	var err error
	var end time.Time
	for sent < 5000 && err == nil {
		r.pass(time.Second)
		end = r.now
		sent++
		err = r.delta(1, end.Add(-time.Second), end)
	}
	if !sqlitefile.IsFull(err) || !r.tracker.Held() {
		t.Fatalf("after %d messages: %v, held: %v", sent, err, r.tracker.Held())
	}
	r.want("what was stored", total{sent - 1, true})
	limit(1 << 30)
	r.must(r.delta(1, end.Add(-time.Second), end)) // The tool sends it again.
	r.want("with space again", total{sent, true})
	if r.tracker.Held() {
		t.Error("still held")
	}
}

// Two numbers of one second are two, also after a start.
func TestTimesKeepTheirNanoseconds(t *testing.T) {
	r := newRig(t, "claude")
	at := r.now.Truncate(time.Second).Add(123456789)
	r.pass(2 * time.Second)
	r.must(r.delta(5, at, at.Add(1)))
	r.must(r.restart())
	r.must(r.delta(5, at, at.Add(1))) // The same again.
	r.must(r.delta(7, at.Add(1), at.Add(2)))
	r.want("claude", total{12, false})

	r = newRig(t, "codex")
	send := func(count int64, end time.Time) {
		r.must(r.tracker.Metrics(r.session, usagetest.Codex(2, usagetest.Point{Kind: "total", Count: count, Start: at.Add(-1), End: end})))
	}
	send(10, at)
	r.must(r.restart())
	send(12, at.Add(1))
	r.want("codex", total{12, false})
}

func TestTheFileHoldsNoSecretAndNoMessage(t *testing.T) {
	r := newRig(t, "claude")
	r.must(r.tracker.Line(r.session, usagetest.ClaudeLine("the-conversation", 10, r.now.Add(time.Hour))))
	r.fail["clear"] = errors.New("the disk is full")
	r.pass(time.Second)
	_ = r.delta(5, r.now.Add(-time.Second), r.now)
	r.waits("a report", 1)
	files, err := filepath.Glob(r.path() + "*")
	if err != nil || len(files) < 2 {
		t.Fatalf("%v, %v", files, err)
	}
	for _, name := range files {
		raw, err := os.ReadFile(name)
		r.must(err)
		for what, private := range map[string]string{"the secret": r.secret, "the conversation": "the-conversation", "the account": "my-own-account", "the company's account": "the-company", "a value of the message": "what-the-person-wrote"} {
			if bytes.Contains(raw, []byte(private)) {
				t.Errorf("%s has %s", filepath.Base(name), what)
			}
		}
	}
}

// The names of the fields are in files of this version, so another name loses the value.
func TestAStateComesBackAsItWas(t *testing.T) {
	r := newRig(t, "codex")
	at := func(n int) time.Time { return time.Date(2026, 12, 27, 23, 0, 0, n, time.UTC) }
	want := usage.State{Key: usage.KeyOf("one"), Service: "codex", Person: usage.Person{Issuer: "i", Subject: "s", SignIn: "n"}, ID: "id", Started: at(1), Written: at(2), Boot: "b", Origin: at(3),
		Accounts: map[string]usage.Account{"c": {ID: "a", At: at(4), From: at(4)}}, Counters: map[string]usage.Counter{"n": {Start: at(5), End: at(6), Count: 7}}, Intervals: map[string]time.Time{"n/1": at(8)}, Horizon: at(9),
		Outputs: map[string]usage.Output{"c": {Tokens: 10, At: at(11)}}, Companies: map[string]bool{"personal:x": true}, Series: "y", Since: at(12),
		Days: map[string]*usage.Day{"2026-12-27": {Counts: map[usage.Kind]int64{usage.KindTotal: 1 << 60}, About: map[string]bool{"personal:y": true}, Plan: "p", Last: at(13), Missed: true, Waiting: true, To: []string{address}}},
		Part: 14, Again: map[string]int{"2026-12-27": 15}, Missed: map[string]bool{"2026-12-26": true}}
	for _, f := range reflect.VisibleFields(reflect.TypeOf(want)) {
		if reflect.ValueOf(want).FieldByIndex(f.Index).IsZero() {
			t.Errorf("%s is not in this test", f.Name)
		}
	}
	m := r.file.Of(org)
	r.must(keep(m, &want, usage.Handover{}))
	got, found, err := m.Load(want.Key)
	if err != nil || !found || !reflect.DeepEqual(got, want) {
		t.Errorf("%v, %v\n%+v\n%+v", found, err, got, want)
	}
	body := ""
	r.must(r.file.db.Query("SELECT state FROM live_member WHERE session = ?", []any{want.Key[:]}, func(row sqlitefile.Row) error { body = row.Text(0); return nil }))
	for _, name := range strings.Fields("Service Person Issuer Subject SignIn ID Started Written Boot Origin Accounts At From Horizon Outputs Tokens Companies Series Since Days Counts About Plan Last Missed Waiting Part Again") {
		if !strings.Contains(body, `"`+name+`":`) {
			t.Errorf("no %s in %s", name, body)
		}
	}
	// What is gone from the state is gone from the file, and another organisation has none.
	delete(want.Intervals, "n/1")
	want.Counters["n"] = usage.Counter{Start: at(5), End: at(16), Count: 17}
	r.must(keep(m, &want, usage.Handover{}))
	if got, _, err := m.Load(want.Key); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v\n%+v\n%+v", err, got, want)
	}
	if _, found, err := r.file.Of("other").Load(want.Key); found || err != nil {
		t.Errorf("another organisation: %v, %v", found, err)
	}
	r.must(m.End(want.Key))
	if _, found, err := m.Load(want.Key); found || err != nil {
		t.Errorf("after the end: %v, %v", found, err)
	}
}

// Whoever cannot open the file counts in memory only, as without one.
func TestAFileThatCannotBeOpened(t *testing.T) {
	for name, spoil := range map[string]func(path string) error{
		"a newer version": func(path string) error {
			f, err := Open(path, "test")
			if err != nil {
				return err
			}
			_, err = f.db.Exec("PRAGMA user_version = 99")
			return errors.Join(err, f.Close())
		},
		"no database":    func(path string) error { return os.WriteFile(path, []byte("this is no database at all"), 0o600) },
		"another mode":   func(path string) error { return errors.Join(os.WriteFile(path, nil, 0o600), os.Chmod(path, 0o644)) },
		"an open folder": func(path string) error { return os.Chmod(filepath.Dir(path), 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "usage.db")
			if err := errors.Join(os.Chmod(dir, 0o700), spoil(path)); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if f, err := Open(path, "test"); err == nil {
				_ = f.Close()
				t.Fatal("it was opened")
			}
			if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
				t.Error("it was changed")
			}
		})
	}
}

// Totals of a tool with crashes, failed writes and repeats at any place. No sum is ever too
// high, and a day that says it is complete has what a daemon that never stopped would have.
func TestRandomCrashesNeverCountTwice(t *testing.T) {
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			random := mathrand.New(mathrand.NewPCG(seed, 1))
			r := newRig(t, "codex")
			used, truth := int64(0), map[string]int64{}
			check := func(step int) {
				t.Helper()
				for day, d := range r.days() {
					if d.complete && d.tokens != truth[day] {
						t.Fatalf("step %d: %s says %d and is complete, but %d were used", step, day, d.tokens, truth[day])
					}
				}
				if sum := r.sum().tokens; sum > used {
					t.Fatalf("step %d: %d are reported of %d", step, sum, used)
				}
			}
			for step := range 40 {
				clear(r.fail)
				// What is read while nobody can tell whose yes holds does not count.
				blind := seed%2 == 1
				if name := []string{"", "", "save", "deliver", "clear", "binding"}[random.IntN(6)]; name != "" && (name != "binding" || blind) {
					r.fail[name] = errors.New("the disk is full")
				}
				if random.IntN(5) == 0 {
					r.dieAfter = []string{"binding", "save", "deliver", "clear"}[random.IntN(4)]
				}
				r.pass(time.Duration(random.IntN(180)) * time.Minute)
				n := random.Int64N(50)
				used += n
				err := r.total(used)
				truth[r.now.Format(time.DateOnly)] += n
				if err != nil && random.IntN(2) == 0 { // The tool sends it again.
					clear(r.fail)
					r.now = r.now.Add(-time.Second)
					err = r.total(used)
				}
				if r.dead || err != nil && random.IntN(3) == 0 {
					clear(r.fail)
					r.must(r.restart())
				}
				if err == nil {
					check(step)
				}
			}
			clear(r.fail)
			r.dieAfter = ""
			used++
			r.must(r.total(used))
			truth[r.now.Format(time.DateOnly)]++
			check(-1)
			if sum := r.sum(); sum.tokens != used && (seed%2 == 0 || sum.complete) {
				t.Errorf("%+v is reported of %d", sum, used)
			}
		})
	}
}
