package identity

import (
	"context"
	"crypto/rand"
	"errors"
	"time"
)

// whole is how long a sign-in may take, from its start until it is claimed.
const whole = 5 * time.Minute

// look is how often an attempt looks whether the settings still name its provider.
const look = time.Second

// Attempt is a sign-in that is under way. What it brings counts only when Finish
// claims it, so nothing changes for a person who went away.
type Attempt struct {
	ID       string // what Account.Attempt finds it by
	account  *Account
	provider Provider
	ctx      context.Context
	cancel   context.CancelFunc
	address  chan string
	wants    chan struct{} // it waits for the client's secret
	secret   chan string
	done     chan struct{} // closed when tokens and err are set
	tokens   Tokens
	err      error
	deleted  Deleted // set when it is claimed
}

// Begin starts a sign-in, which takes the place of one that is under way.
func (a *Account) Begin() (*Attempt, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, ErrOvertaken
	}
	p, err := a.Provider()
	if err != nil {
		return nil, err
	}
	a.drop()
	t := &Attempt{ID: rand.Text(), account: a, provider: p, address: make(chan string, 1), wants: make(chan struct{}), secret: make(chan string), done: make(chan struct{})}
	t.ctx, t.cancel = context.WithTimeout(context.Background(), whole)
	a.attempt.Store(t)
	go func() {
		defer close(t.done)
		t.tokens, t.err = p.SignIn(t.ctx, dialog{t})
	}()
	go t.watch()
	return t, nil
}

// Attempt returns the sign-in that is under way when it has this ID, or nil.
func (a *Account) Attempt(id string) *Attempt {
	if t := a.attempt.Load(); t != nil && t.ID == id {
		return t
	}
	return nil
}

// drop ends the sign-in that is under way. The caller has the lock.
func (a *Account) drop() {
	if t := a.attempt.Swap(nil); t != nil {
		t.cancel()
	}
}

// watch ends the sign-in when the settings name another provider, and lets go of
// what it brought when nobody claims that in time.
func (t *Attempt) watch() {
	tick := time.NewTicker(look)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			t.Cancel()
			return
		case <-tick.C:
			if !t.wanted() {
				t.Cancel()
			}
		}
	}
}

// wanted says whether the settings still name the provider of this sign-in.
func (t *Attempt) wanted() bool {
	p, err := t.account.Provider()
	return err == nil && p.Client() == t.Client()
}

// Close ends the sign-in that is under way, and waits until it is gone. No other
// one can begin.
func (a *Account) Close() {
	a.mu.Lock()
	t := a.attempt.Load()
	a.closed = true
	a.drop()
	a.mu.Unlock()
	if t != nil {
		<-t.done
	}
}

// dialog is the person of an attempt, who comes with Address and Finish.
type dialog struct{ t *Attempt }

func (d dialog) Show(address string) { d.t.address <- address }

func (d dialog) Secret(ctx context.Context) (string, error) {
	select {
	case d.t.wants <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case s := <-d.t.secret:
		if !d.t.wanted() {
			return "", ErrOvertaken // It is not for this provider any more.
		}
		return s, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Client is the client that this sign-in is at.
func (t *Attempt) Client() string { return t.provider.Client() }

// Address waits for the address that the person has to open.
func (t *Attempt) Address(ctx context.Context) (string, error) {
	select {
	case address := <-t.address:
		return address, nil
	case <-t.done:
		select {
		case address := <-t.address: // Both came at once.
			return address, nil
		default:
		}
		defer t.Cancel()
		return "", t.failure()
	case <-ctx.Done():
		t.Cancel()
		return "", ctx.Err()
	}
}

// Finish waits until the person has been at the provider, and signs them in. With
// wantsSecret it has to be called again with the client's secret. A caller that
// goes away ends the sign-in.
func (t *Attempt) Finish(ctx context.Context, secret string) (who Person, wantsSecret bool, err error) {
	if secret != "" {
		select {
		case t.secret <- secret:
		case <-t.done:
		case <-ctx.Done():
			t.Cancel()
			return Person{}, false, ctx.Err()
		}
	}
	select {
	case <-t.wants:
		return Person{}, true, nil
	case <-t.done:
		who, err := t.account.commit(ctx, t)
		return who, false, err
	case <-ctx.Done():
		t.Cancel()
		return Person{}, false, ctx.Err()
	}
}

// Deleted is what the sign-in deleted. It is known when Finish has returned a person.
func (t *Attempt) Deleted() Deleted { return t.deleted }

// Cancel ends the sign-in, unless it is claimed already.
func (t *Attempt) Cancel() {
	if t.account.attempt.CompareAndSwap(t, nil) {
		t.cancel()
	}
}

func (t *Attempt) failure() error {
	if errors.Is(t.err, context.Canceled) {
		return ErrOvertaken // Nobody else cancels it before it is claimed.
	}
	return t.err
}

// commit makes what an attempt brought count. A failure leaves whoever was signed
// in as they were.
func (a *Account) commit(ctx context.Context, t *Attempt) (Person, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	claimed := a.attempt.CompareAndSwap(t, nil)
	defer t.cancel()
	switch {
	case t.err != nil:
		return Person{}, t.failure()
	case errors.Is(t.ctx.Err(), context.DeadlineExceeded):
		return Person{}, errors.New("nobody finished the sign-in in time")
	case !claimed || !t.wanted():
		return Person{}, ErrOvertaken
	}
	got := t.tokens
	if got.Grant.Refresh == "" {
		return Person{}, errors.New("the provider gave no refresh token, so this sign-in would end within the hour")
	}
	_, found, err := a.People.Read()
	if err != nil {
		return Person{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	before, err := a.Secrets.Load(ctx, a.Item)
	if err != nil && !errors.Is(err, ErrNoSecret) {
		return Person{}, err
	}
	if !found {
		// After a crash before the person is written, the item goes.
		if err := a.People.SignOut(); err != nil {
			return Person{}, err
		}
	}
	next := Record{ID: rand.Text(), Person: got.Person, Client: t.Client()}
	err = a.save(ctx, next, got.Grant)
	// This is the last moment to go back: the next step deletes what waits for the
	// person of before.
	if err == nil && !t.wanted() {
		err = ErrOvertaken
	}
	if err == nil {
		t.deleted, err = a.People.SignIn(ctx, next)
	}
	if err != nil {
		t.deleted = Deleted{}
		ctx, cancel := tidy(ctx)
		defer cancel()
		if !found || before == nil {
			return Person{}, errors.Join(err, a.clean(ctx))
		}
		return Person{}, errors.Join(err, a.Secrets.Save(ctx, a.Item, before))
	}
	a.change++
	a.tokens = got
	return got.Person, nil
}
