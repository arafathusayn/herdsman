package usage

import (
	"bytes"
	"cmp"
	"errors"
	"slices"
	"time"
)

// visit is what one Flush has left to do at a tracker.
type visit struct {
	*Tracker
	name     string
	sessions []*session // in order
	rows     bool
}

// round gives each tracker a turn after the other, for one piece of work. It begins after
// the name that was looked at last, also when that one had nothing, failed or was slow.
func round(trackers map[string]*Tracker, last *string, clock func() time.Time) (err error) {
	var visits []*visit
	for name, t := range trackers {
		visits = append(visits, t.visit(name))
	}
	slices.SortFunc(visits, func(a, b *visit) int { return cmp.Compare(a.name, b.name) })
	next := max(0, slices.IndexFunc(visits, func(v *visit) bool { return v.name > *last }))
	visits = slices.Concat(visits[next:], visits[:next])
	b := newBudget(clock) // The looks, which wait for messages, take nothing of it.
	for len(visits) > 0 && b.more() {
		v := visits[0]
		visits, *last = visits[1:], v.name
		more, failed := v.turn(b)
		if err = errors.Join(err, failed); more {
			visits = append(visits, v)
		}
	}
	return err
}

// visit looks at the clock for every session.
func (t *Tracker) visit(name string) *visit {
	t.work.RLock()
	defer t.work.RUnlock()
	sessions := t.all()
	for _, s := range sessions {
		s.mu.Lock()
		if !s.over {
			t.look(s)
		}
		s.mu.Unlock()
	}
	slices.SortFunc(sessions, func(a, b *session) int { return bytes.Compare(a.Key[:], b.Key[:]) })
	return &visit{t, name, sessions, !t.unchecked}
}

// next takes the session after the one that was looked at last, by this Flush or by another
// one at the same time. The caller holds v.place.
func (v *visit) next() *session {
	at := max(0, slices.IndexFunc(v.sessions, func(s *session) bool { return string(s.Key[:]) > v.place.session }))
	s := v.sessions[at]
	v.sessions, v.place.session = slices.Delete(v.sessions, at, at+1), string(s.Key[:])
	return s
}

// turn does one piece of work. Sessions and stored reports take turns too, and when one
// kind has nothing the other gets the turn. It returns false when nothing is left.
func (v *visit) turn(b *budget) (more bool, err error) {
	v.place.Lock()
	defer v.place.Unlock()
	for range 2 {
		step := v.nextSession
		if v.place.rows {
			step = v.nextRow
		}
		if worked, err := step(b); worked || err != nil {
			return v.rows || len(v.sessions) > 0, err
		}
	}
	return false, nil
}

// settled ends the visit when the memory cannot follow the settings. The caller holds
// t.work for writing, and can have waited for it.
func (v *visit) settled(b *budget) (err error) {
	if !v.closed && b.more() {
		if err = v.settle(); err != nil {
			b.left--
			v.sessions, v.rows = nil, false
		}
	}
	return err
}

func (v *visit) nextSession(b *budget) (worked bool, err error) {
	v.work.Lock()
	err = v.settled(b)
	v.work.Unlock()
	for len(v.sessions) > 0 && !worked && b.more() {
		v.place.rows = true
		worked = v.flush(v.next(), b)
	}
	v.place.rows = v.place.rows || len(v.sessions) == 0
	return worked, err
}

// nextRow holds the tracker from the settings to the end of the report. A failure ends the
// rows of this visit: the next one would mostly fail too.
func (v *visit) nextRow(b *budget) (worked bool, err error) {
	v.work.Lock()
	defer v.work.Unlock()
	at := &v.place
	if err := v.settled(b); err != nil || v.closed || !v.rows || !b.more() {
		at.rows = v.rows
		return false, err
	}
	at.rows = false
	if at.tries >= MaxWaiting { // New ones can come for good, and one of before waits.
		at.row, at.tries = 0, 0
	}
	waiting, seq, err := v.memory.Pending(at.row, 1)
	if err == nil && len(waiting) == 0 && at.row > 0 {
		at.row, at.tries = 0, 0
		waiting, seq, err = v.memory.Pending(0, 1)
	}
	if v.rows = err == nil && len(waiting) > 0; !v.rows {
		return false, err
	}
	b.left--
	err = v.hand(waiting[0])
	if v.rows = err == nil; errors.Is(err, ErrNoSignIn) {
		return true, nil // It is the next one again.
	}
	at.row, at.tries = seq, at.tries+1
	return true, err
}
