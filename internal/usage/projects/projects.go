// Package projects has the rules about usage per project: which work of a session counts
// for which project of a Cloud, in which run and series, and what ends a run. It reads no
// clock, no file and no network. All of that comes in as values, and a Record goes out.
//
// What is not certain is left out, and the reason is counted on this computer. The Cloud
// has rules of its own for what comes in: see internal/cloud/usage.
package projects

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Book joins the rules. It has what is true now, the present run and the series in it. One
// caller at a time can use it, and gives it the moments in the order in which they were
// read.
type Book struct {
	clock    Watch
	terms    Terms
	list     []Repository // of the last look
	run      *Run         // nil until the next look
	sessions map[string]*Session
	series   map[key]*Record // of the present run
	lost     map[Reason]int
}

// Kept is what has to outlive the daemon. A run does not, and its records are complete
// copies already.
type Kept struct {
	Clock    Watch
	Sessions map[string]Session
}

// Open goes on with what was kept, or begins with the zero Kept. No session counts before
// its folder was looked at again. When the clock cannot be compared with the one that was
// kept, none of them counts any more. See changes what is kept, also when nothing counts, so
// the caller stores it before it goes on.
func Open(kept Kept, now Moment) *Book {
	b := &Book{clock: kept.Clock, sessions: map[string]*Session{}, series: map[key]*Record{}, lost: map[Reason]int{}}
	for id, s := range kept.Sessions {
		s = s.clone()
		s.Checked = false
		b.sessions[id] = &s
	}
	b.See(now)
	return b
}

// Kept gives a copy of what has to be stored.
func (b *Book) Kept() Kept {
	out := Kept{Clock: b.clock, Sessions: map[string]Session{}}
	for id, s := range b.sessions {
		out.Sessions[id] = s.clone()
	}
	return out
}

// Lost says how many numbers were left out for each reason. It is for this computer only.
func (b *Book) Lost() map[Reason]int { return maps.Clone(b.lost) }

// Running gives the present run. False means that work waits for the next look.
func (b *Book) Running() (Run, bool) {
	if b.run == nil {
		return Run{}, false
	}
	return *b.run, true
}

// See checks the clock. The daemon calls it with each message, and before and after each
// call to the Cloud. A clock that cannot be read is the zero Moment.
func (b *Book) See(now Moment) {
	for _, s := range b.sessions {
		s.note(now)
	}
	if !b.clock.see(now) || b.run != nil && now.Elapsed-b.run.Begun.Elapsed > maxRun {
		b.End()
	}
}

// End ends the run. All totals begin at zero in the next one, under another name. So
// whoever deletes a record that waits has to call it, or a later total brings the work back.
func (b *Book) End() {
	b.run = nil
	clear(b.series)
}

// Use says what counts from now on. Any change ends the run.
func (b *Book) Use(terms Terms) {
	terms = terms.sorted()
	if terms.same(b.terms) {
		return
	}
	b.End()
	b.terms = terms
	for _, s := range b.sessions {
		s.follow(terms)
	}
}

// Look takes the answer of the Cloud about the person's repositories. name is a random one
// for the run that may begin with it, and was never used before. One of another sign-in is
// not looked at, and before any yes nothing is kept.
func (b *Book) Look(look Look, name string) {
	b.See(look.Answered)
	if !b.terms.signedIn() || look.SignIn != b.terms.SignIn || len(b.terms.Yes) == 0 {
		return
	}
	list := sortedList(look.Repositories)
	if b.run != nil && (!slices.Equal(list, b.list) || look.Clock != b.run.Sample.Clock || look.Answered.Elapsed-b.run.Begun.Elapsed >= day) {
		b.End()
	}
	b.list = list
	if b.run != nil {
		return
	}
	if sample, ok := look.sample(); ok && name != "" {
		b.run = &Run{Name: name, Sample: sample, Begun: look.Answered.plain()}
		b.clock.Base = b.run.Begun
	}
}

// Answer takes the verdict of the Cloud about a record. One about an older run says nothing
// about this one, unless the Cloud can no longer date what both were dated by.
func (b *Book) Answer(about Record, verdict Verdict) {
	if b.run == nil {
		return
	}
	switch verdict {
	case Outside, Ahead:
		if about.Run == b.run.Name {
			b.End()
		}
	case Stale:
		if about.Sample.Clock == b.run.Sample.Clock {
			b.End()
		}
	}
}

// Reserve begins a session, before its tool starts. id is the one that the tracker has for
// it. namesAccount says whether the tool names the account that it uses.
func (b *Book) Reserve(id, service string, namesAccount bool, now Moment) {
	b.See(now)
	s := &Session{Service: service, NamesAccount: namesAccount, Reserved: now.plain(), Era: b.clock.Era}
	*s = s.clone()
	s.follow(b.terms)
	s.note(b.clock.Base) // It can be further ahead than now, and the clock may go there again.
	s.note(now)
	b.sessions[id] = s
}

// Confirm says that the tool started. before is what the folder was before the start went
// out, and after is what it is now. Either is nil when Git gave no answer in time. Without
// two equal answers nobody knows where the tool runs, and the session never counts.
func (b *Book) Confirm(id string, before, after *Checkout) {
	s := b.sessions[id]
	if s == nil || s.Confirmed {
		return
	}
	s.Confirmed = true
	if before == nil || after == nil || !before.same(*after) {
		s.Stopped = NotCertain
		return
	}
	s.Checkout, s.Checked = before.clone(), true
}

// Check compares the folder of a session with that of its start. Another answer stops the
// session for good. nil is no answer: what arrives before the next one is left out. Work of
// that time which arrives after it counts, because the folder proved to be the same.
func (b *Book) Check(id string, now *Checkout) {
	s := b.sessions[id]
	if s == nil || !s.Confirmed || s.Stopped != "" {
		return
	}
	if s.Checked = now != nil; s.Checked && !s.Checkout.same(*now) {
		s.Stopped = RemotesChanged
	}
}

// Close forgets a session. Its records stay as they are.
func (b *Book) Close(id string) {
	delete(b.sessions, id)
	maps.DeleteFunc(b.series, func(k key, _ *Record) bool { return k.session == id })
}

// Why gives the reason for which nothing of a session counts now. It is empty when its work
// can count.
func (b *Book) Why(id string) Reason {
	_, _, why := b.place(b.sessions[id])
	return why
}

// place gives the project of a session and the yes for it, also when it does not count now
// for another reason.
func (b *Book) place(s *Session) (Repository, Yes, Reason) {
	if s == nil || !s.Confirmed {
		return Repository{}, Yes{}, NotConfirmed
	}
	where, yes, why := b.terms.place(b.list, s.Checkout)
	switch {
	case s.Stopped != "":
		why = s.Stopped
	case s.Era != b.clock.Era:
		why = SetBack
	case !b.terms.signedIn() || !slices.Contains(b.terms.Services, s.Service):
		why = Resting
	case len(b.terms.Yes) == 0:
		why = NoYes
	case b.run == nil:
		why = NoLook
	case why == "" && !s.Checked:
		why = NotChecked
	}
	return where, yes, why
}

// Take counts what one message of a tool added. The tracker finds out once what is new in
// it, for the reports about people too. now is the present moment, which is later than the
// arrival when the message waited for Confirm. It returns the records that changed.
func (b *Book) Take(id string, message Message, now Moment) []Record {
	b.See(now)
	s := b.sessions[id]
	where, yes, why := b.place(s)
	changed := map[key]bool{}
	for _, p := range message.Points {
		if p.nothing() {
			continue
		}
		// Whose it is comes first: only what is meant to be counted can leave a gap.
		whose, loss := Account(""), Reason("")
		if yes.Project != "" {
			whose, loss = b.terms.whose(s, yes, p.Account)
		}
		if loss == "" {
			loss = why
		}
		if loss == "" {
			loss = b.count(id, whose, where, p, message.Arrived, changed)
		}
		if loss != "" {
			b.lost[loss]++
			b.miss(id, whose, loss, message.Arrived, changed)
		}
	}
	var out []Record
	for k := range changed {
		out = append(out, b.series[k].clone())
	}
	slices.SortFunc(out, Record.compare)
	return out
}

// count adds a point to its series, or says why not. Its numbers stand or fall together.
func (b *Book) count(id string, whose Account, where Repository, p Point, arrived Moment, changed map[key]bool) Reason {
	if why := p.unclear(); why != "" {
		return why
	}
	s := b.sessions[id]
	first, last, why := b.run.span(p, s, arrived)
	if why != "" {
		return why
	}
	date := b.run.date(first)
	if date != b.run.date(last) {
		return Midnight
	}
	k := key{id, whose, date}
	r := b.series[k]
	if r == nil {
		r = &Record{
			Session: digest("project session", id, string(whose)), Service: s.Service, Day: date, Run: b.run.Name,
			Project: where.Project, Membership: where.Membership, Repository: where.ID, Link: where.Link,
			Account: whose, Sample: b.run.Sample, First: first, Last: last, Complete: s.whole(whose, b.run.Name, date),
			Counts: Counts{}, Accounts: map[string]bool{},
		}
		if whose == Own {
			r.Personal = b.terms.Personal[s.Service]
		}
	}
	if why := r.add(p, s.Service, first, last); why != "" {
		return why
	}
	b.series[k] = r
	changed[k] = true
	return ""
}

// miss says in the series of a session that something is missing. whose is empty when nobody
// knows whose the number was.
func (b *Book) miss(id string, whose Account, why Reason, arrived Moment, changed map[key]bool) {
	if b.run == nil || why.excluded() {
		return
	}
	for k, r := range b.series {
		if k.session == id && (whose == "" || k.whose == whose) && r.Complete {
			r.Complete = false
			changed[k] = true
		}
	}
	until := why.until(b.run.date(arrived.Elapsed - b.run.Begun.Elapsed))
	if s := b.sessions[id]; s != nil && until != "" {
		for _, account := range []Account{Company, Own} {
			if whose == "" || whose == account {
				s.lose(account, gap{b.run.Name, until})
			}
		}
	}
}

const day = 24 * time.Hour

func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
