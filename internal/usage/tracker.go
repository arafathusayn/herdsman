package usage

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

// Begin starts to track a session. It returns the secret that its messages come
// with, and reports that the person was active today.
func (t *Tracker) Begin(service string) (secret string, err error) {
	t.work.RLock()
	defer t.work.RUnlock()
	tool, ok := t.tools[service]
	if t.closed || !ok || !t.rules.reports(service) {
		return "", ErrOff
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	secret = hex.EncodeToString(random)
	now := t.now().UTC()
	s := newSession(service, digest("session", secret), tool, now)
	s.follow(t.rules)
	signedIn := false
	err = t.outbox.Deliver(t.rules, service, func(who Person, _ bool) []Event {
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
	used := s.read(report, t.rules, now)
	if len(used) == 0 && !s.waiting() {
		return nil
	}
	asked, mine := false, false
	err = t.outbox.Deliver(t.rules, s.service, func(who Person, personal bool) []Event {
		asked = true
		if mine = who == s.person; !mine {
			return nil
		}
		if personal {
			s.add(used)
		} else {
			s.forgetDays()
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
	default:
		s.delivered()
	}
	return nil
}
