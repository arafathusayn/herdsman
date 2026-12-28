package usage

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"sync"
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
	// sessions has, by the digest of a session's secret, the secret of each tracker.
	sessions map[[sha256.Size]byte]map[*Tracker]string
}

// Put adds the tracker of an organisation, which gets the sessions that begin
// from now on. One that was there before is closed.
func (g *Group) Put(org string, t *Tracker) {
	g.Remove(org)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.trackers == nil {
		g.trackers = map[string]*Tracker{}
	}
	g.trackers[org] = t
}

// Remove closes the tracker of an organisation. The sessions go on for the others.
// After it returns, nothing more goes to its outbox.
func (g *Group) Remove(org string) {
	g.mu.Lock()
	t := g.trackers[org]
	delete(g.trackers, org)
	for id, members := range g.sessions {
		if delete(members, t); len(members) == 0 {
			delete(g.sessions, id)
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

// Begin starts to track a session for every organisation that wants to know about
// the service, and returns the one secret that its messages come with.
func (g *Group) Begin(service string) (secret string, err error) {
	if secret, err = NewSecret(); err != nil {
		return "", err
	}
	if err := g.BeginWith(service, secret); err != nil {
		return "", err
	}
	return secret, nil
}

// NewSecret makes a secret for BeginWith.
func NewSecret() (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return hex.EncodeToString(random), nil
}

// BeginWith is Begin for a secret of NewSecret that the tool has already.
func (g *Group) BeginWith(service, secret string) error {
	g.work.RLock()
	defer g.work.RUnlock()
	members := map[*Tracker]string{}
	for _, t := range g.all() {
		own, err := t.Begin(service)
		if errors.Is(err, ErrOff) {
			continue
		}
		if err != nil {
			for began, own := range members {
				began.End(own)
			}
			return err
		}
		members[t] = own
	}
	if len(members) == 0 {
		return ErrOff
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = map[[sha256.Size]byte]map[*Tracker]string{}
	}
	g.sessions[key(secret)] = members
	return nil
}

// End forgets a session.
func (g *Group) End(secret string) {
	members := g.members(secret)
	g.mu.Lock()
	delete(g.sessions, key(secret))
	g.mu.Unlock()
	for t, own := range members {
		t.End(own)
	}
}

func (g *Group) members(secret string) map[*Tracker]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.sessions[key(secret)])
}

// Known says whether a secret belongs to a session.
func (g *Group) Known(secret string) bool {
	for t, own := range g.members(secret) {
		if t.Known(own) {
			return true
		}
	}
	return false
}

// Line takes the input of a session's status line.
func (g *Group) Line(secret string, raw []byte) error {
	return g.each(secret, func(t *Tracker, own string) error { return t.Line(own, raw) })
}

// Metrics takes a metrics request of a session.
func (g *Group) Metrics(secret string, raw []byte) error {
	return g.each(secret, func(t *Tracker, own string) error { return t.Metrics(own, raw) })
}

// each gives a message to every organisation of a session. A failure of one keeps
// it from no other. A tool that sends the message again is counted once: each
// tracker knows what it had.
func (g *Group) each(secret string, take func(t *Tracker, own string) error) error {
	g.work.RLock()
	defer g.work.RUnlock()
	known := false
	var failed []error
	for t, own := range g.members(secret) {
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
