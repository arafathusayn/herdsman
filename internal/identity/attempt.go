package identity

import (
	"context"
	"errors"
	"time"
)

// whole is how long a sign-in may take, from its start until it is claimed.
const whole = 5 * time.Minute

// Attempt is a sign-in that is under way. What it brings counts only when Finish
// claims it, so nothing changes for a person who went away.
type Attempt struct {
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
	t := &Attempt{account: a, provider: p, address: make(chan string, 1), wants: make(chan struct{}), secret: make(chan string), done: make(chan struct{})}
	t.ctx, t.cancel = context.WithTimeout(context.Background(), whole)
	a.attempt = t
	go func() {
		defer close(t.done)
		t.tokens, t.err = p.SignIn(t.ctx, dialog{t})
	}()
	return t, nil
}

// drop ends the sign-in that is under way. The caller has the lock.
func (a *Account) drop() {
	if a.attempt != nil {
		a.attempt.cancel()
		a.attempt = nil
	}
}

// Close ends the sign-in that is under way, and waits until it is gone. No other
// one can begin.
func (a *Account) Close() {
	a.mu.Lock()
	t := a.attempt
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

// Cancel ends the sign-in, unless it was finished.
func (t *Attempt) Cancel() {
	t.account.mu.Lock()
	defer t.account.mu.Unlock()
	if t.account.attempt == t {
		t.account.attempt = nil
	}
	t.cancel()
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
	if a.attempt != t {
		return Person{}, ErrOvertaken
	}
	a.attempt = nil
	defer t.cancel()
	if t.err != nil {
		return Person{}, t.failure()
	}
	if t.ctx.Err() != nil {
		return Person{}, errors.New("nobody finished the sign-in in time")
	}
	got := t.tokens
	if got.Grant.Refresh == "" {
		return Person{}, errors.New("the provider gave no refresh token, so this sign-in would end within the hour")
	}
	client := t.Client()
	if p, err := a.Provider(); err != nil || p.Client() != client {
		return Person{}, ErrOvertaken
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	before, err := a.Secrets.Load(ctx, a.Item)
	if err != nil && !errors.Is(err, ErrNoSecret) {
		return Person{}, err
	}
	err = a.save(ctx, got.Person, client, got.Grant)
	if err == nil {
		err = ctx.Err() // The last moment to go back.
	}
	if err == nil {
		err = a.People.SignIn(got.Person, client)
	}
	if err != nil {
		ctx, cancel := tidy(ctx)
		defer cancel()
		if before == nil {
			return Person{}, errors.Join(err, a.Secrets.Delete(ctx, a.Item))
		}
		return Person{}, errors.Join(err, a.Secrets.Save(ctx, a.Item, before))
	}
	a.change++
	a.tokens = got
	return got.Person, nil
}
