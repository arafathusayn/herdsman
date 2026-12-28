package usage

import (
	"crypto/sha256"
	"sync"
	"time"
)

// Tracker follows the sessions that herdsman started.
type Tracker struct {
	outbox Outbox
	tools  map[string]Tool
	now    func() time.Time

	// work is held for reading while something is on its way to the outbox, so
	// that Use and Close can wait for it.
	work   sync.RWMutex
	rules  Rules
	closed bool

	mu       sync.Mutex
	sessions map[[sha256.Size]byte]*session // by the digest of the secret
}

// New returns a tracker for these tools, by the name of their service.
func New(outbox Outbox, tools map[string]Tool, rules Rules, now func() time.Time) *Tracker {
	return &Tracker{outbox: outbox, tools: tools, rules: rules, now: now, sessions: map[[sha256.Size]byte]*session{}}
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
// is signed in now. It returns the secret that its messages come with. What they say
// waits for Confirm, and is worth nothing without it.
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
	s := newSession(service, digest("session", secret), tool, t.now().UTC())
	s.follow(t.rules)
	signedIn := false
	err = t.outbox.Deliver(t.rules, service, func(who Person, _ string) []Event {
		s.person, signedIn = who, true
		return nil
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

// Confirm says that the tool of a session did start. It reports that the person was
// active, and what the tool said since Reserve. When the sign-in is another one by
// now, it reports nothing, ends the session and returns ErrOff.
func (t *Tracker) Confirm(secret string) error { return t.confirm(secret, true) }

// confirm only looks at the sign-in when it is not to begin the session.
func (t *Tracker) confirm(secret string, begin bool) error {
	t.work.RLock()
	defer t.work.RUnlock()
	s := t.session(secret)
	if s == nil {
		return ErrOff
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := false
	var err error
	if t.rules.reports(s.service) {
		err = t.outbox.Deliver(t.rules, s.service, func(who Person, series string) []Event {
			if mine = who == s.person; !mine || !begin {
				return nil
			}
			s.under(series)
			day := s.started.Truncate(24 * time.Hour)
			return append(s.events(), newEvent(EventActive, day, nil, who, day.Format(time.DateOnly)))
		})
	}
	switch {
	case err != nil:
		t.End(secret)
		return err
	case !mine:
		t.End(secret)
		return ErrOff
	}
	if begin {
		s.begun = true
		s.delivered()
	}
	return nil
}

// End forgets a session and what is held for it.
func (t *Tracker) End(secret string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, key(secret))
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
func (t *Tracker) Heard(secret string) bool {
	s := t.session(secret)
	return s != nil && s.heard.Load()
}

// Known says whether a secret belongs to a session.
func (t *Tracker) Known(secret string) bool { return t.session(secret) != nil }

func (t *Tracker) session(secret string) *session {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[key(secret)]
}

func key(secret string) [sha256.Size]byte { return sha256.Sum256([]byte(secret)) }

// Line takes the input of a session's status line.
func (t *Tracker) Line(secret string, raw []byte) error { return t.take(secret, raw, Tool.Line) }

// Metrics takes a metrics request of a session.
func (t *Tracker) Metrics(secret string, raw []byte) error { return t.take(secret, raw, Tool.Metrics) }

func (t *Tracker) take(secret string, raw []byte, read func(Tool, []byte, time.Time) (Report, error)) error {
	t.work.RLock()
	defer t.work.RUnlock()
	s := t.session(secret)
	if s == nil {
		return ErrUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !t.rules.reports(s.service) {
		t.End(secret)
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
	asked, mine := false, false
	err = t.outbox.Deliver(t.rules, s.service, func(who Person, series string) []Event {
		asked = true
		if mine = who == s.person || s.begun && who.same(s.person); !mine {
			return nil
		}
		s.under(series)
		if series != "" {
			s.add(used)
		}
		if !s.begun {
			return nil // It is in the days, which wait.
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
		t.End(secret)
	case s.begun:
		s.delivered()
	}
	return nil
}
