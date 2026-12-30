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
)

// session is one session of a tool, from its start to its end.
type session struct {
	key     SessionKey
	service string
	tool    Tool
	person  Person
	id      string // a digest of the secret, for the ids of events
	started time.Time

	heard atomic.Bool // the tool sent something

	mu    sync.Mutex
	begun bool // it is confirmed, and its reports go out
	// The tool can open more than one session of its own, one after another.
	accounts map[string]account         // the account of each, as last reported
	held     map[string]map[string]held // the newest reading of each limit
	ready    map[string]labelled        // the readings whose account is known, by the id of the event

	counters  map[string]Number    // the last number of each running total
	intervals map[string]time.Time // the end of each interval that was counted
	horizon   time.Time            // intervals up to here are no longer all remembered
	outputs   map[string]output    // of each conversation that shows its calls

	// companies has every account that was an organisation's at any time of this
	// session, as "service:account". None of them becomes personal in it.
	companies map[string]bool

	series string // of the consent that the days are under; empty for none
	days   map[string]*day
	part   int             // goes up when days are forgotten, for the ids of events
	again  map[string]int  // the same for one date
	missed map[string]bool // the dates of which some use did not reach the days
}

// output is what a conversation had put out at a moment.
type output struct {
	tokens int64
	at     time.Time
}

type account struct {
	id string    // empty when numbers of one moment named two
	at time.Time // the end of the newest number that named it
}

type held struct {
	limit Limit
	at    time.Time
}

// labelled is a reading that is not in the outbox yet.
type labelled struct {
	event            Event
	session, account string
	by               time.Time // the end of the number that named the account
}

type day struct {
	counts  map[Kind]int64
	about   map[string]bool // the accounts in the counts
	plan    string
	last    time.Time
	missed  bool
	waiting bool // not in the outbox yet
}

// use is a number that counts.
type use struct {
	about string // the account; empty when the tool names none
	kind  Kind
	count int64
	plan  string
	at    time.Time
}

func newSession(service, secret string, tool Tool, now time.Time) *session {
	return &session{
		key: KeyOf(secret), service: service, tool: tool, id: digest("session", secret), started: now,
		accounts: map[string]account{}, held: map[string]map[string]held{}, ready: map[string]labelled{},
		counters: map[string]Number{}, intervals: map[string]time.Time{}, outputs: map[string]output{}, days: map[string]*day{}, missed: map[string]bool{}, again: map[string]int{},
		companies: map[string]bool{},
	}
}

// follow makes what the session holds fit the rules. What waits for the outbox
// can be about an account that has another owner now.
func (s *session) follow(rules Rules) {
	for _, account := range slices.Concat(rules.Accounts, rules.Others) {
		s.companies[account] = true
	}
	if !rules.reports(s.service) {
		// It can be reported again before the session's next message.
		s.forgetDays()
		clear(s.ready)
		clear(s.held)
	}
	maps.DeleteFunc(s.ready, func(_ string, l labelled) bool { return !rules.Allow(l.event.About) })
	for date, d := range s.days {
		if !rules.Allow(slices.Collect(maps.Keys(d.about))) {
			delete(s.days, date) // The accounts of a total cannot be told apart.
			s.missed[date] = true
			s.again[date]++
		}
	}
}

// read takes a report in, and returns the use in it that is personal.
func (s *session) read(report Report, rules Rules, now time.Time) []use {
	fresh, lost := s.fresh(report.Numbers)
	s.label(fresh, rules, now)
	s.hold(report, now)
	personal := func(numbers []Number) (out []use) {
		for _, n := range numbers {
			whose := ""
			if s.tool.NamesAccount() {
				account := s.service + ":" + n.Account
				if n.Account == "" || s.companies[account] {
					continue
				}
				whose = about(aboutPersonal, account)
			}
			at := n.End
			if at.Before(s.started.Add(-time.Minute)) || at.After(now.Add(time.Minute)) {
				at = now // the clock of the tool cannot be right
			}
			out = append(out, use{about: whose, kind: n.Kind, count: n.Count, plan: n.Plan, at: at})
		}
		return out
	}
	s.miss(personal(lost))
	return append(personal(fresh), s.call(report, now)...)
}

// miss remembers that use did not reach the days.
func (s *session) miss(lost []use) {
	for _, u := range lost {
		s.missed[u.at.Format(time.DateOnly)] = true
	}
}

// fresh returns what the numbers add to what was seen of their counters, and the
// numbers of which nobody can tell.
func (s *session) fresh(numbers []Number) (out, lost []Number) {
	for _, n := range numbers {
		if n.Running {
			last, known := s.counters[n.Counter]
			switch {
			case !known && len(s.counters) >= maxCounters:
				lost = append(lost, n)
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
		interval := fmt.Sprintf("%s/%d", n.Counter, n.End.UnixNano())
		if _, seen := s.intervals[interval]; seen {
			continue
		}
		if !n.End.After(s.horizon) {
			lost = append(lost, n) // It can have been counted.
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
	return out, lost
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
		// Another account up to the moment that named this one: the name is not sure.
		maps.DeleteFunc(s.ready, func(_ string, l labelled) bool {
			return l.session == n.Session && l.account != n.Account && !n.End.After(l.by)
		})
		before, ok := newest[n.Session]
		other := ok && before.id != n.Account
		mixed[n.Session] = mixed[n.Session] || other
		switch {
		case !ok || n.End.After(before.at):
			newest[n.Session], plans[n.Session] = account{id: n.Account, at: n.End}, n.Plan
		case other && n.End.Equal(before.at):
			newest[n.Session] = account{at: n.End}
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
		if known && found.at.Equal(before.at) && found.id != before.id {
			found.id = ""
		}
		if !known && len(s.accounts) >= maxAccounts {
			delete(s.held, id) // A change of the account would not be noticed.
			continue
		}
		s.accounts[id] = found
		if mixed[id] || found.id == "" || known && before.id != found.id {
			delete(s.held, id)
			continue
		}
		for name, h := range s.held[id] {
			if !found.at.After(h.at) {
				continue
			}
			delete(s.held[id], name)
			if now.Sub(h.at) > holdLimits || !rules.company(s.service, found.id) {
				continue
			}
			e := limitEvent(s.person, s.service, found.id, plans[id], h.limit)
			if _, there := s.ready[e.ID]; there || len(s.ready) < maxReady {
				s.ready[e.ID] = labelled{event: e, session: id, account: found.id, by: found.at}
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
		// A new conversation shows itself before its first call, with nothing used.
		// Any other is one that is resumed, whose last call is old, or one whose
		// messages before this did not arrive. Nobody can tell, so the call does not
		// count, and the days are not complete.
		if len(s.outputs) < maxConversations {
			s.outputs[id] = output{c.Output, now}
		}
		if c.Output > 0 {
			s.gap(s.started, now)
		}
		return nil
	}
	if c.Last == nil || c.Output <= before.tokens {
		return nil // the same call again, or a message that came late
	}
	s.outputs[id] = output{c.Output, now}
	if c.Output-before.tokens != c.Last[KindOutput] {
		s.gap(before.at, now)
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
		s.missed[day.Format(time.DateOnly)] = true
	}
}

// add counts personal use on the day that it was, in UTC.
func (s *session) add(used []use) {
	for _, u := range used {
		date := u.at.Format(time.DateOnly)
		d := s.days[date]
		if d == nil {
			d = &day{counts: map[Kind]int64{}, about: map[string]bool{}}
			s.days[date] = d
		}
		if u.about != "" && !d.about[u.about] {
			if len(d.about) >= maxAccounts {
				d.missed, d.waiting = true, true
				continue // Nobody could tell later that it is in the total.
			}
			d.about[u.about] = true
		}
		d.counts[u.kind] += u.count
		d.waiting = true
		if u.at.After(d.last) {
			d.last = u.at
		}
		d.plan = cmp.Or(u.plan, d.plan)
	}
	// A day without any number has nothing to be incomplete.
	for date := range s.missed {
		if d := s.days[date]; d != nil {
			d.missed, d.waiting = true, true
			delete(s.missed, date)
		}
	}
}

// under goes on with the consent of now. Totals of another one are not in it, even
// when nothing came in while there was none.
func (s *session) under(series string) {
	switch {
	case series == "":
		s.forgetDays()
	case s.series != "" && s.series != series:
		clear(s.days)
		s.part++
	}
	s.series = series
}

// forgetDays is for a person who does not track their own use. What was used
// before they switch it on is not reported after it, and what comes after it
// does not replace what was reported before.
func (s *session) forgetDays() {
	clear(s.days)
	clear(s.missed)
	s.part++
}

func (s *session) waiting() bool {
	if len(s.ready) > 0 {
		return true
	}
	for date, d := range s.days {
		if d.waiting || s.missed[date] {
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
		out = append(out, s.ready[id].event)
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
		e := newEvent(EventTokens, d.last, attributes, s.person, s.service, s.id, date, fmt.Sprintf("%d.%d", s.part, s.again[date]))
		e.About, e.Service, e.Personal = slices.Sorted(maps.Keys(d.about)), s.service, true
		out = append(out, e)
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
