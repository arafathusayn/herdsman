package usage

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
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
	// clockStep is how far the clock can go ahead before a session notes it, and
	// clockMargin is that and what nobody noticed.
	clockStep   = time.Second / 2
	clockMargin = time.Second
)

// session is one session of a tool, from its start to its end.
type session struct {
	State
	tool Tool

	heard atomic.Bool // the tool sent something
	stuck atomic.Bool // the last try to write it or to hand its reports over failed

	mu    sync.Mutex
	begun bool // it is confirmed, and its reports go out
	over  bool // it has ended, and takes nothing more in
	gone  bool // only its deletion is left, and it is not written any more
	lost  bool // numbers are lost, and the memory has no note of it yet
	// rules are the present settings, for what is observed now.
	rules Rules
	// unsaved says that State has something that the memory does not have.
	unsaved bool
	held    map[string]map[string]held // the newest reading of each limit
	ready   map[string]Event           // the readings whose account is known, by the conversation and the id of the event
	// doubts and left are of the message that is read now: what it says about the accounts
	// of limits that the memory can have, and the days of its numbers that do not count.
	doubts doubts
	left   []string

	// resumed is when a daemon that began anew took the session up again, and before is
	// when the last one wrote it. Both are zero for a session of this daemon.
	resumed, before time.Time
}

type held struct {
	limit Limit
	at    time.Time
	rules Rules // of its moment, narrowed by each change since then
}

// named is the account that the numbers of one message name for a conversation.
type named struct {
	id     string // empty when numbers of one moment named two
	at     time.Time
	counts bool // the number does, and so can give a reading its account
}

// use is a number that counts.
type use struct {
	about string // the account; empty when the tool names none
	kind  Kind
	count int64
	plan  string
	at    time.Time
}

// newSession makes every session: a new one, and one that is read or deleted later, of
// which only the key is known.
func newSession(state State, tool Tool) *session {
	state.fill()
	return &session{State: state, tool: tool, held: map[string]map[string]held{}, ready: map[string]Event{}}
}

// resume takes up a session that an earlier daemon wrote. What that one had to hand
// over is in the memory by itself, because no state is written without it. Nobody saw
// what was used in between, so the days of that are not complete. Under another yes, only
// what begins from now on counts.
func (s *session) resume(by Binding, rules Rules, now time.Time, elapsed time.Duration) {
	for _, d := range s.Days {
		d.Waiting = false
	}
	s.begun, s.unsaved, s.resumed, s.before = true, true, now, s.Written
	s.heard.Store(true) // Nobody knows whether it did.
	s.follow(rules)
	if by.Series != s.Series {
		s.Since = s.latest(elapsed)
		s.under(by.Series)
	}
	if len(s.Outputs) == 0 { // A conversation shows by itself what was missed.
		s.gap(s.before, now)
	}
	s.add(nil)
}

// see notes how far the time of day is ahead of the elapsed time, which nobody can set.
// A step of half a second is noted, so that a clock that only drifts writes nothing.
func (s *session) see(now time.Time, elapsed time.Duration) {
	if origin := now.Round(0).UTC().Add(-elapsed); origin.Sub(s.Origin) > clockStep {
		s.Origin, s.unsaved = origin, true
	}
}

// latest is a time of day that no work before now can have shown, also when the clock was
// ahead then and was set back since. What a tool dates later began after now.
func (s *session) latest(elapsed time.Duration) time.Time {
	at := s.Origin.Add(elapsed + clockMargin)
	// The clock can have been ahead for a moment in which nobody looked.
	past := func(dated time.Time) {
		if !dated.Before(at) {
			at = dated.Add(1)
		}
	}
	for _, c := range s.Counters {
		past(c.End)
	}
	for _, end := range s.Intervals {
		past(end)
	}
	for _, o := range s.Outputs {
		past(o.At)
	}
	return at
}

// follow makes what the session holds fit the rules. What waits for the outbox
// can be about an account that has another owner now.
func (s *session) follow(rules Rules) {
	s.rules = rules
	for _, limits := range s.held {
		for name, h := range limits {
			h.rules = Meet(h.rules, rules)
			limits[name] = h
		}
	}
	for id, e := range s.ready {
		e.To = rules.still(e.To)
		s.ready[id] = e
	}
	for _, d := range s.Days {
		if to := rules.still(d.To); len(to) < len(d.To) {
			d.To, s.unsaved = to, true
		}
	}
	for _, account := range slices.Concat(rules.Accounts, rules.Others) {
		if name := about(aboutPersonal, account); !s.Companies[name] {
			s.Companies[name], s.unsaved = true, true
		}
	}
	if !rules.reports(s.Service) {
		// It can be reported again before the session's next message.
		s.forgetDays()
		clear(s.ready)
		clear(s.held)
	}
	maps.DeleteFunc(s.ready, func(_ string, e Event) bool { return !rules.Allow(e.About) })
	for date, d := range s.Days {
		if !rules.Allow(slices.Collect(maps.Keys(d.About))) {
			delete(s.Days, date) // The accounts of a total cannot be told apart.
			s.Missed[date], s.unsaved = true, true
			s.Again[date]++
		}
	}
}

// read takes a report in, and returns the use in it that is personal.
func (s *session) read(report Report, now time.Time) []use {
	fresh, lost, late := s.fresh(report.Numbers, now)
	s.label(fresh, late, now)
	s.hold(report, now)
	personal := func(numbers []Number) (out []use) {
		for _, n := range numbers {
			whose := ""
			if s.tool.NamesAccount() {
				account := s.Service + ":" + n.Account
				whose = about(aboutPersonal, account)
				if n.Account == "" || s.Companies[whose] {
					continue
				}
			}
			at := n.End
			if at.Before(s.Started.Add(-time.Minute)) || at.After(now.Add(time.Minute)) {
				at = now // the clock of the tool cannot be right
			}
			out = append(out, use{about: whose, kind: n.Kind, count: n.Count, plan: n.Plan, at: at})
		}
		return out
	}
	out := personal(lost)
	s.miss(out)
	for _, u := range out {
		if date := u.at.Format(time.DateOnly); !slices.Contains(s.left, date) {
			s.left = append(s.left, date)
		}
	}
	return append(personal(fresh), s.call(report, now)...)
}

// tell notes a loss for the numbers of this message that do not count, when their day has
// no total that could say it. The person's yes and what does count are known by now.
func (s *session) tell() {
	for _, date := range s.left {
		if s.Series != "" && s.Days[date] == nil {
			s.lost, s.unsaved = true, true
		}
	}
	s.left = nil
}

// miss remembers that use did not reach the days.
func (s *session) miss(lost []use) {
	for _, u := range lost {
		s.incomplete(u.at.Format(time.DateOnly))
	}
}

// incomplete marks a day, unless it is marked already.
func (s *session) incomplete(date string) {
	if d := s.Days[date]; s.Missed[date] || d != nil && d.Missed {
		return
	}
	s.Missed[date], s.unsaved = true, true
}

// fresh returns what the numbers add to what was seen of their counters, and the
// numbers of which nobody can tell. late are those of them that surely did not come before:
// they show an account all the same.
func (s *session) fresh(numbers []Number, now time.Time) (out, lost, late []Number) {
	for _, n := range numbers {
		if n.Running {
			last, known := s.Counters[n.Counter]
			switch {
			case !known && len(s.Counters) >= maxCounters:
				lost = append(lost, n)
				continue
			case known && !n.End.After(last.End):
				continue // The later total has it.
			}
			back := known && n.Start.Equal(last.Start) && n.Count < last.Count
			next := Counter{Start: n.Start, End: n.End, Count: n.Count}
			if back {
				next.Count = last.Count // The way back up would count again.
			}
			s.Counters[n.Counter], s.unsaved = next, true
			seen := n.Start
			if known {
				seen = last.End
			}
			if !s.resumed.IsZero() && !seen.After(s.resumed) {
				s.gap(s.before, earlier(n.End, now)) // Nobody knows on which of the days it was.
			}
			began := n.Start
			if known && n.Start.Equal(last.Start) {
				began = last.End
				n.Count -= last.Count
			}
			if back || began.Before(s.Since) {
				lost, late = append(lost, n), append(late, n)
				continue
			}
			out = append(out, n)
			continue
		}
		interval := fmt.Sprintf("%s/%d", n.Counter, n.End.UnixNano())
		if _, seen := s.Intervals[interval]; seen {
			continue
		}
		if !n.End.After(s.Horizon) {
			lost = append(lost, n) // It can have been counted.
			continue
		}
		s.Intervals[interval], s.unsaved = n.End, true
		if n.Start.Before(s.Since) {
			lost, late = append(lost, n), append(late, n)
			continue
		}
		out = append(out, n)
	}
	if len(s.Intervals) > maxIntervals {
		ends := slices.SortedFunc(maps.Values(s.Intervals), time.Time.Compare)
		s.Horizon = ends[len(ends)/2]
		maps.DeleteFunc(s.Intervals, func(_ string, end time.Time) bool { return !end.After(s.Horizon) })
	}
	return out, lost, late
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// label learns the accounts that new numbers name. A held reading belongs to the
// account when a number from after it says so, and no other account was in use
// since the last one. A lost reading is fine and a wrong label is not. The late numbers
// show that an account was in use, and give no reading to it.
func (s *session) label(numbers, late []Number, now time.Time) {
	if !s.tool.NamesAccount() {
		return
	}
	newest, plans, mixed := map[string]named{}, map[string]string{}, map[string]bool{}
	for i, n := range slices.Concat(numbers, late) {
		if n.Session == "" || n.Account == "" {
			continue
		}
		// Another account up to the moment that named the one of a limit: that is not sure.
		name := digest("conversation", n.Session)
		if last, known := s.Accounts[name]; known && !n.End.After(last.At) && (last.ID != digest("account", n.Account) || n.End.Before(last.From)) {
			if s.doubts == nil {
				s.doubts = doubts{}
			}
			s.doubts.add(Origin{Session: s.Key, Conversation: name}, doubt{about(aboutCompany, s.Service+":"+n.Account), n.End.UnixNano()})
		}
		before, ok := newest[n.Session]
		other := ok && before.id != n.Account
		mixed[n.Session] = mixed[n.Session] || other
		switch {
		case !ok || n.End.After(before.at):
			newest[n.Session], plans[n.Session] = named{id: n.Account, at: n.End, counts: i < len(numbers)}, n.Plan
		case other && n.End.Equal(before.at):
			newest[n.Session] = named{at: n.End}
		}
	}
	maps.DeleteFunc(s.ready, func(_ string, e Event) bool {
		hit := s.doubts.hit(e)
		s.lost = s.lost || hit && e.Origin.Replaced
		return hit
	})
	for id, found := range newest {
		name, who := digest("conversation", id), ""
		if found.id != "" {
			who = digest("account", found.id)
		}
		before, known := s.Accounts[name]
		if known && found.at.Before(before.At) {
			if mixed[id] || who != before.ID {
				delete(s.held, id) // They were used in turns.
			}
			continue
		}
		if known && found.at.Equal(before.At) && who != before.ID {
			who = ""
		}
		if !known && len(s.Accounts) >= maxAccounts {
			delete(s.held, id) // A change of the account would not be noticed.
			continue
		}
		from, other := before.From, mixed[id] || who == "" || known && before.ID != who
		if !known || other {
			from = found.at.UTC()
		}
		s.Accounts[name], s.unsaved = Account{ID: who, At: found.at.UTC(), From: from}, true
		if other {
			delete(s.held, id)
			continue
		}
		for limit, h := range s.held[id] {
			if !found.counts || !found.at.After(h.at) {
				continue
			}
			delete(s.held[id], limit)
			if now.Sub(h.at) > holdLimits || !h.rules.company(s.Service, found.id) {
				continue
			}
			e := limitEvent(s.Person, s.Service, found.id, plans[id], h.limit)
			e.To, e.Origin = h.rules.Endpoints, Origin{Session: s.Key, Conversation: name, By: found.at.UnixNano()}
			if old, there := s.ready[name+e.ID]; there {
				e = e.over(old)
			} else if len(s.ready) >= maxReady {
				s.lost = true
				continue
			}
			s.ready[name+e.ID] = e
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
			limits[name] = held{limit: l, at: now, rules: s.rules}
		}
	}
}

// call counts the last call of a conversation once.
func (s *session) call(report Report, now time.Time) []use {
	c := report.Call
	// After another yes nobody can tell a call of now from one that was used before it and
	// comes late: a call has no time.
	if c == nil || report.Session == "" || !s.Since.IsZero() {
		return nil
	}
	id := digest("conversation", report.Session)
	before, known := s.Outputs[id]
	if !known {
		// A new conversation shows itself before its first call, with nothing used.
		// Any other is one that is resumed, whose last call is old, or one whose
		// messages before this did not arrive. Nobody can tell, so the call does not
		// count, and the days are not complete.
		if len(s.Outputs) < maxConversations {
			s.Outputs[id], s.unsaved = Output{Tokens: c.Output, At: now}, true
		}
		if c.Output > 0 {
			s.gap(s.Started, now)
		}
		return nil
	}
	if c.Last == nil || c.Output <= before.Tokens {
		return nil // the same call again, or a message that came late
	}
	s.Outputs[id], s.unsaved = Output{Tokens: c.Output, At: now}, true
	if c.Output-before.Tokens != c.Last[KindOutput] {
		s.gap(before.At, now)
	}
	var out []use
	for _, kind := range slices.Sorted(maps.Keys(c.Last)) {
		out = append(out, use{kind: kind, count: c.Last[kind], plan: c.Plan, at: now})
	}
	return out
}

// gap says that use on any of these days can be missing.
func (s *session) gap(from, to time.Time) {
	for day := from.Truncate(24 * time.Hour); !day.After(to); day = day.Add(24 * time.Hour) {
		s.incomplete(day.Format(time.DateOnly))
	}
}

// add counts personal use on the day that it was, in UTC.
func (s *session) add(used []use) {
	s.unsaved = s.unsaved || len(used) > 0
	for _, u := range used {
		date := u.at.Format(time.DateOnly)
		d := s.Days[date]
		if d == nil {
			d = &Day{Counts: map[Kind]int64{}, About: map[string]bool{}}
			s.Days[date] = d
		}
		if u.about != "" && !d.About[u.about] {
			if len(d.About) >= maxAccounts {
				d.Missed, d.Waiting = true, true
				continue // Nobody could tell later that it is in the total.
			}
			d.About[u.about] = true
		}
		d.Counts[u.kind] += u.count
		d.Waiting, d.To = true, s.rules.Endpoints
		if u.at.After(d.Last) {
			d.Last = u.at
		}
		d.Plan = cmp.Or(u.plan, d.Plan)
	}
	// A day without any number has nothing to be incomplete.
	for date := range s.Missed {
		if d := s.Days[date]; d != nil {
			d.Missed, d.Waiting, s.unsaved = true, true, true
			delete(s.Missed, date)
		}
	}
}

// under goes on with the consent of now. Totals of another one are not in it, even
// when nothing came in while there was none.
func (s *session) under(series string) {
	switch {
	case series == "":
		s.forgetDays()
	case s.Series != "" && s.Series != series:
		clear(s.Days)
		s.Part++
	}
	s.unsaved = s.unsaved || s.Series != series
	s.Series = series
}

// forgetDays is for a person who does not track their own use. What was used
// before they switch it on is not reported after it, and what comes after it
// does not replace what was reported before.
func (s *session) forgetDays() {
	if len(s.Days) == 0 && len(s.Missed) == 0 {
		return
	}
	s.unsaved = true
	clear(s.Days)
	clear(s.Missed)
	s.Part++
}

func (s *session) waiting() bool {
	if len(s.ready) > 0 {
		return true
	}
	for date, d := range s.Days {
		if d.Waiting || s.Missed[date] {
			return true
		}
	}
	return false
}

// open says whether there is something to write or to hand over.
func (s *session) open() bool { return s.unsaved || s.stuck.Load() || s.waiting() }

// handover has all that waits, under the binding that it was made under.
func (s *session) handover() Handover {
	return Handover{Service: s.Service, Binding: Binding{Person: s.Person, Series: s.Series}, Events: s.events()}
}

// events gives what waits. The total of a day replaces the one before it, because
// the event has the same id.
func (s *session) events() []Event {
	var out []Event
	for _, id := range slices.Sorted(maps.Keys(s.ready)) {
		out = append(out, s.ready[id])
	}
	for _, date := range slices.Sorted(maps.Keys(s.Days)) {
		d := s.Days[date]
		if !d.Waiting {
			continue
		}
		attributes := map[string]any{"service": s.Service, "account.kind": "personal", "day": date, "tokens.complete": !d.Missed}
		if d.Plan != "" {
			attributes["plan"] = d.Plan
		}
		for kind, count := range d.Counts {
			attributes["tokens."+string(kind)] = count
		}
		e := newEvent(EventTokens, d.Last, attributes, s.Person, s.Service, s.ID, date, fmt.Sprintf("%d.%d", s.Part, s.Again[date]))
		e.About, e.Service, e.Personal, e.To = slices.Sorted(maps.Keys(d.About)), s.Service, true, d.To
		e.Origin.Session = s.Key
		out = append(out, e)
	}
	return out
}

func (s *session) delivered() {
	clear(s.ready)
	for _, d := range s.Days {
		d.Waiting = false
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
	e := newEvent(EventLimit, l.Observed.UTC().Truncate(time.Hour), attributes, who, service, digest("account", account), l.Name, l.Window.String(), reset, used, l.State)
	e.About, e.Service = []string{about(aboutCompany, service+":"+account)}, service
	return e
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
