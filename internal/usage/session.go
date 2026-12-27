package usage

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

const (
	// holdLimits is how long a reading waits for the account it belongs to.
	holdLimits = 10 * time.Minute
	// What one session can make the tracker remember.
	maxAccounts      = 256
	maxHeld          = 256
	maxReady         = 256
	maxCounters      = 4096
	maxIntervals     = 8192
	maxConversations = 256
)

// session is one session of a tool, from its start to its end.
type session struct {
	service string
	tool    Tool
	person  Person
	id      string // a digest of the secret, for the ids of events
	started time.Time

	mu sync.Mutex
	// The tool can open more than one session of its own, one after another.
	accounts map[string]account         // the account of each, as last reported
	held     map[string]map[string]held // the newest reading of each limit
	ready    map[string]Event           // the readings whose account is known, by the id of the event

	counters  map[string]Number    // the last number of each running total
	intervals map[string]time.Time // the end of each interval that was counted
	horizon   time.Time            // intervals up to here are no longer all remembered
	outputs   map[string]int64     // the output of each conversation that shows its calls

	days map[string]*day
	part int  // goes up when days are forgotten, for the ids of events
	lost bool // some use did not reach the days
}

type account struct {
	id string
	at time.Time // the end of the newest number that named it
}

type held struct {
	limit Limit
	at    time.Time
}

type day struct {
	counts  map[Kind]int64
	plan    string
	last    time.Time
	missed  bool
	waiting bool // not in the outbox yet
}

// use is a number that counts, with what was missed before it.
type use struct {
	kind   Kind
	count  int64
	plan   string
	at     time.Time
	missed bool
}

func newSession(service, id string, tool Tool, now time.Time) *session {
	return &session{
		service: service, tool: tool, id: id, started: now,
		accounts: map[string]account{}, held: map[string]map[string]held{}, ready: map[string]Event{},
		counters: map[string]Number{}, intervals: map[string]time.Time{}, outputs: map[string]int64{}, days: map[string]*day{},
	}
}

// read takes a report in, and returns the use in it that is personal.
func (s *session) read(report Report, rules Rules, now time.Time) []use {
	fresh := s.fresh(report.Numbers)
	s.label(fresh, rules, now)
	s.hold(report, now)
	var out []use
	for _, n := range fresh {
		if s.tool.NamesAccount() && (n.Account == "" || rules.company(s.service, n.Account)) {
			continue
		}
		at := n.End
		if at.Before(s.started.Add(-time.Minute)) || at.After(now.Add(time.Minute)) {
			at = now // the clock of the tool cannot be right
		}
		out = append(out, use{kind: n.Kind, count: n.Count, plan: n.Plan, at: at})
	}
	return append(out, s.call(report, now)...)
}

// fresh returns what the numbers add to what was seen of their counters.
func (s *session) fresh(numbers []Number) []Number {
	var out []Number
	for _, n := range numbers {
		if n.Running {
			last, known := s.counters[n.Counter]
			switch {
			case !known && len(s.counters) >= maxCounters:
				s.lost = true
				continue
			case known && !n.End.After(last.End):
				continue // The later total has it.
			}
			s.counters[n.Counter] = n
			if known && n.Start.Equal(last.Start) {
				n.Count = max(0, n.Count-last.Count)
			}
			out = append(out, n)
			continue
		}
		interval := fmt.Sprintf("%s/%d/%d", n.Counter, n.Start.UnixNano(), n.End.UnixNano())
		if _, seen := s.intervals[interval]; seen {
			continue
		}
		if !n.End.After(s.horizon) {
			s.lost = true // Nobody can tell whether it was counted.
			continue
		}
		s.intervals[interval] = n.End
		out = append(out, n)
	}
	if len(s.intervals) > maxIntervals {
		ends := slices.SortedFunc(maps.Values(s.intervals), time.Time.Compare)
		s.horizon = ends[len(ends)/2]
		maps.DeleteFunc(s.intervals, func(_ string, end time.Time) bool { return !end.After(s.horizon) })
	}
	return out
}

// label learns the accounts that new numbers name. A held reading belongs to the
// account when a number from after it says so, and no other account was in use
// since the last one. A lost reading is fine and a wrong label is not.
func (s *session) label(numbers []Number, rules Rules, now time.Time) {
	if !s.tool.NamesAccount() {
		return
	}
	newest, plans, mixed := map[string]account{}, map[string]string{}, map[string]bool{}
	for _, n := range numbers {
		if n.Session == "" || n.Account == "" {
			continue
		}
		before, ok := newest[n.Session]
		mixed[n.Session] = mixed[n.Session] || ok && before.id != n.Account
		if !ok || n.End.After(before.at) {
			newest[n.Session], plans[n.Session] = account{id: n.Account, at: n.End}, n.Plan
		}
	}
	for id, found := range newest {
		before, known := s.accounts[id]
		if known && found.at.Before(before.at) {
			if found.id != before.id {
				delete(s.held, id) // They were used in turns.
			}
			continue
		}
		if !known && len(s.accounts) >= maxAccounts {
			delete(s.held, id) // A change of the account would not be noticed.
			continue
		}
		s.accounts[id] = found
		if mixed[id] || known && before.id != found.id {
			delete(s.held, id)
			continue
		}
		for name, h := range s.held[id] {
			if found.at.Before(h.at) {
				continue
			}
			delete(s.held[id], name)
			if now.Sub(h.at) > holdLimits || !rules.company(s.service, found.id) {
				continue
			}
			e := limitEvent(s.person, s.service, found.id, plans[id], h.limit)
			if _, there := s.ready[e.ID]; there || len(s.ready) < maxReady {
				s.ready[e.ID] = e
			}
		}
	}
}

// hold keeps the newest reading of each limit until numbers name the account.
func (s *session) hold(report Report, now time.Time) {
	for id, limits := range s.held {
		maps.DeleteFunc(limits, func(_ string, h held) bool { return now.Sub(h.at) > holdLimits })
		if len(limits) == 0 {
			delete(s.held, id)
		}
	}
	if !s.tool.NamesAccount() || report.Session == "" {
		return
	}
	limits := s.held[report.Session]
	for _, l := range report.Limits {
		if limits == nil {
			if len(s.held) >= maxHeld {
				return
			}
			limits = map[string]held{}
			s.held[report.Session] = limits
		}
		name := l.Name + "/" + l.Window.String()
		if l.Name == "" {
			if len(limits) > 0 {
				continue // No limits this time says less than the ones that are held.
			}
		} else {
			maps.DeleteFunc(limits, func(_ string, h held) bool { return h.limit.Name == "" })
		}
		if _, there := limits[name]; there || len(limits) < maxHeld {
			limits[name] = held{limit: l, at: now}
		}
	}
}

// call counts the last call of a conversation once.
func (s *session) call(report Report, now time.Time) []use {
	c, id := report.Call, report.Session
	if c == nil || id == "" {
		return nil
	}
	before, known := s.outputs[id]
	if !known {
		// A new conversation shows itself before its first call, with nothing
		// used. One that is resumed shows its last call, which is old.
		if len(s.outputs) < maxConversations {
			s.outputs[id] = c.Output
		}
		return nil
	}
	if c.Last == nil || c.Output <= before {
		return nil // the same call again, or a message that came late
	}
	s.outputs[id] = c.Output
	missed := c.Output-before != c.Last[KindOutput]
	var out []use
	for _, kind := range slices.Sorted(maps.Keys(c.Last)) {
		out = append(out, use{kind: kind, count: c.Last[kind], plan: c.Plan, at: now, missed: missed})
	}
	return out
}

// add counts personal use on the day that it was, in UTC.
func (s *session) add(used []use, now time.Time) {
	for _, u := range used {
		date := u.at.Format(time.DateOnly)
		d := s.days[date]
		if d == nil {
			d = &day{counts: map[Kind]int64{}}
			s.days[date] = d
		}
		d.counts[u.kind] += u.count
		d.missed = d.missed || u.missed || s.lost
		d.waiting = true
		if u.at.After(d.last) {
			d.last = u.at
		}
		d.plan = cmp.Or(u.plan, d.plan)
	}
	if len(used) > 0 {
		s.lost = false
	}
	// A counter sends its numbers within minutes, so earlier days are complete.
	oldest := now.Add(-48 * time.Hour).Format(time.DateOnly)
	maps.DeleteFunc(s.days, func(date string, d *day) bool { return date < oldest && !d.waiting })
}

// forgetDays is for a person who does not track their own use. What was used
// before they switch it on is not reported after it, and what comes after it
// does not replace what was reported before.
func (s *session) forgetDays() {
	clear(s.days)
	s.part++
	s.lost = false
}

func (s *session) waiting() bool {
	if len(s.ready) > 0 {
		return true
	}
	for _, d := range s.days {
		if d.waiting {
			return true
		}
	}
	return false
}

// events gives what waits. The total of a day replaces the one before it, because
// the event has the same id.
func (s *session) events() []Event {
	var out []Event
	for _, id := range slices.Sorted(maps.Keys(s.ready)) {
		out = append(out, s.ready[id])
	}
	for _, date := range slices.Sorted(maps.Keys(s.days)) {
		d := s.days[date]
		if !d.waiting {
			continue
		}
		attributes := map[string]any{"service": s.service, "account.kind": "personal", "day": date, "tokens.complete": !d.missed}
		if d.plan != "" {
			attributes["plan"] = d.plan
		}
		for kind, count := range d.counts {
			attributes["tokens."+string(kind)] = count
		}
		out = append(out, newEvent(EventTokens, d.last, attributes, s.person, s.service, s.id, date, fmt.Sprint(s.part)))
	}
	return out
}

func (s *session) delivered() {
	clear(s.ready)
	for _, d := range s.days {
		d.waiting = false
	}
}

func limitEvent(who Person, service, account, plan string, l Limit) Event {
	attributes := map[string]any{"service": service, "account.kind": "company", "limit.state": l.State}
	if plan = cmp.Or(plan, l.Plan); plan != "" {
		attributes["plan"] = plan
	}
	if l.Name != "" {
		attributes["limit.name"] = l.Name
	}
	if l.Window > 0 {
		attributes["limit.window_seconds"] = int64(l.Window / time.Second)
	}
	used, reset := "", ""
	if l.Used != nil {
		attributes["limit.used_percent"] = *l.Used
		used = fmt.Sprint(*l.Used)
	}
	if l.ResetsAt != nil {
		reset = l.ResetsAt.Format(time.RFC3339Nano)
		attributes["limit.resets_at"] = reset
	}
	// The hour, and not the moment, or a reading that does not change would be
	// another event each time.
	return newEvent(EventLimit, l.Observed.UTC().Truncate(time.Hour), attributes, who, service, digest("account", account), l.Name, l.Window.String(), reset, used, l.State)
}

// newEvent names an event by the facts that make it one of its own.
func newEvent(name string, at time.Time, attributes map[string]any, who Person, facts ...string) Event {
	id := digest(append([]string{name, who.Issuer, who.Subject}, facts...)...)
	if attributes == nil {
		attributes = map[string]any{}
	}
	attributes["event.id"] = id
	return Event{ID: id, Name: name, Time: at, Attributes: attributes}
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
