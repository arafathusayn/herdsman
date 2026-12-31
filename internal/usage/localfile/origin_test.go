package localfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// shown are the limits in the queue: the hour of each, and its address.
func (r *rig) shown() (out []string) {
	r.t.Helper()
	r.must(r.account.Query("SELECT body, endpoint FROM usage_outbox WHERE org = ?", []any{org}, func(row sqlitefile.Row) error {
		var body outbox.Body
		err := json.Unmarshal([]byte(row.Text(0)), &body)
		if body.Name == usage.EventLimit {
			out = append(out, body.Time.Format("15:04 ")+row.Text(1))
		}
		return err
	}))
	slices.Sort(out)
	return out
}

func (r *rig) wantShown(what string, want ...string) {
	r.t.Helper()
	if got := r.shown(); !slices.Equal(got, want) {
		r.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func (r *rig) wantLoss(want bool) {
	r.t.Helper()
	since, err := r.tracker.Lost()
	r.must(err)
	if since.IsZero() == want {
		r.t.Errorf("a loss is noted: %v, want %v", !want, want)
	}
}

// begin starts another session of Claude Code, and goes on with it.
func (r *rig) begin() {
	r.t.Helper()
	var err error
	r.session, err = usagetest.Begin(r.tracker, "claude", r.now)
	r.must(err)
}

// named takes a limit of 64 percent and names the company for it a second later. It returns
// when that was.
func (r *rig) named(conversation string) time.Time {
	_ = r.reads(conversation, 64)
	r.pass(time.Second)
	_ = r.names(conversation, "the-company", r.now)
	return r.now
}

// free lets everything through and tries again what waits.
func (r *rig) free() {
	r.t.Helper()
	clear(r.fail)
	r.must(r.tracker.Flush())
	r.waits("with every write", 0)
}

// Two conversations read the same limit, one of them for one address more. What is taken
// back of it goes at both, and the other one stays.
func TestADoubtReachesEachAddress(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.must(r.reads("y", 64))
		r.rules.Endpoints = []string{address, later}
		r.must(r.apply())
		r.fail["deliver"] = errFull
		at := r.named("x")
		r.pass(time.Second)
		_ = r.names("y", "the-company", r.now)
		r.waits("x for two addresses and y for one", 3)
		_ = r.names("x", "another", at)
		r.free()
		r.wantShown("without x", "23:00 "+address)
		r.wantLoss(false)
	})
}

// Two sessions read the same limit in two hours, and the later one is over. A doubt about
// one of them leaves the other with its own hour.
func TestADoubtLeavesAnotherSession(t *testing.T) {
	for doubt, want := range map[string]string{"the older": "00:00 ", "the newer": "23:00 "} {
		t.Run(doubt, func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				r.fail["deliver"] = errFull
				older := r.session
				at := r.named("x")
				delete(r.fail, "deliver")
				r.pass(time.Hour)
				r.begin()
				r.wantShown("before")
				r.fail["deliver"] = errFull
				if doubt == "the older" {
					r.named("y")
					r.tracker.End(r.session)
					r.session = older
				} else {
					at = r.named("y")
				}
				r.waits("both", 2)
				conversation := map[string]string{"the older": "x", "the newer": "y"}[doubt]
				_ = r.names(conversation, "another", at)
				r.free()
				r.wantShown("after a doubt about "+doubt, want+address)
				r.wantLoss(false)
			})
		})
	}
}

// Two conversations of one session read the same limit in two hours. The session hands both
// over and picks none, because the one it picked could still be taken back.
func TestASessionPicksNoHour(t *testing.T) {
	for name, c := range map[string]struct {
		disputed bool
		want     []string
	}{
		"nobody disputes": {false, []string{"00:00 " + address, "00:00 " + later, "23:00 " + address, "23:00 " + later}},
		"x is disputed":   {true, []string{"23:00 " + address, "23:00 " + later}},
	} {
		for _, together := range []bool{false, true} {
			t.Run(fmt.Sprint(name, ", named together: ", together), func(t *testing.T) {
				everyMemory(t, "claude", func(t *testing.T, r *rig) {
					r.rules.Endpoints = []string{address, later}
					r.must(r.apply())
					secret, err := r.tracker.Reserve("claude")
					r.must(err)
					r.session = usage.KeyOf(secret)
					r.pass(59*time.Minute - r.now.Sub(r.now.Truncate(time.Hour)))
					r.must(r.reads("y", 64))
					r.pass(2 * time.Minute)
					r.must(r.reads("x", 64))
					r.pass(time.Minute)
					at := r.now
					point := func(conversation string) usagetest.Point {
						return usagetest.Point{Session: conversation, Account: "the-company", Kind: "input", Count: 1, Start: at, End: r.now}
					}
					if together {
						r.must(r.tracker.Metrics(r.session, usagetest.Claude(point("x"), point("y"))))
					} else {
						r.must(r.tracker.Metrics(r.session, usagetest.Claude(point("x"))))
						r.pass(time.Second)
						r.must(r.tracker.Metrics(r.session, usagetest.Claude(point("y"))))
					}
					if c.disputed {
						r.must(r.names("x", "another", at))
					}
					r.handed = nil
					r.must(r.tracker.Confirm(r.session, r.now))
					var got []string
					for _, e := range r.handed {
						for _, to := range e.To {
							if e.Name == usage.EventLimit {
								got = append(got, e.Time.Format("15:04 ")+to)
							}
						}
					}
					if slices.Sort(got); !slices.Equal(got, c.want) {
						t.Errorf("%q, want %q", got, c.want)
					}
				})
			})
		}
	}
}

// A number that came before says nothing new, also when another account is in use by now.
func TestARepeatIsNoDoubt(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.pass(time.Second)
		first := r.now
		r.must(r.names("x", "another", first))
		r.pass(time.Second)
		r.must(r.names("x", "the-company", r.now))
		r.must(r.reads("x", 64))
		r.must(r.names("x", "another", first)) // Nor does it take the reading that has no name yet.
		r.fail["deliver"] = errFull
		r.pass(time.Second)
		_ = r.names("x", "the-company", r.now)
		_ = r.names("x", "another", first)
		r.free()
		r.wantShown("after a repeat", "23:00 "+address)
	})
}

// A running total that went back is not remembered, so the same one again shows nothing.
func TestARepeatedTotalThatWentBackIsNoDoubt(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		start := r.now
		total := func(account string, count int64, end time.Time) error {
			raw := usagetest.Claude(usagetest.Point{Session: "x", Account: account, Kind: "input", Count: count, Start: start, End: end})
			return r.tracker.Metrics(r.session, bytes.Replace(raw, []byte(`"aggregationTemporality":1`), []byte(`"aggregationTemporality":2`), 1))
		}
		r.pass(time.Second)
		r.must(total("another", 9, r.now))
		r.pass(time.Second)
		back := r.now
		r.must(total("another", 5, back))
		r.pass(time.Second)
		r.must(r.names("x", "the-company", r.now))
		r.fail["deliver"] = errFull
		r.named("x")
		_ = total("another", 5, back)
		r.free()
		r.wantShown("after the repeat", "23:00 "+address)
	})
}

// goneBack is a conversation in which another account and the company each have a running
// total. The one of the other account goes back.
func goneBack(r *rig) (total func(account string, count int64, end time.Time) error) {
	start := r.now
	total = func(account string, count int64, end time.Time) error {
		return r.running("x", account, count, start, end)
	}
	r.pass(time.Second)
	r.must(total("another", 9, r.now))
	r.pass(time.Second)
	r.must(total("the-company", 1, r.now))
	return total
}

// running sends a running total of Claude Code.
func (r *rig) running(conversation, account string, count int64, start, end time.Time) error {
	return r.tracker.Metrics(r.session, cumulative(usagetest.Point{Session: conversation, Account: account, Kind: "input", Count: count, Start: start, End: end}))
}

func cumulative(points ...usagetest.Point) []byte {
	return bytes.Replace(usagetest.Claude(points...), []byte(`"aggregationTemporality":1`), []byte(`"aggregationTemporality":2`), 1)
}

// The first time that a running total goes back, nobody knows what was used, and still it
// says whose account was in use.
func TestATotalThatGoesBackShowsItsAccount(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint("late: ", late), func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				r.must(r.box.Withdraw("claude"))
				total := goneBack(r)
				r.must(r.reads("x", 64))
				r.pass(time.Second)
				back := r.now
				if !late {
					r.must(total("another", 5, back))
				}
				r.pass(time.Second)
				if late {
					r.fail["deliver"] = errFull
				}
				_ = total("the-company", 2, r.now)
				if late {
					r.waits("before", 1)
					_ = total("another", 5, back)
				}
				r.free()
				r.wantShown("the account changed")
			})
		})
	}
}

// One request can name both accounts and be older than the last number. The newest one in it
// is of the account in use, and still the other one was in use after the reading.
func TestARequestOfTwoAccountsThatComesLate(t *testing.T) {
	for _, count := range []int64{5, 10} {
		for _, first := range []string{"another", "the-company"} {
			t.Run(fmt.Sprint(count, ", first ", first), func(t *testing.T) {
				everyMemory(t, "claude", func(t *testing.T, r *rig) {
					r.must(r.box.Withdraw("claude"))
					start := r.now
					total := func(account, kind string, count int64, seconds int) usagetest.Point {
						return usagetest.Point{Session: "x", Account: account, Kind: kind, Count: count, Start: start, End: start.Add(time.Duration(seconds) * time.Second)}
					}
					send := func(points ...usagetest.Point) error { return r.tracker.Metrics(r.session, cumulative(points...)) }
					r.must(send(total("another", "input", 9, 1)))
					r.must(send(total("the-company", "input", 9, 2)))
					r.pass(2 * time.Second)
					r.must(r.reads("x", 64))
					r.fail["deliver"] = errFull
					r.pass(5 * time.Second)
					_ = send(total("the-company", "input", 5, 6)) // It went back, so it names no limit.
					both := []usagetest.Point{total("another", "input", count, 4), total("the-company", "output", 1, 5)}
					if first == "the-company" {
						slices.Reverse(both)
					}
					_ = send(both...)
					_ = send(total("the-company", "input", 10, 7))
					r.free()
					r.wantShown("the account changed")
				})
			})
		}
	}
}

// The same total that went back shows nothing the second time, also after a start.
func TestATotalThatWentBackComesAgain(t *testing.T) {
	for _, start := range []bool{false, true} {
		t.Run(fmt.Sprint("a start: ", start), func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				if start && r.ram {
					return
				}
				total := goneBack(r)
				r.pass(time.Second)
				back := r.now
				r.must(total("another", 5, back))
				r.pass(time.Second)
				r.must(total("the-company", 2, r.now))
				r.fail["deliver"] = errFull
				r.must(r.reads("x", 64))
				r.pass(time.Second)
				_ = total("the-company", 3, r.now)
				if start {
					r.pass(time.Second)
					r.open()
					r.must(r.tracker.Resume(r.session))
				}
				_ = total("another", 5, back)
				r.free()
				r.wantShown("after the repeat", "23:00 "+address)
			})
		})
	}
}

// A total that goes back is the first number after a pause. The days of the pause are not
// complete, and the next number cannot tell that any more.
func TestATotalThatGoesBackAfterAPause(t *testing.T) {
	r := newRig(t, "codex")
	r.must(r.total(9))
	r.must(r.restart())
	r.pass(48 * time.Hour)
	r.must(r.total(5))
	r.must(r.total(11))
	between := r.now.Add(-24 * time.Hour)
	r.must(r.tracker.Metrics(r.session, usagetest.Codex(2, usagetest.Point{Session: "the-next", Kind: "total", Count: 3, Start: between.Add(-time.Minute), End: between})))
	r.must(r.tracker.Flush())
	if got := r.days(); got["2026-12-27"] != (total{9, false}) || got["2026-12-28"] != (total{3, false}) || got["2026-12-29"] != (total{2, false}) {
		t.Errorf("%+v", got)
	}
}

// A number of a clock that is ahead came before the reading. The same one again is no
// number from after it.
func TestARepeatNamesNoAccount(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.pass(time.Second)
		ahead := r.now.Add(3 * time.Second)
		r.must(r.names("x", "the-company", ahead))
		r.must(r.reads("x", 64))
		r.must(r.names("x", "the-company", ahead))
		r.wantShown("after a repeat")
		r.pass(5 * time.Second)
		r.must(r.names("x", "the-company", r.now))
		r.wantShown("after a new number", "23:00 "+address)
	})
}

// The state keeps since when an account is in use. So a late number of that account still
// reaches a limit of the one before it.
func TestADoubtAfterAnAccountCameBack(t *testing.T) {
	for _, start := range []bool{false, true} {
		everyMemory(t, "claude", func(t *testing.T, r *rig) {
			if start && r.ram {
				return
			}
			r.pass(time.Second)
			r.must(r.names("x", "another", r.now))
			r.pass(time.Second)
			r.must(r.names("x", "the-company", r.now))
			r.fail["deliver"] = errFull
			at := r.named("x")
			for range 2 { // The second one is no change.
				r.pass(time.Second)
				_ = r.names("x", "another", r.now)
			}
			if start {
				r.pass(time.Second)
				r.open()
				r.must(r.tracker.Resume(r.session))
			}
			r.waits("the limit and the use of the other account", 2)
			_ = r.names("x", "another", at)
			r.free()
			r.wantShown("after the doubt")
		})
	}
}

// Under another yes, use that began before it does not count. It still says whose account
// was in use, and gives no reading to it.
func TestUseThatDoesNotCountShowsItsAccount(t *testing.T) {
	r := newRig(t, "claude")
	r.pass(time.Second)
	r.must(r.names("x", "the-company", r.now))
	before := r.now
	r.another("claude")
	r.must(r.restart())
	r.pass(time.Minute)
	crossing := func(account string, end time.Time) error {
		return r.tracker.Metrics(r.session, usagetest.Claude(usagetest.Point{Session: "x", Account: account, Kind: "input", Count: 1, Start: before, End: end}))
	}
	r.must(r.reads("x", 64))
	r.pass(time.Second)
	r.must(crossing("the-company", r.now))
	r.wantShown("named by use that does not count")
	r.fail["deliver"] = errFull
	r.pass(time.Second)
	at := r.now
	_ = r.names("x", "the-company", at)
	r.waits("named", 1)
	_ = crossing("another", at)
	r.free()
	r.wantShown("after the doubt")
}

// The same report twice was sure from the first number on. Another one that took its place
// is not, and then the first is lost and somebody has to know.
func TestAReadingThatGaveItsPlaceAway(t *testing.T) {
	for how, step := range map[string]string{"stored": "deliver", "not stored": "save", "a start between": "deliver"} {
		for name, c := range map[string]struct {
			between time.Duration
			lost    bool
		}{"the same report": {time.Minute, false}, "another hour": {time.Hour, true}} {
			t.Run(name+", "+how, func(t *testing.T) {
				everyMemory(t, "claude", func(t *testing.T, r *rig) {
					if how == "a start between" && r.ram {
						return
					}
					r.fail[step] = errFull
					r.named("x")
					r.pass(c.between)
					if how == "a start between" { // Only the file has the first one then.
						r.open()
						r.must(r.tracker.Resume(r.session))
					}
					at := r.named("x")
					_ = r.names("x", "another", at)
					r.free()
					if c.lost {
						r.wantShown("nothing is sure")
					} else {
						r.wantShown("the first one", "23:00 "+address)
					}
					r.wantLoss(c.lost)
				})
			})
		}
	}
}

// The memory keeps the first number that named an account, and a session can hand the same
// report over with a later one.
func TestAClearOfTheSameReportWithALaterNumber(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		report := func(by int64) usage.Handover {
			return usage.Handover{Service: "claude", Events: []usage.Event{{ID: "one", Name: usage.EventLimit, Time: r.now, To: []string{address}, Origin: usage.Origin{Session: r.session, Conversation: "x", By: by}}}}
		}
		for by := range int64(2) {
			r.must(r.memory.Save([]usage.Record{{Handover: report(by)}}, nil))
		}
		r.waits("saved twice", 1)
		r.must(r.memory.Clear(report(1)))
		r.waits("cleared", 0)
	})
}

// A doubt of before the confirmation is over with it: nothing was stored then.
func TestADoubtBeforeTheConfirmation(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		secret, err := r.tracker.Reserve("claude")
		r.must(err)
		r.session = usage.KeyOf(secret)
		at := r.named("x")
		r.must(r.names("x", "another", at))
		if r.tracker.Held() {
			t.Error("the memory owes something")
		}
		r.must(r.tracker.Confirm(r.session, r.now))
		r.wantShown("after it")
		r.pass(time.Second)
		r.must(r.names("x", "the-company", r.now))
		r.named("x")
		r.wantShown("a reading of later", "23:00 "+address)
	})
}

// A start that did not count takes only its own activity back.
func TestAFailedStartLeavesAnotherOne(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.fail["clear"] = errFull
		r.begin() // It is reported, and the memory still has it.
		clear(r.fail)
		r.waits("the first", 1)
		secret, err := r.tracker.Reserve("claude")
		r.must(err)
		r.fail["deliver"] = errFull
		if r.tracker.Confirm(usage.KeyOf(secret), r.now) == nil {
			t.Fatal("no error")
		}
		r.waits("still the first", 1)
	})
}

// Numbers that are left out are a loss that this computer notes, when no total of their day
// can say it.
func TestNumbersThatAreLeftOut(t *testing.T) {
	const day = 12 * time.Hour
	for name, c := range map[string]struct {
		do   func(r *rig)
		lost bool
	}{
		"after a start under another yes": {func(r *rig) {
			r.another("codex")
			r.must(r.restart())
			r.must(r.total(7))
		}, true},
		"with a total of the same day": {func(r *rig) {
			r.another("codex")
			r.must(r.restart())
			r.pass(time.Minute)
			start := r.now
			r.pass(time.Second)
			r.must(r.tracker.Metrics(r.session, usagetest.Codex(2,
				usagetest.Point{Session: "the-conversation", Kind: "total", Count: 7, Start: time.Date(2026, 12, 27, 22, 59, 0, 0, time.UTC), End: r.now},
				usagetest.Point{Session: "the-next", Kind: "total", Count: 2, Start: start, End: r.now, Extra: map[string]string{"n": "2"}})))
			if got := r.days()["2026-12-28"]; got != (total{2, false}) {
				r.t.Errorf("%+v", got)
			}
		}, false},
		"without a yes": {func(r *rig) {
			r.must(r.box.Withdraw("codex"))
			r.must(r.restart())
			r.must(r.total(2))
		}, false},
		"only a start": {func(r *rig) {
			r.must(r.restart())
			r.must(r.tracker.Flush())
		}, false},
		"on a day that a pause marked": {func(r *rig) {
			start := r.now
			r.pass(time.Second)
			many := make([]usagetest.Point, 4096) // The session follows no other total after them.
			for i := range many {
				many[i] = usagetest.Point{Session: fmt.Sprint(i), Kind: "total", Count: 1, Start: start, End: r.now}
			}
			r.must(r.tracker.Metrics(r.session, usagetest.Codex(2, many...)))
			r.must(r.restart())
			r.pass(4 * day)
			r.must(r.total(4)) // The day between has a mark, and no total that shows it.
			r.wantLoss(false)
			r.must(r.tracker.Metrics(r.session, usagetest.Codex(2, usagetest.Point{Session: "the-next", Kind: "total", Count: 2, Start: start, End: r.now.Add(-2 * day)})))
		}, true},
		"another yes takes the total away": {func(r *rig) {
			r.another("codex")
			r.must(r.total(2)) // It went back.
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "codex")
			r.pass(day)
			r.must(r.total(3))
			c.do(r)
			r.wantLoss(c.lost)
		})
	}
}
