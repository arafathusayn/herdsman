package localfile

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// A session that is over can still have something to write or to hand over.
func TestAChangeOfTheSettingsReachesASessionThatIsOver(t *testing.T) {
	for name, change := range map[string]func(*usage.Rules){
		"an account that moved": func(r *usage.Rules) { r.Others = []string{"claude:my-own-account"} },
		"a service that is off": func(r *usage.Rules) { r.Services = []string{"codex"} },
		"an address that went":  func(r *usage.Rules) { r.Endpoints = []string{"https://b.example"} },
	} {
		for _, failing := range []string{"save", "deliver"} { // What is over is in memory only, or pending.
			for _, back := range []bool{false, true} {
				t.Run(name+", failing: "+failing, func(t *testing.T) {
					r := newRig(t, "claude")
					r.fail[failing] = errors.New("the disk is full")
					if r.delta(40, r.now, r.now.Add(time.Second)) == nil {
						t.Fatal("no error")
					}
					r.tracker.End(r.session)
					before, now := r.rules, r.rules
					change(&now)
					_ = r.use(now)
					if back {
						_ = r.use(before)
					}
					delete(r.fail, failing)
					r.must(r.apply())
					r.tracker.Flush()
					r.want("then", total{0, true})
					r.must(r.tracker.Drain())
					r.waits("then", 0)
					r.want("at the end", total{0, true})
				})
			}
		}
	}
}

// The settings can be those of before again when the daemon starts.
func TestAChangeOfTheSettingsOutlivesTheDaemon(t *testing.T) {
	r := newRig(t, "claude")
	r.must(r.delta(40, r.now, r.now.Add(time.Second)))
	r.want("before", total{40, true})
	before, now := r.rules, r.rules
	now.Others = []string{"claude:my-own-account"}
	r.must(r.use(now))
	r.want("the account moved", total{0, true})
	r.rules = before
	r.must(r.restart())
	r.pass(time.Minute)
	r.must(r.delta(7, r.now.Add(-time.Second), r.now))
	r.want("after the start", total{0, true})
}

// The settings can change before the daemon takes the session up again.
func TestAChangeOfTheSettingsReachesASessionThatIsResumedLater(t *testing.T) {
	for name, then := range map[string]func(*rig) error{
		"it is stored":            func(r *rig) error { return r.tracker.Resume(r.session) },
		"the daemon starts again": (*rig).restart,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "claude")
			r.must(r.delta(40, r.now, r.now.Add(time.Second)))
			r.pass(time.Minute)
			r.open()
			before, now := r.rules, r.rules
			now.Others = []string{"claude:my-own-account"}
			r.must(r.use(now))
			r.must(r.use(before))
			r.must(then(r))
			r.want("then", total{0, true})
			r.must(r.delta(7, r.now.Add(-time.Second), r.now))
			r.want("after more use", total{0, true})
		})
	}
	t.Run("the change is not stored yet", func(t *testing.T) {
		r := newRig(t, "claude")
		r.must(r.delta(40, r.now, r.now.Add(time.Second)))
		r.pass(time.Minute)
		r.open()
		before, now := r.rules, r.rules
		now.Others = []string{"claude:my-own-account"}
		r.fail["save"] = errFull
		if r.use(now) == nil || r.use(before) == nil {
			t.Fatal("no error")
		}
		r.must(r.tracker.Resume(r.session))
		delete(r.fail, "save")
		r.must(r.apply())
		r.must(r.tracker.Flush())
		r.want("then", total{0, true})
	})
	t.Run("nobody saw it at the change", func(t *testing.T) {
		r := newRig(t, "codex")
		r.must(r.total(100))
		r.open()
		r.pass(26 * time.Hour)
		now := r.rules
		now.Others = []string{"claude:my-own-account"}
		r.must(r.use(now))
		r.must(r.tracker.Resume(r.session))
		r.want("the first day", total{100, false})
	})
}

// The start of a session comes before a slow look at the sign-in, and the clock of the
// computer is compared after it.
func TestASlowLookAtTheSignInHidesNoOldWork(t *testing.T) {
	r := newRig(t, "claude")
	r.after["binding"] = func() { r.pass(5 * time.Second) }
	secret, err := r.tracker.Reserve("claude")
	r.must(err)
	r.session = usage.KeyOf(secret)
	r.must(r.tracker.Confirm(r.session, r.now))
	r.pass(time.Second)
	old := r.now
	r.now = r.now.Add(-time.Hour)
	r.another("claude")
	r.must(r.restart())
	r.pass(time.Hour + 5*time.Second)
	r.must(r.delta(40, old, old.Add(100*time.Millisecond)))
	r.want("old work", total{0, true})
	r.must(r.delta(7, r.now.Add(-time.Second), r.now))
	r.want("later work", total{7, false})
}

// The first number that a session sees of a counter can hold what was used on each day
// since the last look.
func TestTheFirstTotalAfterAStartIsOfNoCertainDay(t *testing.T) {
	r := newRig(t, "codex")
	r.must(r.restart())
	r.pass(2 * time.Hour)
	r.must(r.total(130))
	r.want("the first one", total{130, false})
	r.must(r.total(140))
	r.want("the next one", total{140, false})

	r = newRig(t, "codex")
	r.must(r.restart())
	r.pass(2 * time.Hour)
	r.must(r.tracker.Metrics(r.session, usagetest.Codex(2, usagetest.Point{Kind: "total", Count: 5, Start: r.now.Add(-time.Minute), End: r.now})))
	r.want("a counter that began after the start", total{5, true})
}

func TestASessionIsRestoredOnce(t *testing.T) {
	r := newRig(t, "codex")
	r.must(r.total(100))
	r.must(r.restart()) // The day is marked by now, so another start does not report it again.
	r.pass(time.Second)
	message := func(count int64) []byte {
		return usagetest.Codex(2, usagetest.Point{Session: "the-conversation", Kind: "total", Count: count, Start: time.Date(2026, 12, 27, 22, 59, 0, 0, time.UTC), End: r.now})
	}
	r.open()
	next, second := message(130), make(chan error, 1)
	r.after["binding"] = func() { // The first one has read the file.
		go func() { second <- errors.Join(r.tracker.Resume(r.session), r.tracker.Metrics(r.session, next)) }()
		select {
		case err := <-second:
			second <- err
		case <-time.After(100 * time.Millisecond):
		}
	}
	r.must(r.tracker.Resume(r.session))
	r.must(<-second)
	r.pass(2 * time.Hour)
	r.must(r.total(150))
	if got := r.sum().tokens; got != 150 {
		t.Errorf("%d are reported of 150", got)
	}
}

func TestNoSessionIsRestoredAfterItsEnd(t *testing.T) {
	gone := func(t *testing.T, r *rig) {
		t.Helper()
		if err := r.tracker.Resume(r.session); !errors.Is(err, usage.ErrUnknown) || r.tracker.Known(r.session) {
			t.Errorf("%v, known: %v", err, r.tracker.Known(r.session))
		}
		if _, found, err := r.memory.Load(r.session); found || err != nil {
			t.Errorf("stored: %v, %v", found, err)
		}
	}
	t.Run("before", func(t *testing.T) {
		r := newRig(t, "codex")
		r.open()
		r.tracker.End(r.session)
		gone(t, r)
	})
	t.Run("meanwhile", func(t *testing.T) {
		r := newRig(t, "codex")
		r.open()
		ended := make(chan struct{})
		r.after["binding"] = func() {
			go func() { r.tracker.End(r.session); close(ended) }()
			time.Sleep(50 * time.Millisecond)
		}
		_ = r.tracker.Resume(r.session)
		<-ended
		gone(t, r)
	})
	t.Run("an end that is not written", func(t *testing.T) {
		r := newRig(t, "codex")
		r.fail["end"] = errors.New("the disk is full")
		r.tracker.End(r.session)
		if err := r.tracker.Resume(r.session); !errors.Is(err, usage.ErrUnknown) {
			t.Errorf("%v", err)
		}
		delete(r.fail, "end")
		r.tracker.Flush()
		gone(t, r)
	})
}

// Nobody has to start the daemon again for a report whose session is over.
func TestAReportOfASessionThatIsOverIsTriedAgain(t *testing.T) {
	r := newRig(t, "codex")
	r.fail["deliver"] = errors.New("the account database is busy")
	if r.total(100) == nil {
		t.Fatal("no error")
	}
	r.tracker.End(r.session)
	delete(r.fail, "deliver")
	r.tracker.Flush()
	r.want("after a while", total{100, true})
	r.waits("after a while", 0)
	if n, err := store.CountUsageEvents(r.account, store.UsageQueue{Org: org, Endpoint: address}); n != 2 || err != nil {
		t.Errorf("%d reports wait, %v", n, err)
	}
}

// Each end is about its own session. The others are tried by Flush.
func TestAnEndTriesNoOtherSession(t *testing.T) {
	r := newRig(t, "codex")
	secret, err := r.tracker.Reserve("codex")
	r.must(err)
	other := usage.KeyOf(secret)
	r.must(r.tracker.Confirm(other, r.now))
	r.fail["save"] = errors.New("the disk is full")
	if r.total(100) == nil {
		t.Fatal("no error")
	}
	r.tracker.End(r.session)
	delete(r.fail, "save")
	r.tracker.End(other)
	r.want("after another end", total{0, true})
	r.tracker.Flush()
	r.want("after a while", total{100, true})
}

// What a person decides between a stop and the next start holds for what the stop left, also
// for a report that waited.
func TestADecisionBetweenAStopAndTheNextStart(t *testing.T) {
	for name, c := range map[string]struct {
		between func(*rig)
		first   total // what is reported right after the start
		resumed error
		then    total // after a total of 130 and one of 150
	}{
		"nothing":     {func(*rig) {}, total{100, false}, nil, total{150, false}},
		"no more yes": {func(r *rig) { r.must(r.box.Withdraw("codex")) }, total{0, true}, nil, total{0, true}},
		"another yes": {func(r *rig) { r.another("codex") }, total{0, true}, nil, total{20, false}},
		"a sign-out":  {(*rig).signOut, total{0, true}, usage.ErrUnknown, total{0, true}},
		"a sign-in":   {func(r *rig) { r.signIn(); r.agree("codex") }, total{0, true}, usage.ErrUnknown, total{0, true}},
	} {
		for _, waits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, it waits: %v", name, waits), func(t *testing.T) {
				r := newRig(t, "codex")
				if waits {
					r.fail["deliver"] = errFull
				}
				if err := r.total(100); (err != nil) != waits {
					t.Fatal(err)
				}
				r.stop()
				clear(r.fail)
				if len(r.left.States) != 1 || (len(r.left.Waiting) == 1) != waits {
					t.Fatalf("the stop left %+v", r.left)
				}
				c.between(r)
				if err := r.restart(); !errors.Is(err, c.resumed) {
					t.Fatalf("the session: %v", err)
				}
				r.want("after the start", c.first)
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
