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
		return s.Admins.MayGo(ctx, p.ID)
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

// end stops everything of a person in one transaction, and then the open requests.
func (s *Service) end(ctx context.Context, id string, change func(context.Context, *Person) error) error {
	err := s.Store.Write(ctx, func(ctx context.Context, tx Tx) error {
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
		if now := s.now(); now.After(p.Ended) {
			p.Ended = now
		}
		if err := tx.SavePerson(p); err != nil {
			return err
		}
		if err := tx.EndFamilies(id); err != nil {
			return err
		}
		return s.Waiting.Stop(ctx, id)
	})
	if err == nil {
		s.open.cut(func(f *following) bool { return f.person == id })
	}
	return err
}

// StartEpoch ends everything that was given before a restore, for everybody.
func (s *Service) StartEpoch(ctx context.Context) error {
	err := s.Store.Write(ctx, func(_ context.Context, tx Tx) error {
		inst, err := tx.Installation()
		if err != nil {
			return err
		}
		inst.Epoch++
		if now := s.now(); now.After(inst.Since) {
			inst.Since = now
		}
		if err := tx.SetInstallation(inst); err != nil {
			return err
		}
		return tx.EndEverybody()
	})
	if err == nil {
		s.open.cut(func(*following) bool { return true })
	}
	return err
}

// Follow is for an answer that stays open. Its context ends when the access of the
// subject ends, whatever the reason. The caller calls the function when it is done.
func (s *Service) Follow(ctx context.Context, who Subject) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(ctx)
	f := &following{person: who.person, family: who.family, cancel: cancel}
	s.open.add(f)
	timer := time.AfterFunc(who.until.Sub(s.Now()), cancel)
	done := func() {
		timer.Stop()
		s.open.drop(f)
		cancel()
	}
	// It is on the list first. An end after this question finds it there.
	if err := s.Store.Read(ctx, func(_ context.Context, v View) error { return s.Confirm(v, who) }); err != nil {
		done()
		return nil, nil, err
	}
	return ctx, done, nil
}

type following struct {
	person, family string
	cancel         context.CancelFunc
}

// open is the answers that are open now.
type open struct {
	mu  sync.Mutex
	all map[*following]struct{}
}

func (o *open) add(f *following) { o.mu.Lock(); o.all[f] = struct{}{}; o.mu.Unlock() }

func (o *open) drop(f *following) { o.mu.Lock(); delete(o.all, f); o.mu.Unlock() }

func (o *open) cut(which func(*following) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for f := range o.all {
		if which(f) {
			f.cancel()
		}
	}
}
