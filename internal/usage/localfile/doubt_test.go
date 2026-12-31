package localfile

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// percents are those of the limits in the queue, in order.
func (r *rig) percents() (out []float64) {
	r.t.Helper()
	r.must(r.account.Query("SELECT body FROM usage_outbox WHERE org = ?", []any{org}, func(row sqlitefile.Row) error {
		var body outbox.Body
		err := json.Unmarshal([]byte(row.Text(0)), &body)
		if percent, ok := body.Attributes["limit.used_percent"].(float64); ok {
			out = append(out, percent)
		}
		return err
	}))
	slices.Sort(out)
	return out
}

// reads takes a limit of a conversation, and names says at a moment whose that is.
func (r *rig) reads(conversation string, percent float64) error {
	r.pass(time.Second)
	return r.tracker.Line(r.session, usagetest.ClaudeLine(conversation, percent, time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)))
}

func (r *rig) names(conversation, account string, at time.Time) error {
	return r.tracker.Metrics(r.session, usagetest.Claude(usagetest.Point{Session: conversation, Account: account, Kind: "input", Count: 1, Start: at, End: at}))
}

// A reading whose account is in doubt goes, also when the memory has it already. The other
// one stays, and so does a newer one of the same conversation.
func TestADoubtTakesBackWhatIsStored(t *testing.T) {
	for name, c := range map[string]struct {
		around func(r *rig, doubt func() error) // what happens when the doubt comes
		again  bool                             // the session goes on
		file   bool                             // it needs one
	}{
		"nothing fails": {func(r *rig, doubt func() error) { r.must(doubt()) }, true, false},
		"it cannot be stored": {func(r *rig, doubt func() error) {
			r.fail["save"] = errFull
			if doubt() == nil {
				r.t.Error("no error")
			}
			_ = r.tracker.Flush()
			if got := r.percents(); len(got) != 0 || !r.tracker.Held() {
				r.t.Errorf("%v before the memory has it, held: %v", got, r.tracker.Held())
			}
			clear(r.fail)
		}, true, false},
		"the sign-in cannot be read": {func(r *rig, doubt func() error) {
			r.fail["binding"] = errFull
			_ = doubt()
			clear(r.fail)
		}, true, false},
		"the sign-in ended": {func(r *rig, doubt func() error) {
			r.must(store.EndUsage(r.account, org))
			r.ended = true
			_ = doubt()
			r.signIn()
			r.must(r.apply())
		}, false, false},
		"after a start": {func(r *rig, doubt func() error) {
			r.pass(time.Second)
			r.fail["deliver"] = errFull
			r.open()
			r.must(r.tracker.Resume(r.session))
			_ = doubt()
			clear(r.fail)
		}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			everyMemory(t, "claude", func(t *testing.T, r *rig) {
				if c.file && r.ram {
					return
				}
				r.must(r.reads("x", 64))
				r.must(r.reads("y", 30))
				r.pass(time.Second)
				named := r.now
				r.refuse("INSERT", true)
				for _, conversation := range []string{"x", "y"} {
					if r.names(conversation, "the-company", named) == nil {
						t.Fatal("no error")
					}
				}
				r.refuse("INSERT", false)
				c.around(r, func() error { return r.names("x", "another", named) })
				r.must(r.tracker.Flush())
				if got := r.percents(); !slices.Equal(got, []float64{30}) {
					t.Errorf("%v after a flush", got)
				}
				want := []float64{30}
				if c.again {
					r.must(r.reads("x", 70)) // The first name after the doubt is not sure for it.
					r.pass(time.Second)
					r.must(r.names("x", "the-company", r.now))
					_ = r.reads("x", 71)
					r.pass(time.Second)
					r.must(r.names("x", "the-company", r.now))
					want = append(want, 71)
				}
				r.tracker.End(r.session)
				r.must(r.tracker.Flush())
				if got := r.percents(); !slices.Equal(got, want) {
					t.Errorf("%v at the end, want %v", got, want)
				}
				r.waits("at the end", 0)
			})
		})
	}
}

// A start that did not count is not reported later, also when it could not be deleted.
func TestAStartThatFailedIsNotReportedLater(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.pass(48 * time.Hour)
		secret, err := r.tracker.Reserve("claude")
		r.must(err)
		r.fail["deliver"] = errFull
		r.after["save"] = func() { r.fail["save"], r.fail["clear"] = errFull, errFull }
		if r.tracker.Confirm(usage.KeyOf(secret), r.now) == nil {
			t.Fatal("no error")
		}
		delete(r.fail, "deliver")
		_ = r.tracker.Flush()
		clear(r.fail)
		r.must(r.tracker.Flush())
		events, err := store.LatestUsageEvents(r.account, org, 1000)
		r.must(err)
		if len(events) != 1 { // that of the first session
			t.Errorf("%d events", len(events))
		}
		r.waits("after it", 0)
	})
}
