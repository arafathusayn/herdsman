package localfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	mathrand "math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// reading is a limit whose account was named, so it has to be reported.
type reading struct {
	session               usage.SessionKey
	conversation, percent int
	hour                  string
	to                    []string  // without the addresses that were taken out since
	by                    time.Time // the end of the number that named its account
	doubted               bool
}

// talk is what a session heard about the account of a conversation.
type talk struct {
	account string    // empty when numbers of one moment named two
	at      time.Time // the newest end that was heard, zero before the first
	began   time.Time // when its running totals did
	seen    map[string]bool
	totals  map[string]number // the newest one of each counter, with the highest count
	open    *reading          // the newest one, while nobody named its account
	since   time.Time         // when it was read
}

// number is a point of a request. A running one is a total since the start of the talk.
type number struct {
	account, kind string
	running       bool
	count         int64
	end           time.Time
}

func (n number) counter() string { return n.account + "/" + n.kind }

// alike is a life in which readings have the same event id: two sessions with two
// conversations each, two percentages and one reset.
type alike struct {
	*rig
	random   *mathrand.Rand
	ids      [2]usage.SessionKey
	talks    [2][2]talk
	readings []*reading // since the last check
	old      map[string]bool
	personal bool // the person tracks their own use
	unknown  bool // a total of a person went back, and that can be a loss too
	log      []string
}

func (a *alike) note(format string, args ...any) { a.log = append(a.log, fmt.Sprintf(format, args...)) }

// request sends numbers of a conversation in one message, and keeps what is new in them:
// a number that can be a repeat says nothing.
func (a *alike) request(session, conversation int, numbers ...number) {
	talk := &a.talks[session][conversation]
	var deltas, totals []usagetest.Point
	var fresh []number
	counts := map[time.Time]bool{} // the ends of those that say how much was used
	for _, n := range numbers {
		p := usagetest.Point{Session: fmt.Sprint(conversation), Account: n.account, Kind: n.kind, Count: n.count, Start: n.end, End: n.end}
		if n.running {
			p.Start = talk.began
			totals = append(totals, p)
			last, known := talk.totals[n.counter()]
			if known && !n.end.After(last.end) {
				continue
			}
			back := n.count < last.count
			counts[n.end] = counts[n.end] || !back
			a.unknown = a.unknown || back && n.account != "the-company"
			n.count = max(n.count, last.count)
			talk.totals[n.counter()] = n
		} else {
			deltas = append(deltas, p)
			if name := n.counter() + n.end.String(); talk.seen[name] {
				continue
			} else {
				talk.seen[name] = true
			}
			counts[n.end] = true
		}
		fresh = append(fresh, n)
	}
	a.session = a.ids[session]
	err := a.tracker.Metrics(a.session, together(deltas, totals))
	if bad := new(usage.BadMessageError); errors.As(err, &bad) {
		a.t.Fatal(err)
	}
	a.note("%d/%d at %s: %v", session, conversation, a.now.Format(time.TimeOnly), err)
	for _, n := range numbers {
		a.note("    %s, a total: %v, %d at %s", n.counter(), n.running, n.count, n.end.Format("15:04:05.000"))
	}
	if len(fresh) > 0 {
		a.hear(session, conversation, fresh, counts)
	}
}

// together is one request with deltas and running totals.
func together(deltas, totals []usagetest.Point) []byte {
	type request struct {
		Resources []json.RawMessage `json:"resourceMetrics"`
	}
	all := request{}
	for _, raw := range [][]byte{usagetest.Claude(deltas...), cumulative(totals...)} {
		one := request{}
		if err := json.Unmarshal(raw, &one); err != nil {
			panic(err)
		}
		all.Resources = append(all.Resources, one.Resources...)
	}
	raw, err := json.Marshal(all)
	if err != nil {
		panic(err)
	}
	return raw
}

// hear takes the new numbers of a message in. Any that names another account takes each
// limit along that was named at that moment or later, and the one that has no name yet.
func (a *alike) hear(session, conversation int, fresh []number, counts map[time.Time]bool) {
	talk := &a.talks[session][conversation]
	others, newest, account := false, time.Time{}, ""
	for _, n := range fresh {
		if n.account != "the-company" {
			others = true
			for _, r := range a.readings {
				if r.session == a.ids[session] && r.conversation == conversation && !n.end.After(r.by) {
					r.doubted = true
				}
			}
		}
		switch {
		case n.end.After(newest):
			newest, account = n.end, n.account
		case n.end.Equal(newest) && n.account != account:
			account = ""
		}
	}
	company := talk.at.IsZero() || talk.account == "the-company"
	switch r := talk.open; {
	case r == nil:
	case others || !company:
		talk.open = nil
	case !newest.Before(talk.at) && newest.After(talk.since) && counts[newest]:
		talk.open = nil
		if a.now.Sub(talk.since) <= 10*time.Minute {
			r.by = newest
			a.readings = append(a.readings, r)
		}
	}
	switch {
	case newest.After(talk.at):
		talk.account, talk.at = account, newest
	case newest.Equal(talk.at) && account != talk.account:
		talk.account = ""
	}
}

// some are one to four numbers of one account or two, around the moments that count.
func (a *alike) some(session, conversation int) []number {
	talk := &a.talks[session][conversation]
	moments := []time.Time{a.now}
	if !talk.at.IsZero() {
		moments = append(moments, talk.at)
	}
	for _, r := range a.readings {
		if r.session == a.ids[session] && r.conversation == conversation {
			moments = append(moments, r.by)
		}
	}
	accounts := [][]string{{"the-company"}, {"the-company"}, {"the-company", "another"}, {"the-company", "another"}, {"another", "a-third"}}[a.random.IntN(5)]
	out := make([]number, 1+a.random.IntN(4))
	for i := range out {
		out[i] = number{
			account: accounts[a.random.IntN(len(accounts))], kind: []string{"input", "output"}[a.random.IntN(2)],
			running: a.random.IntN(5) > 0, count: []int64{1, 5, 9}[a.random.IntN(3)],
			end: moments[a.random.IntN(len(moments))].Add(time.Duration(a.random.IntN(7)-4) * time.Second / 2),
		}
		if out[i].end.Before(talk.began) {
			out[i].end = talk.began // An end before the start refuses the whole request.
		}
	}
	return out
}

// read takes a limit. What comes before a number names the company can change everything.
func (a *alike) read(session, conversation int) {
	talk := &a.talks[session][conversation]
	a.pass(time.Second)
	r := &reading{session: a.ids[session], conversation: conversation, percent: 64 + a.random.IntN(2), hour: a.now.Format("02 15"), to: a.rules.Endpoints}
	_ = a.tracker.Line(a.ids[session], usagetest.ClaudeLine(fmt.Sprint(conversation), float64(r.percent), time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)))
	a.note("%d/%d reads %d at %s", session, conversation, r.percent, a.now.Format(time.TimeOnly))
	talk.open, talk.since = r, a.now
	if a.random.IntN(5) == 0 {
		a.pass(time.Second)
		a.settings()
	}
	for range max(0, a.random.IntN(6)-2) {
		a.pass(time.Second)
		numbers := a.some(session, conversation)
		if a.random.IntN(2) == 0 { // All of them are from before the newest number, which can be one that went back.
			a.request(session, conversation, number{account: "the-company", kind: "input", running: true, count: 1, end: a.now.Add(time.Second)})
			for i := range numbers {
				numbers[i].end = a.now.Add(-time.Duration(a.random.IntN(4)) * time.Second / 4)
			}
		}
		a.request(session, conversation, numbers...)
	}
	a.pass(time.Second)
	a.request(session, conversation, number{account: "the-company", kind: "input", count: 1, end: a.now})
}

func (a *alike) still(to []string) []string {
	return slices.DeleteFunc(slices.Clone(to), func(to string) bool { return !slices.Contains(a.rules.Endpoints, to) })
}

func (a *alike) settings() {
	rules := a.rules
	rules.Endpoints = [][]string{{address}, {later}, {address, later}}[a.random.IntN(3)]
	err := a.use(rules)
	for _, r := range a.readings {
		r.to = a.still(r.to)
	}
	for i := range a.talks {
		for _, talk := range a.talks[i] {
			if talk.open != nil {
				talk.open.to = a.still(talk.open.to)
			}
		}
	}
	maps.DeleteFunc(a.old, func(place string, _ bool) bool { // Its queue is deleted.
		return !slices.ContainsFunc(rules.Endpoints, func(to string) bool { return strings.Contains(place, to) })
	})
	a.note("the addresses are %v: %v", rules.Endpoints, err)
}

func (a *alike) step() {
	session, conversation := a.random.IntN(2), a.random.IntN(2)
	switch n := a.random.IntN(20); {
	case n < 8:
		a.read(session, conversation)
	case n < 14:
		a.pass(time.Second)
		a.request(session, conversation, a.some(session, conversation)...)
	case n < 16:
		a.pass(time.Duration(1+a.random.IntN(70)) * time.Minute)
	case n < 17:
		a.settings()
	case n < 18:
		if a.fail["save"] != nil {
			delete(a.fail, "save")
		} else {
			a.fail["save"] = errFull
		}
		a.note("a save fails: %v", a.fail["save"] != nil)
	case n < 19:
		a.start()
	default: // The tool ends, and another one starts.
		a.tracker.End(a.ids[session])
		a.note("the end of %d", session)
		a.another(session)
	}
}

func (a *alike) another(session int) {
	failing := a.fail
	a.fail = map[string]error{}
	a.must(a.apply())
	a.begin()
	a.fail = failing
	a.ids[session], a.talks[session] = a.session, [2]talk{}
	for i := range a.talks[session] {
		a.talks[session][i] = talk{began: a.now, seen: map[string]bool{}, totals: map[string]number{}}
		// A total has to be high before it can go back.
		a.request(session, i, number{account: "the-company", kind: "input", running: true, count: 9, end: a.now})
	}
}

// start is one of the daemon, when the file has everything.
func (a *alike) start() {
	if a.ram {
		return
	}
	delete(a.fail, "save")
	a.must(a.apply())
	_ = a.tracker.Flush()
	a.pass(time.Second)
	a.open()
	for _, id := range a.ids {
		a.must(a.tracker.Resume(id))
	}
	for i := range a.talks {
		for j := range a.talks[i] {
			a.talks[i][j].open = nil // A reading without an account is not stored.
		}
	}
	a.note("a start")
}

// check lets everything through. It returns false after a loss, which hides the next one.
func (a *alike) check() bool {
	a.note("a check")
	clear(a.fail)
	a.must(a.apply())
	a.free()
	sure := map[string]bool{}
	got := map[string]bool{}
	a.must(a.account.Query("SELECT json_extract(CAST(body AS TEXT), '$.time'), json_extract(CAST(body AS TEXT), '$.attributes.\"limit.used_percent\"'), endpoint FROM usage_outbox WHERE org = ? AND body LIKE '%limit.used_percent%'", []any{org}, func(row sqlitefile.Row) error {
		at, err := time.Parse(time.RFC3339Nano, row.Text(0))
		place := fmt.Sprintf("%s %s", row.Text(1), row.Text(2))
		got[place], got[place+at.Format(" 02 15")] = true, true
		return err
	}))
	allowed := a.unknown && a.personal
	for i, r := range a.readings {
		for _, to := range r.to {
			if !r.doubted {
				sure[fmt.Sprintf("%d %s %s", r.percent, to, r.hour)] = true
			}
		}
		for _, next := range a.readings[i+1:] {
			// The one before can be in doubt too, and then the note is one too many.
			allowed = allowed || next.doubted && next.session == r.session && next.conversation == r.conversation && next.percent == r.percent
		}
	}
	for place := range a.old {
		if len(place) > len("64 "+address) {
			sure[place] = true // It was, and the queue still has it or a newer one.
		}
	}
	since, err := a.tracker.Lost()
	a.must(err)
	for place := range got {
		if len(place) > len("64 "+address) && !sure[place] {
			a.t.Errorf("%s is reported, and its account is not sure", place)
		}
	}
	const limit = len("64 " + address) // and then the hour
	for other := range sure {
		for place := range got { // In whatever order they came, the queue has the newest hour.
			if since.IsZero() && len(place) > limit && place[:limit] == other[:limit] && place < other {
				a.t.Errorf("%s is reported, and %s is newer", place, other)
			}
		}
	}
	for _, r := range a.readings {
		for _, to := range r.to {
			if place := fmt.Sprintf("%d %s", r.percent, to); !r.doubted && !got[place] && since.IsZero() {
				a.t.Errorf("%s of %s is not reported, and nothing says so", place, r.hour)
			}
		}
	}
	if !since.IsZero() && !allowed {
		a.t.Error("a loss is noted, and nothing is lost")
	}
	a.old, a.readings, a.unknown = got, nil, false
	a.fail["deliver"] = errFull
	return since.IsZero()
}

func TestWhateverReadingsAreAlike(t *testing.T) {
	first, seeds := lives()
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := newRig(t, "claude")
			if r.ram = seed%2 == 1; r.ram {
				r.open()
			}
			a := &alike{rig: r, random: mathrand.New(mathrand.NewPCG(seed, 3)), old: map[string]bool{}, personal: seed%4 < 2}
			if !a.personal {
				a.must(a.box.Withdraw("claude"))
			}
			a.another(0)
			a.another(1)
			a.fail["deliver"] = errFull
			for n := range 60 {
				if a.step(); n%20 == 19 && !a.check() {
					break
				}
			}
			if t.Failed() {
				for _, line := range a.log {
					t.Log(line)
				}
			}
		})
	}
}
