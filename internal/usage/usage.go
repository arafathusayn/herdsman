// Package usage turns what the agents' tools say about their use into the events
// that the machine's owner may report. It keeps what it holds in memory only,
// and hands events to an Outbox. What a tool sends is read by subusage, and how
// it arrives is the business of the receiver package.
package usage

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/subusage"
)

// Person is who is signed in.
type Person struct{ Issuer, Subject string }

// Event is one fact to report. An event with the ID of an earlier one takes its
// place.
type Event struct {
	ID, Name   string
	Time       time.Time
	Attributes map[string]any
}

// Outbox is where events wait to be sent.
type Outbox interface {
	// Deliver calls build with who is signed in and whether that person switched
	// the tracking of their own account at the service on, and queues the events
	// that build returns. All of it is one step: nobody signs out in between. It
	// does not call build when nobody is signed in.
	Deliver(service string, build func(who Person, personal bool) []Event) error
}

// Rules are the owner's settings, as they are now.
type Rules interface {
	// Reports says whether the use of a service is reported.
	Reports(service string) bool
	// Company says whether an account belongs to the organisation.
	Company(service, account string) bool
}

const (
	// EventActive says that a person started a session on a day.
	EventActive = "herdsman.usage.active"
	// EventLimit is a reading of one limit of a company account.
	EventLimit = "herdsman.usage.limit"
	// EventTokens is what one session of a personal account used on a day.
	EventTokens = "herdsman.usage.tokens"
)

const (
	// holdReadings is how long a reading waits for the account it belongs to.
	holdReadings = 10 * time.Minute
	// What one session can make the tracker remember.
	maxAccounts = 256
	maxHeld     = 256
	maxSeries   = 4096
)

var (
	// ErrUnknown is an address that belongs to no session.
	ErrUnknown = errors.New("usage: no such session")
	// ErrOff is a session that is not tracked: nobody is signed in, or the
	// service is not one that is reported.
	ErrOff = errors.New("usage: nothing is reported for this session")
)

// Tracker follows the sessions that herdsman started.
type Tracker struct {
	outbox Outbox
	tools  map[string]subusage.Tool
	rules  Rules
	now    func() time.Time

	mu       sync.Mutex
	sessions map[[sha256.Size]byte]*session // by the digest of the secret
}

// session is one session of a tool, from its start to its end.
type session struct {
	service string
	names   bool // the tool names its account
	person  Person
	id      string // a digest of the secret, for the ids of events
	started time.Time

	mu     sync.Mutex
	source subusage.Source
	// The tool can open more than one session of its own, one after another.
	accounts map[string]string              // the account of each, as last reported
	held     map[string]map[string]heldLine // the newest reading of each limit
	series   map[string]subusage.Tokens     // the last number of each counter
	days     map[string]*dayTotal
	part     int // goes up when days are forgotten, for the ids of events
}

type heldLine struct {
	reading subusage.Reading
	at      time.Time
}

type dayTotal struct {
	counts  map[subusage.Kind]int64
	plan    string
	last    time.Time
	missed  bool
	waiting bool // not in the outbox yet
}

// New returns a tracker for these tools.
func New(outbox Outbox, tools map[string]subusage.Tool, rules Rules, now func() time.Time) *Tracker {
	return &Tracker{outbox: outbox, tools: tools, rules: rules, now: now, sessions: map[[sha256.Size]byte]*session{}}
}

// Begin starts to track a session. It returns the secret that its messages come
// with, and reports that the person was active today.
func (t *Tracker) Begin(service string) (secret string, err error) {
	tool, ok := t.tools[service]
	if !ok || !t.rules.Reports(service) {
		return "", ErrOff
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	secret = hex.EncodeToString(random)
	now := t.now().UTC()
	s := &session{
		service: service, names: tool.NamesAccount, id: digest("session", secret), started: now, source: tool.New(),
		accounts: map[string]string{}, held: map[string]map[string]heldLine{}, series: map[string]subusage.Tokens{}, days: map[string]*dayTotal{},
	}
	signedIn := false
	err = t.outbox.Deliver(service, func(who Person, _ bool) []Event {
		s.person, signedIn = who, true
		day := now.Truncate(24 * time.Hour)
		return []Event{newEvent(EventActive, day, nil, who, day.Format(time.DateOnly))}
	})
	switch {
	case err != nil:
		return "", err
	case !signedIn:
		return "", ErrOff
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessions[key(secret)] = s
	return secret, nil
}

// End forgets a session and what is held for it.
func (t *Tracker) End(secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, key(secret))
}

// Forget ends every session, as when the person signs out.
func (t *Tracker) Forget() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.sessions)
}

// Known says whether a secret belongs to a session.
func (t *Tracker) Known(secret string) bool {
	_, ok := t.session(secret)
	return ok
}

func (t *Tracker) session(secret string) (*session, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.sessions[key(secret)]
	return s, ok
}

func key(secret string) [sha256.Size]byte { return sha256.Sum256([]byte(secret)) }

// BadMessageError is a message that cannot be read. Nothing of it counts.
type BadMessageError struct{ Err error }

func (e *BadMessageError) Error() string { return "usage: " + e.Err.Error() }
func (e *BadMessageError) Unwrap() error { return e.Err }

// Line takes the input of a session's status line.
func (t *Tracker) Line(secret string, raw []byte) error {
	return t.take(secret, func(s *session, now time.Time) (subusage.Report, error) { return s.source.Line(raw, now) })
}

// Metrics takes a metrics request of a session.
func (t *Tracker) Metrics(secret string, raw []byte) error {
	return t.take(secret, func(s *session, now time.Time) (subusage.Report, error) { return s.source.Metrics(raw, now) })
}

func (t *Tracker) take(secret string, read func(*session, time.Time) (subusage.Report, error)) error {
	s, ok := t.session(secret)
	if !ok {
		return ErrUnknown
	}
	if !t.rules.Reports(s.service) {
		t.End(secret)
		return ErrUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := t.now().UTC()
	report, err := read(s, now)
	if err != nil {
		return &BadMessageError{Err: err}
	}
	// The account that the metrics name is that of the readings which came
	// before them. A reading that comes now waits for the next ones: the person
	// can have changed the account since the last.
	limits := s.label(report.Tokens, now, t.rules.Company)
	s.hold(report, now)
	used := s.fresh(report.Tokens)
	if s.names {
		used = slices.DeleteFunc(used, func(n subusage.Tokens) bool { return n.Account == "" || t.rules.Company(s.service, n.Account) })
	}
	// They wait in the session until the outbox has them.
	s.add(used, now)
	if len(limits) == 0 && !s.waiting() {
		return nil
	}
	mine, sent := false, []string(nil)
	err = t.outbox.Deliver(s.service, func(who Person, personal bool) []Event {
		if mine = who == s.person; !mine {
			return nil
		}
		if !personal {
			// What was used before the switch is not reported after it, and what
			// comes after it does not replace what was reported before.
			clear(s.days)
			s.part++
			return limits
		}
		var events []Event
		events, sent = s.dayEvents()
		return append(limits, events...)
	})
	if err != nil {
		return err
	}
	if !mine {
		t.End(secret)
		return nil
	}
	for _, day := range sent {
		s.days[day].waiting = false
	}
	return nil
}

// label takes the accounts that metrics name, and returns an event for each held
// reading that turned out to be of a company account.
func (s *session) label(tokens []subusage.Tokens, now time.Time, company func(service, account string) bool) []Event {
	if !s.names {
		return nil
	}
	accounts, plans, mixed := map[string]string{}, map[string]string{}, map[string]bool{}
	for _, n := range tokens {
		if n.Session == "" || n.Account == "" {
			continue
		}
		if before, ok := accounts[n.Session]; ok && before != n.Account {
			mixed[n.Session] = true
		}
		accounts[n.Session], plans[n.Session] = n.Account, n.Plan
	}
	var events []Event
	for _, id := range slices.Sorted(maps.Keys(accounts)) {
		account := accounts[id]
		before, known := s.accounts[id]
		held := s.held[id]
		delete(s.held, id)
		if mixed[id] {
			delete(s.accounts, id)
			continue
		}
		if known || len(s.accounts) < maxAccounts {
			s.accounts[id] = account
		}
		if known && before != account || !company(s.service, account) {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(held)) {
			if h := held[name]; now.Sub(h.at) <= holdReadings {
				events = append(events, limitEvent(s.person, s.service, account, plans[id], h.reading))
			}
		}
	}
	return events
}

// hold keeps the newest reading of each limit until metrics name the account.
func (s *session) hold(report subusage.Report, now time.Time) {
	for id, held := range s.held {
		maps.DeleteFunc(held, func(_ string, h heldLine) bool { return now.Sub(h.at) > holdReadings })
		if len(held) == 0 {
			delete(s.held, id)
		}
	}
	if !s.names || report.Session == "" {
		return
	}
	for _, r := range report.Limits {
		held := s.held[report.Session]
		if r.Group == "" && len(held) > 0 {
			continue // no limits this time says less than the ones that are held
		}
		if held == nil {
			if len(s.held) >= maxHeld {
				return
			}
			held = map[string]heldLine{}
			s.held[report.Session] = held
		}
		name := r.Group + "/" + r.Window.String()
		if r.Group != "" {
			delete(held, "/0s")
		}
		if _, there := held[name]; there || len(held) < maxHeld {
			held[name] = heldLine{reading: r, at: now}
		}
	}
}

// fresh returns what the numbers add to what was seen of their counters. One
// that is sent again adds nothing.
func (s *session) fresh(tokens []subusage.Tokens) []subusage.Tokens {
	var out []subusage.Tokens
	for _, n := range tokens {
		if n.Series == "" {
			out = append(out, n)
			continue
		}
		last, known := s.series[n.Series]
		if !known && len(s.series) >= maxSeries || known && !n.End.After(last.End) {
			continue
		}
		s.series[n.Series] = n
		if n.Running && known && n.Start.Equal(last.Start) {
			n.Count = max(0, n.Count-last.Count)
		}
		out = append(out, n)
	}
	return out
}

// add counts tokens on the day that they were used, in UTC.
func (s *session) add(tokens []subusage.Tokens, now time.Time) {
	for _, n := range tokens {
		at := n.End
		if at.Before(s.started.Add(-time.Minute)) || at.After(now.Add(time.Minute)) {
			at = now // the clock of the tool cannot be right
		}
		day := at.Format(time.DateOnly)
		d := s.days[day]
		if d == nil {
			d = &dayTotal{counts: map[subusage.Kind]int64{}}
			s.days[day] = d
		}
		d.counts[n.Kind] += n.Count
		d.missed = d.missed || n.Missed
		d.waiting = true
		if at.After(d.last) {
			d.last = at
		}
		if n.Plan != "" {
			d.plan = n.Plan
		}
	}
	// A counter sends its numbers within minutes, so earlier days are complete.
	oldest := now.Add(-48 * time.Hour).Format(time.DateOnly)
	maps.DeleteFunc(s.days, func(day string, d *dayTotal) bool { return day < oldest && !d.waiting })
}

func (s *session) waiting() bool {
	for _, d := range s.days {
		if d.waiting {
			return true
		}
	}
	return false
}

// dayEvents gives the total of each day that changed. The total replaces the one
// before it, because the event has the same id.
func (s *session) dayEvents() (events []Event, days []string) {
	for _, day := range slices.Sorted(maps.Keys(s.days)) {
		d := s.days[day]
		if !d.waiting {
			continue
		}
		days = append(days, day)
		attributes := map[string]any{"service": s.service, "account.kind": "personal", "day": day, "tokens.complete": !d.missed}
		if d.plan != "" {
			attributes["plan"] = d.plan
		}
		for kind, count := range d.counts {
			attributes["tokens."+string(kind)] = count
		}
		events = append(events, newEvent(EventTokens, d.last, attributes, s.person, s.service, s.id, day, fmt.Sprint(s.part)))
	}
	return events, days
}

func limitEvent(who Person, service, account, plan string, r subusage.Reading) Event {
	attributes := map[string]any{"service": service, "account.kind": "company", "limit.state": string(r.State)}
	if plan == "" {
		plan = r.Plan
	}
	if plan != "" {
		attributes["plan"] = plan
	}
	if r.Group != "" {
		attributes["limit.name"] = r.Group
	}
	if r.Window > 0 {
		attributes["limit.window_seconds"] = int64(r.Window / time.Second)
	}
	used, reset := "", ""
	if r.Used != nil {
		attributes["limit.used_percent"] = *r.Used
		used = fmt.Sprint(*r.Used)
	}
	if r.ResetsAt != nil {
		reset = r.ResetsAt.Format(time.RFC3339Nano)
		attributes["limit.resets_at"] = reset
	}
	// The hour, and not the moment, or a reading that does not change would be
	// another event each time.
	return newEvent(EventLimit, r.Observed.UTC().Truncate(time.Hour), attributes, who, service, digest("account", account), r.Group, r.Window.String(), reset, used, string(r.State))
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
