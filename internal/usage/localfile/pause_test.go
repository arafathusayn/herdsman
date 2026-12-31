package localfile

import (
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// limits counts the limits in the queue, by address.
func (r *rig) limits() map[string]int {
	r.t.Helper()
	events, err := store.LatestUsageEvents(r.account, org, 1000)
	r.must(err)
	out := map[string]int{}
	for _, e := range events {
		if strings.Contains(string(e.Body), usage.EventLimit) {
			out[e.Queue.Endpoint]++
		}
	}
	return out
}

// A reading waits for the name of its account, and the settings can change meanwhile.
func TestAReadingIsForTheSettingsOfItsMoment(t *testing.T) {
	for name, change := range map[string]func(before usage.Rules, r *rig){
		"another address": func(_ usage.Rules, r *rig) {
			now := r.rules
			now.Endpoints = []string{"https://b.example"}
			r.must(r.use(now))
		},
		"away and back": func(_ usage.Rules, r *rig) { r.awayAndBack() },
		"the account": func(before usage.Rules, r *rig) {
			now := before
			now.Others = []string{"claude:the-company"}
			r.must(r.use(now))
			r.must(r.use(before))
		},
	} {
		t.Run(name, func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				r.must(r.tracker.Line(r.session, usagetest.ClaudeLine("the-conversation", 42, r.now.Add(time.Hour))))
				change(r.rules, r)
				r.pass(time.Second)
				r.must(r.tracker.Metrics(r.session, usagetest.Claude(usagetest.Point{Session: "the-conversation", Account: "the-company", Kind: "input", Count: 1, Start: r.now, End: r.now.Add(time.Millisecond)})))
				if got := r.limits(); len(got) != 0 {
					t.Errorf("the old reading waits for %v", got)
				}
			})
		})
	}
}

// Nothing of it takes a report back. What waits is there after it, or a note of a loss.
func TestAPauseLosesNothing(t *testing.T) {
	again := func(r *rig) {
		r.signIn()
		r.must(r.apply())
	}
	for name, pause := range map[string]func(r *rig){
		"off":     func(r *rig) { r.how = "off"; r.must(r.use(r.rules)); r.how = ""; r.must(r.use(r.rules)) },
		"no file": func(r *rig) { r.how = "missing"; r.must(r.use(r.rules)); r.how = ""; r.must(r.use(r.rules)) },
		"the sign-in ended": func(r *rig) {
			r.must(store.EndUsage(r.account, org))
			r.ended = true
			r.must(r.apply())
			again(r)
		},
		"another yes": func(r *rig) { r.another("claude") },
	} {
		t.Run(name, func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				if name == "another yes" {
					r.agree("claude")
				}
				r.refuse("INSERT", true)
				if r.limit(10) == nil {
					t.Fatal("no error")
				}
				r.tracker.End(r.session)
				r.refuse("INSERT", false)
				pause(r)
				r.must(r.tracker.Flush())
				if got := r.limits(); got[address] != 1 && !r.foundLoss() {
					t.Errorf("%v limits wait, and nothing says so", got)
				}
			})
		})
	}
}

// A pause ends a session, also when its last state cannot be stored.
func TestAPauseKeepsWhatIsNotStored(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.fail["save"] = errFull
		if r.limit(10) == nil {
			t.Fatal("no error")
		}
		r.how = "off"
		_ = r.use(r.rules)
		clear(r.fail)
		r.how = ""
		r.must(r.use(r.rules))
		r.must(r.tracker.Flush())
		if got := r.limits(); got[address] != 1 || r.tracker.Held() {
			t.Errorf("%v, held: %v", got, r.tracker.Held())
		}
		if _, err := r.tracker.Reserve("claude"); err != nil {
			t.Errorf("the next session: %v", err)
		}
	})
}

// So does the end of its tool.
func TestAnEndKeepsWhatIsNotStored(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.fail["save"] = errFull
		if r.limit(10) == nil {
			t.Fatal("no error")
		}
		r.tracker.End(r.session)
		clear(r.fail)
		r.must(r.tracker.Flush())
		if got := r.limits(); got[address] != 1 || r.tracker.Held() {
			t.Errorf("%v, held: %v", got, r.tracker.Held())
		}
	})
}

// The first message after the end of a sign-in can come before the daemon looks at it.
func TestAMessageAfterTheSignInKeepsWhatIsNotStored(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.fail["save"] = errFull
		if r.limit(10) == nil {
			t.Fatal("no error")
		}
		clear(r.fail)
		r.must(store.EndUsage(r.account, org))
		r.ended = true
		r.must(r.tracker.Line(r.session, []byte("{}")))
		r.signIn()
		r.must(r.apply())
		r.must(r.tracker.Flush())
		if got := r.limits(); got[address] != 1 || r.tracker.Known(r.session) {
			t.Errorf("%v, known: %v", got, r.tracker.Known(r.session))
		}
	})
}

// Only what waited when the address was gone loses it. A reading after that keeps it, also
// when nothing could follow either of the settings, nor the ones after them.
func TestAReportBetweenTwoChangesThatAreOwed(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.must(r.limit(10))
		before, away, others := r.rules, r.rules, r.rules
		away.Endpoints, others.Others = []string{later}, []string{"codex:nobody"}
		r.fail["queue"], r.fail["save"] = errFull, errFull
		_, _ = r.use(away), r.use(before)
		r.pass(time.Second)
		_ = r.limit(20)
		_ = r.use(others)
		clear(r.fail)
		r.must(r.apply())
		r.must(r.tracker.Flush())
		events, err := store.LatestUsageEvents(r.account, org, 1000)
		r.must(err)
		var got []string
		for _, e := range events {
			if body := string(e.Body); strings.Contains(body, usage.EventLimit) {
				_, percent, _ := strings.Cut(body, `"limit.used_percent":`)
				got = append(got, e.Queue.Endpoint+" "+percent[:2])
			}
		}
		if len(got) != 1 || got[0] != address+" 20" {
			t.Errorf("%q", got)
		}
	})
}

// The purge of a sign-out waits for a message that is under way, and a sign-in waits for
// the purge. So the rest of the message brings nothing back for the same person.
func TestAMessageThatIsLateAfterASignOut(t *testing.T) {
	for _, step := range []string{"binding", "save", "deliver", "clear"} {
		t.Run(step, func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				r.refuse("INSERT", true)
				if r.limit(10) == nil {
					t.Fatal("no error")
				}
				r.refuse("INSERT", false)
				purged := make(chan struct{})
				r.after[step] = func() {
					r.must(store.SignOutUsage(r.account, org))
					go func() { r.forget(); close(purged) }()
				}
				_ = r.limit(20)
				<-purged
				r.signIn()
				_ = r.limit(25)
				r.must(r.tracker.Flush())
				r.must(r.tracker.Drain())
				r.waits("after the sign-in", 0)
				if got := r.limits(); len(got) != 0 || r.tracker.Known(r.session) {
					t.Errorf("limits: %v, known: %v", got, r.tracker.Known(r.session))
				}
				secret, err := r.tracker.Reserve("claude")
				r.must(err)
				r.session = usage.KeyOf(secret)
				r.must(r.tracker.Confirm(r.session, r.now))
				r.must(r.limit(30))
				if got := r.limits()[address]; got != 1 {
					t.Errorf("%d limits of the next session", got)
				}
			})
		})
	}
}

// A flush knows its sessions before it visits them, and the purge comes between two visits.
func TestAPurgeDuringAFlush(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.fail["save"] = errFull
		for n := range 2 {
			if n > 0 {
				secret, err := r.tracker.Reserve("claude")
				r.must(err)
				r.session = usage.KeyOf(secret)
				delete(r.fail, "save")
				r.must(r.tracker.Confirm(r.session, r.now))
				r.fail["save"] = errFull
			}
			if r.limit(float64(10+n)) == nil {
				t.Fatal("no error")
			}
		}
		clear(r.fail)
		purged := make(chan struct{})
		r.after["deliver"] = func() {
			r.must(store.SignOutUsage(r.account, org))
			r.must(store.SignInUsage(r.account, org, store.UsagePerson{Issuer: "https://id.example.org", Subject: "ada", SignIn: "the next one", SignedIn: r.now}))
			go func() { r.forget(); close(purged) }()
			time.Sleep(50 * time.Millisecond) // It waits by then.
		}
		_ = r.tracker.Flush()
		<-purged
		r.must(r.tracker.Flush())
		if got := r.limits(); len(got) != 0 {
			t.Errorf("limits of before the sign-out: %v", got)
		}
	})
}
