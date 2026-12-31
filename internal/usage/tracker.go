package usage

import (
	"cmp"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// maxHandovers is how often one message is made again because the binding changed. The
// settings and the end of the daemon wait for it meanwhile.
const maxHandovers = 3

const (
	// maxDrain is how many reports Drain hands over while messages and settings wait.
	maxDrain = 10
	// One Flush hands over reports, writes sessions and deletes them at most maxWork times
	// in all, and begins none of it after maxFlush. The next one goes on.
	maxWork  = 100
	maxFlush = 2 * time.Second
)

// budget is what one Flush may still do.
type budget struct {
	left  int
	until time.Time
	clock func() time.Time
}

// newBudget is for one Flush. Without a clock it is that of the computer.
func newBudget(clock func() time.Time) *budget {
	if clock == nil {
		clock = time.Now
	}
	return &budget{maxWork, clock().Add(maxFlush), clock}
}

// half takes half of it away for work that comes first, of the count and of the time.
func (b *budget) half() *budget {
	now := b.clock()
	first := &budget{b.left / 2, now.Add(b.until.Sub(now) / 2), b.clock}
	b.left -= first.left
	return first
}

// take takes one piece of work. Without a budget there is always one.
func (b *budget) take() bool {
	switch {
	case b == nil:
		return true
	case b.left <= 0 || !b.clock().Before(b.until):
		return false
	}
	b.left--
	return true
}

var (
	errChanging = errors.New("usage: the sign-in or the consent keeps changing")
	errOwed     = errors.New("usage: a change of the settings is not stored yet")
)

// Tracker follows the sessions that herdsman started.
type Tracker struct {
	outbox Outbox
	memory Memory
	tools  map[string]Tool
	now    func() time.Time
	// Elapsed names the boot of the computer, and gives the time since a moment of it,
	// with the time that it slept. Nobody can set that clock. It is put in before the
	// first session. Without it no session is resumed under another yes.
	Elapsed func() (boot string, elapsed time.Duration, err error)

	// work is held for reading while something is on its way to the outbox, so
	// that Use and Close can wait for it.
	work   sync.RWMutex
	rules  Rules
	closed bool
	// paused is a tracker that takes nothing in.
	paused bool
	// owed is what the memory does not follow yet. Until it does, nothing is published.
	owed Restriction
	// buried says that the memory still has sessions that nobody may resume.
	buried bool
	behind atomic.Bool // one of the two is there
	used   bool        // Use was called

	// Clock is for the limit of Flush; nil is the clock of the computer.
	Clock func() time.Time

	saving sync.Mutex // one Save at a time; it is taken after the locks of the sessions
	// doubts say what was taken back. The memory can still have it, so nothing of it is
	// handed over until a Save has deleted it.
	doubts doubts

	mu       sync.Mutex
	sessions map[SessionKey]*session
	// ending are sessions that are over, until the memory has their last state or none.
	ending map[SessionKey]*session
}

// New returns a tracker for these tools, by the name of their service.
func New(outbox Outbox, memory Memory, tools map[string]Tool, rules Rules, now func() time.Time) *Tracker {
	return &Tracker{outbox: outbox, memory: memory, tools: tools, rules: rules, now: now, sessions: map[SessionKey]*session{}, ending: map[SessionKey]*session{}}
}

// Reports says whether the owner's settings report a service.
func (t *Tracker) Reports(service string) bool {
	t.work.RLock()
	defer t.work.RUnlock()
	return !t.paused && t.rules.reports(service)
}

// Use changes the rules. A message that is under way goes to the outbox under
// the rules of before, and after Use returns nothing does. What the sessions
// still hold, also those that are over, has to fit the new rules, and so does what the
// memory has. After an error the change is not stored: nothing is published until Use or
// Flush succeeds, and the caller must not count the change as done. The first call is
// always a change, for what the memory has from before.
func (t *Tracker) Use(rules Rules) error {
	t.work.Lock()
	defer t.work.Unlock()
	if t.used && reflect.DeepEqual(rules, t.rules) {
		return t.settle()
	}
	t.used, t.rules = true, rules
	t.owed.Add(rules)
	for _, s := range t.all() {
		s.follow(rules)
	}
	return t.settle()
}

// Pause takes nothing in until Open. The sessions end, because nobody hears what their
// tools use from now on. What they have is kept and handed over as before, with their day
// marked as not complete. It returns how many of them were reported.
func (t *Tracker) Pause() (running int) {
	t.work.Lock()
	defer t.work.Unlock()
	if t.paused || t.closed {
		return 0
	}
	t.paused, t.buried = true, true
	t.mu.Lock()
	sessions := slices.Collect(maps.Values(t.sessions))
	t.mu.Unlock()
	for _, s := range sessions {
		if !s.begun || !t.rules.reports(s.Service) {
			t.drop(s)
			continue
		}
		running++
		s.incomplete(t.now().UTC().Format(time.DateOnly))
		s.add(nil)
		t.rest(s)
	}
	_ = t.settle() // The next Flush or Use tries again.
	return running
}

// Open ends a pause.
func (t *Tracker) Open() {
	t.work.Lock()
	defer t.work.Unlock()
	t.paused = false
}

// Purge forgets all of before: the sessions, what waits, and what is stored. After an error
// it is still owed, and nothing goes out until it is done.
func (t *Tracker) Purge() error {
	t.work.Lock()
	defer t.work.Unlock()
	t.mu.Lock()
	clear(t.sessions)
	clear(t.ending)
	t.mu.Unlock()
	t.owed.Retire()
	t.buried = true
	return t.settle()
}

// settle makes the memory follow what it owes. A report that did not fit any of the
// settings in between is gone, also when the present ones would allow it again. The caller
// holds t.work for writing.
func (t *Tracker) settle() (err error) {
	defer func() { t.behind.Store(err != nil) }()
	if t.owed.Owed() {
		rules := t.owed.Rules()
		parts, err := t.resting(rules)
		if err != nil {
			return err
		}
		for _, s := range t.all() {
			if s.begun && !s.gone && s.open() {
				parts = append(parts, t.whole(s))
			}
		}
		if err := t.store(parts, rules.fits); err != nil {
			return err
		}
	}
	if t.revoking() {
		if err := t.store(nil, nil); err != nil {
			return err
		}
	}
	if t.buried {
		ids, err := t.memory.Sessions()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if t.here(id) {
				continue
			}
			if err := t.memory.End(id); err != nil {
				return err
			}
		}
	}
	t.owed, t.buried = Restriction{}, false
	return nil
}

// revoke takes reports back that the memory can have. The next Save deletes them there.
func (t *Tracker) revoke(which func(doubts)) {
	t.saving.Lock()
	defer t.saving.Unlock()
	if t.doubts == nil {
		t.doubts = doubts{}
	}
	which(t.doubts)
}

func (t *Tracker) revoking() bool {
	t.saving.Lock()
	defer t.saving.Unlock()
	return len(t.doubts) > 0
}

// here says whether a session is one of this tracker, also when it is over.
func (t *Tracker) here(id SessionKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[id] != nil || t.ending[id] != nil
}

// resting makes the sessions that only the memory has follow what is owed: nobody resumed
// them yet. Their reports are in the memory already, and they were not seen now.
func (t *Tracker) resting(rules Rules) (parts []part, err error) {
	if t.buried {
		return nil, nil // They are deleted.
	}
	ids, err := t.memory.Sessions()
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if t.here(id) {
			continue
		}
		state, found, err := t.memory.Load(id)
		if err != nil {
			return nil, err
		}
		s := newSession(state, nil)
		s.begun = true
		s.follow(rules)
		if found && s.unsaved {
			parts = append(parts, part{session: s})
		}
	}
	return parts, nil
}

// all returns the sessions, and those that are over and not finished.
func (t *Tracker) all() []*session {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.AppendSeq(slices.Collect(maps.Values(t.sessions)), maps.Values(t.ending))
}

// Reserve starts to track a session whose tool is about to start, for the person who
// is signed in now. It returns the secret that its messages come with, and keeps only
// its SessionKey. What the messages say waits for Confirm, and is worth nothing
// without it.
func (t *Tracker) Reserve(service string) (secret string, err error) {
	t.work.RLock()
	defer t.work.RUnlock()
	tool, ok := t.tools[service]
	if t.closed || t.paused || !ok || !t.rules.reports(service) {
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
	s := newSession(State{Key: KeyOf(secret), Service: service, ID: digest("session", secret), Started: start, Person: by.Person}, tool)
	s.follow(t.rules)
	if boot, _, err := t.elapsed(); err == nil {
		s.Boot = boot
		t.look(s)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sessions[s.Key] = s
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

// elapsed gives no boot when there is no such clock.
func (t *Tracker) elapsed() (string, time.Duration, error) {
	if t.Elapsed == nil {
		return "", 0, nil
	}
	return t.Elapsed()
}

// look compares the clocks for a session. The elapsed time is read first: a wait between
// the two makes the time of day look further ahead, and never less.
func (t *Tracker) look(s *session) {
	if boot, elapsed, err := t.elapsed(); err == nil && boot != "" && boot == s.Boot {
		s.see(t.now(), elapsed)
	}
}

// Resume takes up a session that an earlier daemon stored and whose tool still runs. It
// returns ErrUnknown for one that is not stored or that End was called for. One that is not
// for the present sign-in or a reported service is deleted, and ErrOff comes back. After
// any other error it is still stored. Messages, End and another Resume of the session wait
// for it.
func (t *Tracker) Resume(id SessionKey) error {
	t.work.RLock()
	defer t.work.RUnlock()
	if t.closed || t.paused {
		return ErrOff
	}
	s := newSession(State{Key: id}, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	t.mu.Lock()
	there, ended := t.sessions[id], t.ending[id] != nil
	if there == nil && !ended {
		t.sessions[id] = s // It is taken before it is read.
	}
	t.mu.Unlock()
	switch {
	case ended:
		return ErrUnknown
	case there != nil:
		there.mu.Lock()
		defer there.mu.Unlock()
		if there.over {
			return ErrUnknown
		}
		return nil
	}
	err := t.restore(s)
	if err != nil {
		s.over, s.gone = true, true
		t.mu.Lock()
		delete(t.sessions, id) // An End that waits deletes it.
		t.mu.Unlock()
		return err
	}
	_ = t.send(s, nil, nil) // After a failure it is written with the next message.
	return nil
}

// restore fills a session with what the memory has of it. The caller holds t.work and s.mu.
func (t *Tracker) restore(s *session) error {
	state, found, err := t.memory.Load(s.Key)
	switch {
	case err != nil:
		return err
	case !found || t.buried:
		return ErrUnknown
	}
	by, err := t.outbox.Binding(t.rules, state.Service)
	if err != nil {
		return err
	}
	tool, known := t.tools[state.Service]
	boot, elapsed, err := t.elapsed()
	if err != nil {
		return err
	}
	// No tool lives on after a boot. Without a clock nobody can tell what is from before
	// another yes.
	dated := boot == state.Boot
	if boot == "" || state.Boot == "" {
		dated = by.Series == state.Series
	}
	if !known || !dated || !t.rules.reports(state.Service) || by.Person != state.Person {
		return cmp.Or(t.memory.End(s.Key), ErrOff)
	}
	s.State, s.tool = state, tool
	s.fill()
	if t.owed.Owed() {
		s.follow(t.owed.Rules())
	}
	t.look(s)
	s.resume(by, t.rules, t.now().UTC(), elapsed)
	return nil
}

// Drain hands over what the memory still has for the outbox, also of sessions that are
// over. It goes only to an address that it was made for, when the present rules allow it,
// and for the person that it is of. All else is deleted. While nobody is signed in it stays.
// After an error what is left waits for the next call. Messages and settings wait for a few
// reports at a time, and not for all.
func (t *Tracker) Drain() error { return t.pages(nil) }

// pages is Drain within a budget.
func (t *Tracker) pages(b *budget) error {
	for after, more := int64(0), true; more; {
		var err error
		if after, more, err = t.drain(after, b); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tracker) drain(after int64, b *budget) (last int64, more bool, err error) {
	// No message may store or deliver a newer report meanwhile.
	t.work.Lock()
	defer t.work.Unlock()
	if t.closed {
		return 0, false, nil
	}
	if err := t.settle(); err != nil {
		return 0, false, err
	}
	waiting, last, err := t.memory.Pending(after, maxDrain)
	if err != nil {
		return 0, false, err
	}
	for _, h := range waiting {
		if !b.take() {
			return 0, false, nil
		}
		if t.rules.fits(h) {
			_, err := t.outbox.Deliver(t.rules, h)
			if errors.Is(err, ErrNoSignIn) {
				return 0, false, nil
			}
			if err != nil {
				return 0, false, err
			}
		}
		if err := t.memory.Clear(h); err != nil {
			return 0, false, err
		}
	}
	return last, len(waiting) == maxDrain, nil
}

// Flush tries again what could not be written or handed over, also of sessions that are
// over. It looks at the clock too, so it is called now and then. Of a lot of work, one
// call does a part.
func (t *Tracker) Flush() error { return t.flushSome(newBudget(t.Clock)) }

// flushSome begins with the sessions, in no order, and leaves half of the budget to the
// reports that only the memory has.
func (t *Tracker) flushSome(b *budget) error {
	if err := t.follow(); err != nil {
		return err
	}
	first := b.half()
	for _, s := range t.all() {
		t.flush(s, first)
	}
	b.left += first.left
	return t.pages(b)
}

func (t *Tracker) follow() error {
	t.work.Lock()
	defer t.work.Unlock()
	if t.closed {
		return nil
	}
	return t.settle()
}

func (t *Tracker) flush(s *session, b *budget) {
	t.work.RLock()
	defer t.work.RUnlock()
	if t.closed || !t.here(s.Key) { // A purge can come between two visits.
		return
	}
	s.mu.Lock()
	if !s.over {
		t.look(s)
	}
	work := s.over || s.begun && t.rules.reports(s.Service) && s.open()
	if work && !b.take() {
		s.mu.Unlock()
		return
	}
	if work && !s.over {
		_ = t.send(s, nil, nil)
	}
	s.mu.Unlock()
	t.finish(s)
}

// Lost is that of the memory.
func (t *Tracker) Lost() (time.Time, error) { return t.memory.Lost() }

// Held says whether reports wait because they cannot be written or handed over.
func (t *Tracker) Held() bool {
	return t.behind.Load() || t.revoking() || slices.ContainsFunc(t.all(), func(s *session) bool { return s.stuck.Load() })
}

// Waits says whether there is anything that the outbox does not have.
func (t *Tracker) Waits() bool {
	t.work.RLock()
	defer t.work.RUnlock()
	open := func(s *session) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.begun && !s.gone && s.waiting()
	}
	rows, _, err := t.memory.Pending(0, 1)
	return t.Held() || err != nil || len(rows) > 0 || slices.ContainsFunc(t.all(), open)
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
	if s.over {
		return ErrOff
	}
	mine, taken := false, false
	var err error
	if t.rules.reports(s.Service) {
		taken, err = t.publish(s, func(by Binding) ([]Event, bool) {
			if mine = by.Person == s.Person; !mine || at == nil {
				return nil, mine
			}
			day := at.UTC().Truncate(24 * time.Hour)
			e := newEvent(EventActive, day, nil, s.Person, day.Format(time.DateOnly))
			e.To, e.Origin.Session = t.rules.Endpoints, id
			return []Event{e}, true
		})
	}
	if taken {
		return nil // It is reported, also when the memory could not clear it.
	}
	if err == nil && !mine {
		err = ErrOff
	}
	if err != nil {
		t.drop(s)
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
	if s.over {
		return
	}
	s.begun, s.unsaved = true, true
	_ = t.send(s, nil, nil) // After a failure it goes out with the next message.
}

// End forgets a session, after a last try to write and to hand over what is left of it.
// When that cannot be written, Flush tries again. One that is only in the memory is deleted
// there, so that no Resume brings it back.
func (t *Tracker) End(id SessionKey) {
	t.work.RLock()
	defer t.work.RUnlock()
	if t.closed {
		return
	}
	t.mu.Lock()
	s := cmp.Or(t.sessions[id], t.ending[id])
	if s == nil {
		s = newSession(State{Key: id}, nil)
		s.gone = true
	}
	delete(t.sessions, id)
	t.ending[id] = s
	t.mu.Unlock()
	t.finish(s)
}

// finish writes the last state of a session that is over, and then deletes it. The caller
// holds t.work and no lock of a session.
func (t *Tracker) finish(s *session) {
	s.mu.Lock() // A message that is under way comes first.
	defer s.mu.Unlock()
	t.mu.Lock()
	ending := t.ending[s.Key] == s // Another call can have finished it.
	t.mu.Unlock()
	if !ending {
		return
	}
	last := s.begun && !s.gone && t.rules.reports(s.Service)
	if last && s.open() {
		_ = t.send(s, nil, nil)
	}
	if s.over = true; !last || !s.unsaved {
		t.drop(s)
	}
}

// drop deletes a session, whatever is left of it. One that the memory cannot delete is
// tried again. The caller holds s.mu.
func (t *Tracker) drop(s *session) {
	s.over = true
	var err error
	if s.begun || s.gone {
		err = t.memory.End(s.Key)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, s.Key)
	if delete(t.ending, s.Key); err != nil {
		s.gone = true
		s.stuck.Store(true)
		t.ending[s.Key] = s
	}
}

// rest ends a session and keeps its reports: they wait in the memory by themselves. What
// cannot be written yet stays here, and is tried again. The caller holds s.mu.
func (t *Tracker) rest(s *session) {
	s.over = true
	clear(s.held)
	if !t.owed.Owed() && t.store([]part{t.whole(s)}, nil) == nil {
		t.drop(s)
		return
	}
	s.unsaved = true
	s.stuck.Store(true)
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, s.Key)
	t.ending[s.Key] = s
}

// Close forgets every session here, as when the person signs out. After it returns,
// nothing more goes to the outbox. The memory keeps what it has: Resume and Drain take
// nothing of it up for another sign-in.
func (t *Tracker) Close() {
	t.work.Lock()
	defer t.work.Unlock()
	t.closed = true
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.sessions)
	clear(t.ending)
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
	if s.over {
		return ErrUnknown
	}
	if !t.rules.reports(s.Service) {
		t.drop(s)
		return ErrUnknown
	}
	now := t.now().UTC()
	t.look(s)
	report, err := read(s.tool, raw, now)
	if err != nil {
		return &BadMessageError{Err: err}
	}
	s.heard.Store(true)
	before := maps.Clone(s.ready)
	used := s.read(report, now)
	if found := s.doubts; found != nil {
		s.doubts = nil
		maps.DeleteFunc(before, func(_ string, e Event) bool { return found.hit(e) })
		if s.begun { // The memory has no limit of any other.
			s.unsaved = true
			t.revoke(func(all doubts) {
				for of, some := range found {
					all.add(of, some...)
				}
			})
		}
	}
	if len(used) == 0 && len(s.left) == 0 && !s.waiting() && !(s.begun && s.open()) {
		return nil
	}
	return t.send(s, used, before)
}

// send adds what was used, writes the state, and gives the outbox what waits. before are the
// limits that waited before a message; nil is for no message. The caller holds t.work and
// s.mu.
func (t *Tracker) send(s *session, used []use, before map[string]Event) error {
	asked, mine, nobody := false, false, false
	_, err := t.publish(s, func(by Binding) ([]Event, bool) {
		asked, nobody = true, by == Binding{}
		if mine = by.Person == s.Person || s.begun && by.Person.Same(s.Person); !mine {
			return nil, false
		}
		if by.Person != s.Person {
			s.Person, s.unsaved = by.Person, true
		}
		s.under(by.Series)
		if by.Series != "" {
			s.add(used)
		}
		used = nil // It was used before any later yes.
		s.tell()
		if !s.begun {
			return nil, true // It waits for begin.
		}
		return s.events(), true
	})
	s.stuck.Store(s.begun && err != nil)
	switch {
	case err != nil && !asked && len(used) > 0:
		// Whether the person tracks their own use is not known, so these numbers
		// do not count. Their days say that something is missing.
		s.miss(used)
		s.lost, s.unsaved = true, true
		return err
	case err != nil:
		return err // What waits goes out with the next message.
	case nobody && s.begun:
		// The same person can come back. What they said yes to does not, and what came
		// after the sign-in ended is of nobody.
		s.forgetDays()
		if before != nil {
			s.ready = before
		}
		t.rest(s)
	case !mine:
		t.drop(s)
	case s.begun:
		s.delivered()
	}
	return nil
}

// publish brings events to the outbox, and nothing goes there that the memory did not
// keep. A confirmed session is written with them, and also without any when it changed.
// prepare makes the events for the binding of now, and is called again when that has
// changed before the outbox took them; false says that the session is not of this person.
// After maxHandovers it gives up, and what waits goes out with the next message. taken
// says that the outbox has them, also with an error. The caller holds t.work and s.mu.
func (t *Tracker) publish(s *session, prepare func(by Binding) ([]Event, bool)) (taken bool, err error) {
	for range maxHandovers {
		by, err := t.outbox.Binding(t.rules, s.Service)
		if err != nil {
			return false, err
		}
		events, mine := prepare(by)
		if !mine || len(events) == 0 && !(s.begun && s.unsaved) {
			return false, nil
		}
		if t.owed.Owed() {
			return false, errOwed
		}
		p := part{s, Handover{Service: s.Service, Binding: by, Events: events}}
		if s.begun {
			p = t.whole(s)
		}
		if err := t.store([]part{p}, nil); err != nil {
			return false, err
		}
		if len(events) == 0 {
			return false, nil
		}
		taken, err = t.outbox.Deliver(t.rules, p.h)
		if err != nil && !s.begun {
			// The start does not count, so nothing of it is reported later.
			t.revoke(func(all doubts) { all.retire(s.Key) })
			_ = t.store(nil, nil)
		}
		if errors.Is(err, ErrNoSignIn) {
			continue // The next look says so, and what waits stays.
		}
		if err != nil {
			return false, err
		}
		if err := t.memory.Clear(p.h); err != nil || taken {
			return taken, err
		}
	}
	return false, errChanging
}

// part is a session with its handover.
type part struct {
	*session
	h Handover
}

// whole is a confirmed session of now, with all that waits.
func (t *Tracker) whole(s *session) part {
	s.Written = t.now().UTC()
	return part{s, s.handover()}
}

// store is the only way to the memory for a state. All that waits of a confirmed session
// goes with it, or the reports would be lost with their numbers counted. The caller holds
// the locks of the sessions, or t.work for writing.
func (t *Tracker) store(parts []part, keep func(Handover) bool) error {
	t.saving.Lock()
	defer t.saving.Unlock()
	records := make([]Record, len(parts), len(parts)+1)
	if fits := keep; len(t.doubts) > 0 {
		records = records[:len(parts)+1] // The last one is for a loss that keep finds.
		keep = func(h Handover) bool {
			e := h.Events[0]
			fit, hit := fits == nil || fits(h), t.doubts.hit(e)
			records[len(parts)].Lost = records[len(parts)].Lost || fit && hit && e.Origin.Replaced
			return fit && !hit
		}
	}
	for i, p := range parts {
		records[i].Handover = p.h
		if p.begun {
			records[i].State, records[i].Lost = &p.State, p.lost
		}
	}
	err := t.memory.Save(records, keep)
	if err == nil {
		t.doubts = nil
	}
	for _, p := range parts {
		if p.begun {
			p.unsaved, p.lost = err != nil, p.lost && err != nil
			p.stuck.Store(err != nil)
		}
	}
	return err
}
