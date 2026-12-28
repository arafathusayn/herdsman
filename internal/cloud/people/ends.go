package people

import (
	"context"
	"sync"
	"time"
)

// EndAccess signs a person out everywhere. They may sign in again.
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

// TakeBack lets a removed person sign in again. Tokens from before do not come back.
func (s *Service) TakeBack(ctx context.Context, id string) error {
	return s.end(ctx, id, func(_ context.Context, p *Person) error {
		if p.State != Removed {
			return ErrNotRemoved
		}
		p.State = Active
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
		p.Email = ""
		return nil
	})
}

// end stops everything of a person in one transaction, and then the open answers.
func (s *Service) end(ctx context.Context, id string, change func(context.Context, *Person) error) error {
	var generation int64
	err := s.o.Store.Write(ctx, func(ctx context.Context, tx Tx) error {
		now, err := s.clock.now()
		if err != nil {
			return err
		}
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
		if now.After(p.Ended) {
			p.Ended = now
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
	done := func() {
		s.open.drop(f)
		cancel()
	}
	// It is on the list first. An end after this question finds it there.
	if err := s.watch(ctx, who, cancel); err != nil {
		done()
		return nil, nil, err
	}
	return ctx, done, nil
}

// watch asks whether the subject still counts, and again until the context ends.
func (s *Service) watch(ctx context.Context, who Subject, cancel context.CancelFunc) error {
	if err := s.o.Store.Read(ctx, func(_ context.Context, v View) error { return s.Confirm(v, who) }); err != nil {
		return err
	}
	// The time as it is, not in whole milliseconds, or the answer would end after it.
	s.o.Clock.AfterFunc(min(who.until.Sub(s.o.Clock.Now()), askAgain), func() {
		if ctx.Err() == nil && s.watch(ctx, who, cancel) != nil {
			cancel()
		}
	})
	return nil
}

type following struct {
	who    Subject
	cancel context.CancelFunc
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
