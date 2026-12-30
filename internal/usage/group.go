package usage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"sync"
	"time"
)

// Group hands what a session sends to the tracker of each organisation. A tracker
// knows of no other one, and a new organisation is one more tracker. The zero
// value is ready to use.
type Group struct {
	// work is held for reading while a message is on its way, so that every
	// tracker reads it under the rules of the same moment.
	work sync.RWMutex

	mu       sync.Mutex
	trackers map[string]*Tracker
	sessions map[SessionKey]*joint
}

// joint is one session of every organisation that it is reported to.
type joint struct {
	begun   bool
	members map[*Tracker]SessionKey // the session of each tracker
}

// Put adds the tracker of an organisation, which gets the sessions that are
// reserved from now on. One that was there before is closed.
func (g *Group) Put(org string, t *Tracker) {
	g.Remove(org)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.trackers == nil {
		g.trackers = map[string]*Tracker{}
	}
	g.trackers[org] = t
}

// Remove closes the tracker of an organisation. The sessions go on for the others,
// but one that is not confirmed yet is over: its sign-ins are not those of its start.
// After it returns, nothing more goes to its outbox.
func (g *Group) Remove(org string) {
	g.mu.Lock()
	t := g.trackers[org]
	delete(g.trackers, org)
	for id, s := range g.sessions {
		if _, there := s.members[t]; !there {
			continue
		}
		if delete(s.members, t); len(s.members) == 0 || !s.begun {
			delete(g.sessions, id)
			for other, own := range s.members {
				other.End(own)
			}
		}
	}
	g.mu.Unlock()
	if t != nil {
		t.Close()
	}
}

// Use changes the rules of the organisations, all in one step: an account that
// goes from one to another is never of both. After it returns, nothing goes out
// under the rules of before.
func (g *Group) Use(rules map[string]Rules) {
	g.work.Lock()
	defer g.work.Unlock()
	for org, t := range g.all() {
		if r, ok := rules[org]; ok {
			t.Use(r)
		}
	}
}

func (g *Group) all() map[string]*Tracker {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.trackers)
}

// Reports says whether any organisation wants to know about a service.
func (g *Group) Reports(service string) bool {
	for _, t := range g.all() {
		if t.Reports(service) {
			return true
		}
	}
	return false
}

// Reserve starts to track a session whose tool is about to start, for every
// organisation that wants to know about the service, and returns the one secret that
// its messages come with. The group keeps only its SessionKey. Nothing is reported
// before Confirm.
func (g *Group) Reserve(service string) (secret string, err error) {
	g.work.RLock()
	defer g.work.RUnlock()
	if secret, err = newSecret(); err != nil {
		return "", err
	}
	members := map[*Tracker]SessionKey{}
	for _, t := range g.all() {
		own, err := t.Reserve(service)
		if errors.Is(err, ErrOff) {
			continue
		}
		if err != nil {
			for other, own := range members {
				other.End(own)
			}
			return "", err
		}
		members[t] = KeyOf(own)
	}
	if len(members) == 0 {
		return "", ErrOff
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = map[SessionKey]*joint{}
	}
	g.sessions[KeyOf(secret)] = &joint{members: members}
	return secret, nil
}

// Confirm says that the tool of a session started at a moment, and begins its reports.
// When any of its sign-ins is another one by now, it ends the session and returns
// ErrOff. What the tool sent goes to no organisation before all of them are confirmed.
func (g *Group) Confirm(id SessionKey, at time.Time) error {
	g.work.RLock()
	defer g.work.RUnlock()
	members := g.members(id)
	if len(members) == 0 {
		return ErrOff
	}
	// All of them are looked at before the first one gets the activity.
	for _, at := range []*time.Time{nil, &at} {
		for t, own := range members {
			if at == nil && len(members) == 1 {
				continue
			}
			if err := t.confirm(own, at); err != nil {
				g.End(id)
				return err
			}
		}
	}
	if !g.begun(id) {
		return ErrOff
	}
	for t, own := range members {
		t.begin(own)
	}
	return nil
}

// begun marks a session as confirmed, unless it is over since then.
func (g *Group) begun(id SessionKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessions[id]
	if s != nil {
		s.begun = true
	}
	return s != nil
}

func newSecret() (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

// End forgets a session.
func (g *Group) End(id SessionKey) {
	members := g.members(id)
	g.mu.Lock()
	delete(g.sessions, id)
	g.mu.Unlock()
	for t, own := range members {
		t.End(own)
	}
}

func (g *Group) members(id SessionKey) map[*Tracker]SessionKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.sessions[id]; s != nil {
		return maps.Clone(s.members)
	}
	return nil
}

// Known says whether there is such a session.
func (g *Group) Known(id SessionKey) bool {
	for t, own := range g.members(id) {
		if t.Known(own) {
			return true
		}
	}
	return false
}

// Silent says whether a session of a service is reported to an organisation and its
// tool has sent nothing yet.
func (g *Group) Silent(id SessionKey, service, org string) bool {
	t := g.all()[org]
	own, member := g.members(id)[t]
	return member && t.Reports(service) && t.Known(own) && !t.Heard(own)
}

// Line takes the input of a session's status line.
func (g *Group) Line(id SessionKey, raw []byte) error {
	return g.each(id, func(t *Tracker, own SessionKey) error { return t.Line(own, raw) })
}

// Metrics takes a metrics request of a session.
func (g *Group) Metrics(id SessionKey, raw []byte) error {
	return g.each(id, func(t *Tracker, own SessionKey) error { return t.Metrics(own, raw) })
}

// each gives a message to every organisation of a session. A failure of one keeps
// it from no other. A tool that sends the message again is counted once: each
// tracker knows what it had.
func (g *Group) each(id SessionKey, take func(t *Tracker, own SessionKey) error) error {
	g.work.RLock()
	defer g.work.RUnlock()
	known := false
	var failed []error
	for t, own := range g.members(id) {
		err := take(t, own)
		if errors.Is(err, ErrUnknown) {
			continue
		}
		known = true
		failed = append(failed, err)
	}
	if !known {
		return ErrUnknown
	}
	return errors.Join(failed...)
}
