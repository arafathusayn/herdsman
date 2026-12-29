package people

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// SignOut ends the one sign-in that an access or a renewal token came from. Any token that
// the store still knows does it, also a used one, and with a wrong clock too: nobody
// gains by an end. Without such a token there is nothing to end, and the answer is the
// same, so that it tells a stranger nothing. A computer gives its renewal token, which is
// known until the mark.
func (s *Service) SignOut(ctx context.Context, token string) error {
	var family string
	// It looks first, so that a stranger causes no write.
	err := s.o.Store.Read(ctx, func(_ context.Context, v View) error {
		c, ok, err := v.Credential(digest(token))
		if ok {
			family = c.Family
		}
		return err
	})
	if err != nil || family == "" {
		return err
	}
	if err := s.o.Store.Restrict(ctx, func(_ context.Context, tx Tx) error { return tx.EndFamily(family) }); err != nil {
		return err
	}
	s.cutFamily(family)
	return nil
}

// cutFamily ends the open answers of a family that is gone.
func (s *Service) cutFamily(id string) {
	s.open.cut(refuse(AccessEnded), func(who Subject) bool { return who.family == id })
}

// cutReaders ends the open answers of those who lost a right, and not their sign-ins. Those of
// a sign-in that is gone end too.
func (s *Service) cutReaders(l Loss) {
	s.open.cut(refuse(AccessEnded), func(who Subject) bool { return who.family != "" && slices.Contains(l.Families, who.family) })
	s.open.cut(ErrRightsLost, func(who Subject) bool { return l.Everyone || slices.Contains(l.People, who.person) })
}

// Order is a command of an admin about somebody else.
type Order struct {
	// Actor is who gives it: a person, or a name for whoever runs the server. The computer
	// chose the ID, and sends the same one when it did not hear the answer.
	Actor, Computer, ID string
	// Rule names the rule that allows it, as Allowed said. Nobody else fills it in.
	Rule string
	// Allowed asks whether the actor may do it, in the transaction of the change and with
	// its context, and names the rule. It can be called a second time, as Store.Restrict
	// says.
	Allowed func(context.Context) (rule string, err error)
}

// Done says what became of an order that is in force.
type Done struct {
	// Number is that of its receipt.
	Number int64
	// Repeated says that the order was done before, and nothing was done now.
	Repeated bool
}

// Action names an ending where it is written down. A name never changes.
type Action string

// The actions.
const (
	DoEndAccess Action = "person.end_access"
	DoRemove    Action = "person.remove"
	DoTakeBack  Action = "person.restore"
	DoPurge     Action = "person.purge"
)

// Ending is one end of somebody's access, with everything that is needed to do it again on
// an older copy of the state. To take somebody back is one too: they sign in anew.
type Ending struct {
	Action Action
	Person string
	Identity
	At time.Time
	// Undated says that nobody knew the time. At is a guess then.
	Undated bool
}

// AddMissing adds somebody whom an older copy of the store does not know, for a receipt that
// is done again. It has their id and identity, and no email. A new sign-in brings that, and
// finds the same person.
func AddMissing(tx Tx, person string, i Identity, at time.Time) error {
	_, known, err := tx.Person(person)
	if err != nil || known {
		return err
	}
	return tx.SavePerson(Person{ID: person, Identity: i, State: Active, Added: at})
}

// Apply does it, for the first time and after a restore.
func (e Ending) Apply(tx Tx) error {
	p, known, err := tx.Person(e.Person)
	if err != nil {
		return err
	}
	if !known {
		// The copy is from before this person came.
		p = Person{ID: e.Person, Identity: e.Identity, State: Active, Added: e.At}
	}
	switch {
	case (e.Action == DoTakeBack || e.Action == DoPurge) && p.State != Removed:
		return ErrNotRemoved
	case e.Action == DoRemove:
		p.State = Removed
	case e.Action == DoTakeBack:
		p.State, p.Ended = Active, time.Time{}
	case e.Action == DoPurge:
		p.Email, p.EmailFrom = "", time.Time{}
	}
	p.Generation++
	if e.Undated {
		p.Undated = true // It counts all the same. A wrong time would be there for good.
	} else {
		p.end(e.At)
	}
	if err := tx.SavePerson(p); err != nil {
		return err
	}
	return tx.EndFamilies(e.Person)
}

// EndAccess signs a person out everywhere. They may sign in again. Like every end, it works
// whatever the clock does.
func (s *Service) EndAccess(ctx context.Context, o Order, id string) (Done, error) {
	return s.end(ctx, o, DoEndAccess, id)
}

// Remove ends the access and refuses the person until somebody takes them back. The name
// and the records stay.
func (s *Service) Remove(ctx context.Context, o Order, id string) (Done, error) {
	return s.end(ctx, o, DoRemove, id)
}

// TakeBack lets a removed person sign in again. Tokens from before do not come back. It
// needs a clock that is right, and it dates the end anew: that is how an admin helps
// somebody whose end was dated far ahead by a clock that was wrong from the start.
func (s *Service) TakeBack(ctx context.Context, o Order, id string) (Done, error) {
	return s.end(ctx, o, DoTakeBack, id)
}

// Purge takes away what is known of a removed person. The identity stays, because it is
// what refuses them.
func (s *Service) Purge(ctx context.Context, o Order, id string) (Done, error) {
	return s.end(ctx, o, DoPurge, id)
}

// end stops everything of a person in one transaction, and then the open answers.
func (s *Service) end(ctx context.Context, o Order, a Action, id string) (Done, error) {
	if o.Allowed == nil {
		return Done{}, errors.New("people: nobody says that this order is allowed")
	}
	write := s.o.Store.Restrict
	if a == DoTakeBack {
		write = s.o.Store.Write
	}
	var done Done
	var generation int64
	err := write(ctx, func(ctx context.Context, tx Tx) error {
		var err error
		if o.Rule, err = o.Allowed(ctx); err != nil {
			return err
		}
		p, ok, err := tx.Person(id)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNoPerson
		}
		now, wrong := s.clock.now()
		switch {
		case wrong != nil && a == DoTakeBack:
			return wrong
		case wrong != nil:
			now = s.clock.about()
		}
		if a == DoRemove {
			if err := s.o.Admins.MayGo(ctx, id); err != nil {
				return err
			}
		}
		if done, err = s.o.Changes.Do(ctx, o, Ending{Action: a, Person: id, Identity: p.Identity, At: now, Undated: wrong != nil}); err != nil {
			return err
		}
		if !done.Repeated {
			if err := s.o.Waiting.Stop(ctx, id); err != nil {
				return err
			}
		}
		p, _, err = tx.Person(id)
		generation = p.Generation
		return err
	})
	if err != nil {
		return Done{}, err
	}
	// Somebody who came back since then has the new generation and keeps the answer.
	s.open.cut(refuse(AccessEnded), func(who Subject) bool { return who.person == id && who.generation < generation })
	return done, nil
}

// askAgain is how often an open answer is checked against the store and the clock. An
// end in this process cuts it at once; this is for everything else.
const askAgain = time.Minute

// Answer is an answer that stays open.
type Answer struct {
	// Context ends when the access ends or the reader loses a right.
	Context context.Context
	close   func()
	may     func() error
}

// Close is for when the answer is over. It can be called more than once.
func (a *Answer) Close() { a.close() }

// May has to be asked before each part of the answer goes out. A timer can be late, above
// all when the machine slept. This looks at the time itself and does not wait for the
// store. An error also ends the Context.
func (a *Answer) May() error { return a.may() }

// Follow is for an answer that stays open. The caller closes it.
func (s *Service) Follow(ctx context.Context, who Subject) (*Answer, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	f := &following{who: who, cancel: cancel}
	s.open.add(f)
	// The mark has a timer of its own, because a question can wait for a busy store.
	mark := s.clock.at(who.until, func() { f.end(refuse(Expired)) })
	a := &Answer{
		Context: ctx,
		close: func() {
			cancel(nil)
			s.open.drop(f)
			mark()
			f.askLater(ctx, nil)
		},
		may: func() error {
			if _, err := s.inTime(who); err != nil {
				f.end(err)
			}
			return f.why(ctx)
		},
	}
	// It is on the list first. An end after this question finds it there.
	if err := s.watch(ctx, f); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

// watch asks whether the subject still counts, and again until the context ends.
func (s *Service) watch(ctx context.Context, f *following) error {
	// Before the store, which can keep this waiting past the end.
	if _, err := s.inTime(f.who); err != nil {
		return err
	}
	if err := s.o.Store.Read(ctx, func(_ context.Context, v View) error { return s.Confirm(v, f.who) }); err != nil {
		return err
	}
	f.askLater(ctx, func() (stop func()) {
		return s.o.Time.steady.clock.AfterFunc(askAgain, func() {
			if ctx.Err() != nil {
				return
			}
			if err := s.watch(ctx, f); err != nil {
				f.end(err)
			}
		})
	})
	return nil
}

type following struct {
	who    Subject
	cancel context.CancelCauseFunc
	mu     sync.Mutex
	stop   func() // Takes back the next question.
	ended  error
}

// end cancels the answer. That somebody is out goes before a right that they lost.
func (f *following) end(why error) {
	f.mu.Lock()
	if f.ended == nil || errors.Is(f.ended, ErrRightsLost) {
		f.ended = why
	}
	f.mu.Unlock()
	f.cancel(why)
}

// why is nil while the answer may go on.
func (f *following) why(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cmp.Or(f.ended, context.Cause(ctx))
}

// askLater begins to wait for the next question, or stops waiting when the context ended.
func (f *following) askLater(ctx context.Context, wait func() (stop func())) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case ctx.Err() == nil:
		f.stop = wait()
	case f.stop != nil:
		f.stop()
	}
}

// open is the answers that are open now.
type open struct {
	mu  sync.Mutex
	all map[*following]struct{}
}

func (o *open) add(f *following) { o.mu.Lock(); o.all[f] = struct{}{}; o.mu.Unlock() }

func (o *open) drop(f *following) { o.mu.Lock(); delete(o.all, f); o.mu.Unlock() }

func (o *open) cut(why error, which func(Subject) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for f := range o.all {
		if which(f.who) {
			f.end(why)
		}
	}
}
