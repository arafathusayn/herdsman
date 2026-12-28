package people

import (
	"context"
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
		c, _, err := v.Credential(digest(token))
		family = c.Family
		return err
	})
	if err != nil || family == "" {
		return err
	}
	if err := s.o.Store.Write(ctx, func(_ context.Context, tx Tx) error { return tx.EndFamily(family) }); err != nil {
		return err
	}
	s.open.cut(func(who Subject) bool { return who.family == family })
	return nil
}

// EndAccess signs a person out everywhere. They may sign in again. Like every end, it works
// whatever the clock does.
func (s *Service) EndAccess(ctx context.Context, id string) error {
	return s.end(ctx, id, func(context.Context, *Person) error { return nil })
}

// Remove ends the access and refuses the person until somebody takes them back. The name
// and the records stay.
func (s *Service) Remove(ctx context.Context, id string) error {
	return s.end(ctx, id, func(ctx context.Context, p *Person) error {
		p.State = Removed
		return s.o.Admins.MayGo(ctx, p.ID)
	})
}

// TakeBack lets a removed person sign in again. Tokens from before do not come back. It
// needs a clock that is right, and it dates the end anew: that is how an admin helps
// somebody whose end was dated far ahead by a clock that was wrong from the start.
func (s *Service) TakeBack(ctx context.Context, id string) error {
	return s.end(ctx, id, func(_ context.Context, p *Person) error {
		if p.State != Removed {
			return ErrNotRemoved
		}
		if _, err := s.clock.now(); err != nil {
			return err
		}
		p.State, p.Ended = Active, time.Time{}
		return nil
	})
}

// Purge takes away what this package knows of a removed person. The identity stays,
// because it is what refuses them.
func (s *Service) Purge(ctx context.Context, id string) error {
	return s.end(ctx, id, func(_ context.Context, p *Person) error {
		if p.State != Removed {
			return ErrNotRemoved
		}
		p.Email, p.EmailFrom = "", time.Time{}
		return nil
	})
}

// end stops everything of a person in one transaction, and then the open answers.
func (s *Service) end(ctx context.Context, id string, change func(context.Context, *Person) error) error {
	var generation int64
	err := s.o.Store.Write(ctx, func(ctx context.Context, tx Tx) error {
		p, ok, err := tx.Person(id)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNoPerson
		}
		if err := change(ctx, &p); err != nil {
			return err
		}
		p.Generation++
		generation = p.Generation
		if now, err := s.clock.now(); err == nil {
			p.end(now)
		} else {
			p.Undated = true // It counts all the same. A wrong time would be there for good.
		}
		if err := tx.SavePerson(p); err != nil {
			return err
		}
		if err := tx.EndFamilies(id); err != nil {
			return err
		}
		return s.o.Waiting.Stop(ctx, id)
	})
	if err == nil {
		// Somebody who came back since then has the new generation and keeps the answer.
		s.open.cut(func(who Subject) bool { return who.person == id && who.generation < generation })
	}
	return err
}

// askAgain is how often an open answer is checked against the store and the clock. An
// end in this process cuts it at once; this is for everything else.
const askAgain = time.Minute

// Follow is for an answer that stays open. Its context ends when the access of the
// subject ends, whatever the reason. The caller calls the function when it is done.
func (s *Service) Follow(ctx context.Context, who Subject) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(ctx)
	f := &following{who: who, cancel: cancel}
	s.open.add(f)
	// The mark has a timer of its own, because a question can wait for a busy store.
	mark := s.clock.at(who.until, cancel)
	done := func() {
		cancel()
		s.open.drop(f)
		mark()
		f.askLater(ctx, nil)
	}
	// It is on the list first. An end after this question finds it there.
	if err := s.watch(ctx, f); err != nil {
		done()
		return nil, nil, err
	}
	return ctx, done, nil
}

// watch asks whether the subject still counts, and again until the context ends.
func (s *Service) watch(ctx context.Context, f *following) error {
	if err := s.o.Store.Read(ctx, func(_ context.Context, v View) error { return s.Confirm(v, f.who) }); err != nil {
		return err
	}
	f.askLater(ctx, func() (stop func()) {
		return s.o.Clock.AfterFunc(askAgain, func() {
			if ctx.Err() == nil && s.watch(ctx, f) != nil {
				f.cancel()
			}
		})
	})
	return nil
}

type following struct {
	who    Subject
	cancel context.CancelFunc
	mu     sync.Mutex
	stop   func() // Takes back the next question.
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

func (o *open) cut(which func(Subject) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for f := range o.all {
		if which(f.who) {
			f.cancel()
		}
	}
}
