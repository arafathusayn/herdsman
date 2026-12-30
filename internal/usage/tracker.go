package usage

import (
	"errors"
	"sync"
	"time"
)

// maxHandovers is how often one message is made again because the binding changed. The
// settings and the end of the daemon wait for it meanwhile.
const maxHandovers = 3

var errChanging = errors.New("usage: the sign-in or the consent keeps changing")

// Tracker follows the sessions that herdsman started.
type Tracker struct {
	outbox Outbox
	memory Memory
	tools  map[string]Tool
	now    func() time.Time

	// work is held for reading while something is on its way to the outbox, so
	// that Use and Close can wait for it.
	work   sync.RWMutex
	rules  Rules
	closed bool

	mu       sync.Mutex
	sessions map[SessionKey]*session
}

// New returns a tracker for these tools, by the name of their service.
func New(outbox Outbox, memory Memory, tools map[string]Tool, rules Rules, now func() time.Time) *Tracker {
	return &Tracker{outbox: outbox, memory: memory, tools: tools, rules: rules, now: now, sessions: map[SessionKey]*session{}}
}

// Reports says whether the owner's settings report a service.
func (t *Tracker) Reports(service string) bool {
	t.work.RLock()
	defer t.work.RUnlock()
	return t.rules.reports(service)
}

// Use changes the rules. A message that is under way goes to the outbox under
// the rules of before, and after Use returns nothing does. What the sessions
// still hold has to fit the new rules.
func (t *Tracker) Use(rules Rules) {
	t.work.Lock()
	defer t.work.Unlock()
	t.rules = rules
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.sessions {
		s.follow(rules)
	}
}

// Reserve starts to track a session whose tool is about to start, for the person who
// is signed in now. It returns the secret that its messages come with, and keeps only
// its SessionKey. What the messages say waits for Confirm, and is worth nothing
// without it.
func (t *Tracker) Reserve(service string) (secret string, err error) {
	t.work.RLock()
	defer t.work.RUnlock()
	tool, ok := t.tools[service]
	if t.closed || !ok || !t.rules.reports(service) {
		return "", ErrOff
	}
	if secret, err = newSecret(); err != nil {
		return "", err
	}
	start := t.now().UTC() // The look at the sign-in can take a while.
	by, err := t.outbox.Binding(t.rules, service)
	switch {
	case err != nil:
		return "", err
	case by == Binding{}:
		return "", ErrOff
	}
	s := newSession(service, secret, tool, start)
	s.person = by.Person
	s.follow(t.rules)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessions[s.key] = s
	return secret, nil
}

// Confirm says that the tool of a session started at a moment. It reports that the
// person was active then, and what the tool said since Reserve. When the sign-in is
// another one by now, it reports nothing, ends the session and returns ErrOff.
func (t *Tracker) Confirm(id SessionKey, at time.Time) error {
	if err := t.confirm(id, &at); err != nil {
		return err
	}
	t.begin(id)
	return nil
}

// confirm reports the activity, and ends the session when the sign-in is another one.
// Without a moment it only looks. What the tool said still waits after it.
func (t *Tracker) confirm(id SessionKey, at *time.Time) error {
	t.work.RLock()
	defer t.work.RUnlock()
	s := t.session(id)
	if s == nil {
		return ErrOff
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := false
	var err error
	if t.rules.reports(s.service) {
		err = t.publish(s, func(by Binding) []Event {
			if mine = by.Person == s.person; !mine || at == nil {
				return nil
			}
			day := at.UTC().Truncate(24 * time.Hour)
			return []Event{newEvent(EventActive, day, nil, s.person, day.Format(time.DateOnly))}
		})
	}
	if err == nil && !mine {
		err = ErrOff
	}
	if err != nil {
		t.End(id)
	}
	return err
}

// begin lets the reports of a confirmed session go out, first what waits.
func (t *Tracker) begin(id SessionKey) {
	t.work.RLock()
	defer t.work.RUnlock()
	s := t.session(id)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.begun = true; s.waiting() {
		_ = t.send(s, nil) // After a failure it goes out with the next message.
	}
}

// End forgets a session and what is held for it.
func (t *Tracker) End(id SessionKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, id)
}

// Close ends every session, as when the person signs out. After it returns,
// nothing more goes to the outbox.
func (t *Tracker) Close() {
	t.work.Lock()
	defer t.work.Unlock()
	t.closed = true
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.sessions)
}

// Heard says whether the tool of a session sent anything yet.
func (t *Tracker) Heard(id SessionKey) bool {
	s := t.session(id)
	return s != nil && s.heard.Load()
}

// Known says whether there is such a session.
func (t *Tracker) Known(id SessionKey) bool { return t.session(id) != nil }

func (t *Tracker) session(id SessionKey) *session {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[id]
}

// Line takes the input of a session's status line.
func (t *Tracker) Line(id SessionKey, raw []byte) error { return t.take(id, raw, Tool.Line) }

// Metrics takes a metrics request of a session.
func (t *Tracker) Metrics(id SessionKey, raw []byte) error { return t.take(id, raw, Tool.Metrics) }

func (t *Tracker) take(id SessionKey, raw []byte, read func(Tool, []byte, time.Time) (Report, error)) error {
	t.work.RLock()
	defer t.work.RUnlock()
	s := t.session(id)
	if s == nil {
		return ErrUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.rules.reports(s.service) {
		t.End(id)
		return ErrUnknown
	}
	now := t.now().UTC()
	report, err := read(s.tool, raw, now)
	if err != nil {
		return &BadMessageError{Err: err}
	}
	s.heard.Store(true)
	used := s.read(report, t.rules, now)
	if len(used) == 0 && !s.waiting() {
		return nil
	}
	return t.send(s, used)
}

// send adds what was used, and gives the outbox what waits. The caller holds t.work
// and s.mu.
func (t *Tracker) send(s *session, used []use) error {
	asked, mine := false, false
	err := t.publish(s, func(by Binding) []Event {
		asked = true
		if mine = by.Person == s.person || s.begun && by.Person.same(s.person); !mine {
			return nil
		}
		s.under(by.Series)
		if by.Series != "" {
			s.add(used)
		}
		used = nil // It was used before any later yes.
		if !s.begun {
			return nil // It waits for begin.
		}
		return s.events()
	})
	switch {
	case err != nil && !asked && len(used) > 0:
		// Whether the person tracks their own use is not known, so these numbers
		// do not count. Their days say that something is missing.
		s.miss(used)
		return err
	case err != nil:
		return err // What waits goes out with the next message.
	case !mine:
		t.End(s.key)
	case s.begun:
		s.delivered()
	}
	return nil
}

// publish brings events to the outbox, and nothing goes there that the memory did not
// keep. prepare makes them for the binding of now, and is called again when that has
// changed before the outbox took them. After maxHandovers it gives up, and what waits
// goes out with the next message. The caller holds t.work and s.mu.
func (t *Tracker) publish(s *session, prepare func(by Binding) []Event) error {
	for range maxHandovers {
		by, err := t.outbox.Binding(t.rules, s.service)
		if err != nil {
			return err
		}
		h := Handover{Service: s.service, Binding: by, Events: prepare(by)}
		if len(h.Events) == 0 {
			return nil
		}
		if err := t.memory.Save(s.key, h); err != nil {
			return err
		}
		taken, err := t.outbox.Deliver(t.rules, h)
		if err != nil {
			return err
		}
		if err := t.memory.Clear(s.key, h); err != nil || taken {
			return err
		}
	}
	return errChanging
}
