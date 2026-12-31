package usage

import (
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"
)

// inRAM keeps what waits for the outbox until the daemon stops, and the states of the
// sessions that nobody resumed yet. That of any other is with its tracker.
type inRAM struct {
	mu     sync.Mutex
	states map[SessionKey]State
	rows   []kept // the oldest first
	seq    int64
	lost   time.Time
}

type kept struct {
	seq int64
	Handover
}

// InRAM returns the memory of a daemon. A session that is over needs it for
// its last report. When more than MaxWaiting wait, those that were written longest ago go.
func InRAM() Memory { return Left(Part{}) }

// Part is what a daemon that stops leaves of an organisation to the next one.
type Part struct {
	States  []State    // of the sessions that go on
	Waiting []Handover // what the outbox does not have, the oldest first
	Lost    time.Time  // since when counts can be missing
}

// Left returns an InRAM that begins with what an earlier daemon left.
func Left(p Part) Memory {
	m := &inRAM{states: map[SessionKey]State{}, lost: p.Lost}
	for _, s := range p.States {
		m.states[s.Key] = s
	}
	for _, h := range p.Waiting {
		m.seq++
		m.rows = append(m.rows, kept{m.seq, h})
	}
	return m
}

// Save implements Memory.
func (m *inRAM) Save(records []Record, keep func(Handover) bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if keep != nil {
		m.rows = slices.DeleteFunc(m.rows, func(k kept) bool { return !keep(k.Handover) })
	}
	lost := false
	for _, r := range records {
		if r.State != nil {
			if _, there := m.states[r.State.Key]; there {
				m.states[r.State.Key] = *r.State
			}
		}
		lost = lost || r.Lost
		for _, one := range r.single() {
			e := &one.Events[0]
			m.rows = slices.DeleteFunc(m.rows, func(k kept) bool {
				old := k.Events[0]
				if old.ID != e.ID || old.To[0] != e.To[0] || old.Origin.key() != e.Origin.key() {
					return false
				}
				*e = e.over(old)
				return true
			})
			m.seq++
			m.rows = append(m.rows, kept{m.seq, one})
		}
	}
	if over := len(m.rows) - MaxWaiting; over > 0 {
		m.rows, lost = slices.Delete(m.rows, 0, over), true
	}
	if lost && m.lost.IsZero() {
		m.lost = time.Now().UTC()
	}
	return nil
}

// Sessions implements Memory.
func (m *inRAM) Sessions() ([]SessionKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Collect(maps.Keys(m.states)), nil
}

// Load implements Memory.
func (m *inRAM) Load(session SessionKey) (State, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, there := m.states[session]
	return s, there, nil
}

// End implements Memory.
func (m *inRAM) End(session SessionKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.states, session)
	return nil
}

// Clear implements Memory.
func (m *inRAM) Clear(h Handover) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, one := range h.single() {
		m.rows = slices.DeleteFunc(m.rows, func(k kept) bool {
			if one.Events[0].Origin.key() != k.Events[0].Origin.key() {
				return false
			}
			one.Events[0].Origin = k.Events[0].Origin // The same report can have two numbers that named its account.
			return reflect.DeepEqual(k.Handover, one)
		})
	}
	return nil
}

// Pending implements Memory.
func (m *inRAM) Pending(after int64, limit int) (waiting []Handover, last int64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range m.rows {
		if k.seq > after && len(waiting) < limit {
			waiting, last = append(waiting, k.Handover), k.seq
		}
	}
	return waiting, last, nil
}

// Lost implements Memory.
func (m *inRAM) Lost() (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lost, nil
}

// single is a handover for each event and address.
func (h Handover) single() (out []Handover) {
	for _, e := range h.Events {
		for _, to := range e.To {
			e.To = []string{to}
			out = append(out, Handover{Service: h.Service, Binding: h.Binding, Events: []Event{e}})
		}
	}
	return out
}
