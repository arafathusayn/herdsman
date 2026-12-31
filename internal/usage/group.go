package usage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"
)

// Group hands what a session sends to the tracker of each organisation. A tracker
// knows of no other one, and a new organisation is one more tracker. The zero
// value is ready to use.
type Group struct {
	resumes sync.Mutex // one at a time, or the second would take the first for an end; before work
	// work is held for reading while a message is on its way, so that every
	// tracker reads it under the rules of the same moment.
	work sync.RWMutex

	mu       sync.Mutex
	trackers map[string]*Tracker
	sessions map[SessionKey]*joint

	flushing sync.Mutex // one Flush at a time
	last     string     // the organisation that it looked at last
	// awaited are the trackers that messages wait for: nobody knows yet whether their
	// sessions go on.
	awaited map[*Tracker]bool

	Clock func() time.Time // as that of a Tracker
}

// joint is one session of every organisation that it is reported to.
type joint struct {
	begun   bool
	over    bool                    // nothing counts any more; those that wait still finish their days
	members map[*Tracker]SessionKey // the session of each tracker
	// waiting are those that an earlier daemon had, and that no Resume was for.
	waiting map[*Tracker]SessionKey
}

// Link has the session of each organisation for one of a tool.
type Link map[string]SessionKey

// Take adds the sessions of an earlier daemon, by the SessionKey of their secret, to trackers
// that are there. Each waits for its Resume, and its messages with it.
func (g *Group) Take(links map[SessionKey]Link) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions == nil {
		g.sessions = map[SessionKey]*joint{}
	}
	g.awaited = map[*Tracker]bool{}
	for id, link := range links {
		s := &joint{begun: true, members: map[*Tracker]SessionKey{}, waiting: map[*Tracker]SessionKey{}}
		for org, own := range link {
			if t := g.trackers[org]; t != nil {
				s.waiting[t], g.awaited[t] = own, true
			}
		}
		if len(s.waiting) > 0 {
			g.sessions[id] = s
		}
	}
}

// Proceed lets the messages of the sessions through without these organisations, which can
// still come in later. Nobody has to wait for good for one that nobody can check.
func (g *Group) Proceed(orgs ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, org := range orgs {
		delete(g.awaited, g.trackers[org])
	}
}

// Resume takes a session of an earlier daemon up at an organisation, whose tool still runs. One
// that cannot go on there is over there. After any other error it waits for another Resume.
// One that was taken up already just goes on. One that End was called for only notes on its days
// that something is missing, and hands over what waits.
func (g *Group) Resume(id SessionKey, org string) error {
	g.resumes.Lock()
	defer g.resumes.Unlock()
	g.work.RLock()
	defer g.work.RUnlock()
	g.mu.Lock()
	t := g.trackers[org]
	s := g.sessions[id]
	own, waits, goesOn := SessionKey{}, false, false
	if s != nil {
		own, waits = s.waiting[t]
		_, goesOn = s.members[t]
	}
	g.mu.Unlock()
	if goesOn {
		return nil
	}
	if !waits {
		return ErrUnknown
	}
	err := t.Resume(own)
	over := errors.Is(err, ErrOff) || errors.Is(err, ErrUnknown)
	if err != nil && !over {
		return err
	}
	g.mu.Lock()
	_, waits = s.waiting[t]
	ended := !waits || s.over || g.sessions[id] != s // by somebody else meanwhile
	if !ended && !over {
		s.members[t] = own
	}
	delete(s.waiting, t)
	if s.empty() && g.sessions[id] == s {
		delete(g.sessions, id)
	}
	g.mu.Unlock()
	if ended {
		t.End(own)
		return ErrUnknown
	}
	return err
}

// Leave closes every tracker, and gives what the next daemon needs. After an error it is
// not to be used: something of it is missing.
func (g *Group) Leave() (parts map[string]Part, links map[SessionKey]Link, err error) {
	g.work.Lock()
	defer g.work.Unlock()
	parts, links = map[string]Part{}, map[SessionKey]Link{}
	stays := map[*Tracker]map[SessionKey]bool{}
	names := map[*Tracker]string{}
	for org, t := range g.all() {
		p, failed := t.Leave()
		err = errors.Join(err, failed)
		parts[org], names[t], stays[t] = p, org, map[SessionKey]bool{}
		for _, s := range p.States {
			stays[t][s.Key] = true
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, s := range g.sessions {
		link := Link{}
		for t, own := range s.all() {
			if stays[t][own] {
				link[names[t]] = own
			}
		}
		if len(link) > 0 {
			links[id] = link
		}
	}
	return parts, links, err
}

func (s *joint) empty() bool { return len(s.members)+len(s.waiting) == 0 }

// all returns the session of each tracker, also of those that it waits for.
func (s *joint) all() map[*Tracker]SessionKey {
	all := maps.Clone(s.members)
	maps.Copy(all, s.waiting)
	return all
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
	g.mu.Unlock()
	if t != nil {
		g.leave(t)
		t.Close()
	}
}

// Pause and Open are those of the tracker of an organisation. Nobody can open one that is
// not there.
func (g *Group) Pause(org string) (running int) {
	t := g.all()[org]
	if t == nil {
		return 0
	}
	g.leave(t)
	return t.Pause()
}

// Open is the end of Pause.
func (g *Group) Open(org string) bool {
	t := g.all()[org]
	if t != nil {
		t.Open()
	}
	return t != nil
}

// Purge is that of the tracker of an organisation, also while it is paused.
func (g *Group) Purge(org string) error {
	t := g.all()[org]
	if t == nil {
		return nil
	}
	g.leave(t)
	return t.Purge()
}

// leave ends what the sessions have to do with a tracker.
func (g *Group) leave(t *Tracker) {
	ended := map[*Tracker][]SessionKey{}
	g.mu.Lock()
	for id, s := range g.sessions {
		_, member := s.members[t]
		_, waits := s.waiting[t]
		if !member && !waits {
			continue
		}
		delete(s.waiting, t)
		if delete(s.members, t); s.empty() || !s.begun {
			delete(g.sessions, id)
			for other, own := range s.members {
				ended[other] = append(ended[other], own)
			}
		}
	}
	g.mu.Unlock()
	for other, sessions := range ended { // An end can write to the memory.
		for _, own := range sessions {
			other.End(own)
		}
	}
}

// Use changes the rules of the organisations, all in one step: an account that
// goes from one to another is never of both. After it returns, nothing goes out
// under the rules of before. An error is as that of Tracker.Use.
func (g *Group) Use(rules map[string]Rules) error {
	g.work.Lock()
	defer g.work.Unlock()
	var failed []error
	for org, t := range g.all() {
		if r, ok := rules[org]; ok {
			failed = append(failed, t.Use(r))
		}
	}
	return errors.Join(failed...)
}

// Flush tries again what waits at every organisation. Each tracker holds its own rules
// meanwhile, and Use waits for no more than a step of one. They share the limit of one
// Flush and take turns. While they stay the same and each call has time for one turn, each
// gets one within as many calls as there are organisations.
func (g *Group) Flush() error {
	g.flushing.Lock()
	defer g.flushing.Unlock()
	return round(g.all(), &g.last, g.Clock)
}

// Lost says since when counts can be missing, for each organisation with a loss.
func (g *Group) Lost() map[string]time.Time {
	out := map[string]time.Time{}
	for org, t := range g.all() {
		if since, err := t.Lost(); err == nil && !since.IsZero() {
			out[org] = since
		}
	}
	return out
}

// Waiting names the organisations with something that their outbox does not have.
func (g *Group) Waiting() (orgs []string) {
	for org, t := range g.all() {
		if t.Waits() {
			orgs = append(orgs, org)
		}
	}
	slices.Sort(orgs)
	return orgs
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

// End ends a session, and nothing of it counts any more. An organisation that it waits for
// still needs its Resume.
func (g *Group) End(id SessionKey) {
	var members map[*Tracker]SessionKey
	g.mu.Lock()
	if s := g.sessions[id]; s != nil {
		members, s.members, s.over = s.members, map[*Tracker]SessionKey{}, true
		if s.empty() {
			delete(g.sessions, id)
		}
	}
	g.mu.Unlock()
	for t, own := range members {
		t.End(own)
	}
}

func (g *Group) members(id SessionKey) map[*Tracker]SessionKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.sessions[id]; s != nil {
		return s.all()
	}
	return nil
}

// ready returns the trackers that take the messages of a session, and false while one that
// it waits for can still be another one.
func (g *Group) ready(id SessionKey) (members map[*Tracker]SessionKey, all bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessions[id]
	if s == nil || s.over {
		return nil, true
	}
	for t := range s.waiting {
		if g.awaited[t] || len(s.members) == 0 {
			return nil, false
		}
	}
	return maps.Clone(s.members), true
}

// Known says whether there is such a session.
func (g *Group) Known(id SessionKey) bool {
	members, all := g.ready(id)
	if !all {
		return true
	}
	for t, own := range members {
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
// it from no other, and none gets it while the session waits for one. A tool that sends the message again is counted once: each
// tracker knows what it had.
func (g *Group) each(id SessionKey, take func(t *Tracker, own SessionKey) error) error {
	g.work.RLock()
	defer g.work.RUnlock()
	members, all := g.ready(id)
	if !all {
		return ErrWaiting
	}
	known := false
	var failed []error
	for t, own := range members {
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
