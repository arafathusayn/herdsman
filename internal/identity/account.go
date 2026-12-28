package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// early is how long before its end a token is not used any more.
	early = 2 * time.Minute
	// patience is how long the keychain has for one step of ours.
	patience = 30 * time.Second
)

// tidy is for a step that has to be done although its caller went away.
func tidy(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), patience)
}

// Account is one sign-in of this installation: one person at one provider. It
// alone changes the person and the keychain's item, whatever the settings become.
// It calls its ports with its lock held, so none of them may wait for a call of the
// account.
type Account struct {
	// Item is its name in the keychain. Two accounts never share one.
	Item string
	// Provider is the one that the settings name at that moment.
	Provider func() (Provider, error)
	Secrets  Secrets
	People   People
	Now      func() time.Time

	// renewing is held while a token is renewed, so that a grant is used once.
	renewing sync.Mutex

	// attempt is the sign-in that is under way. Whoever takes it out ends it.
	attempt atomic.Pointer[Attempt]

	mu     sync.Mutex
	closed bool
	change int // goes up with every sign-in, its end and every sign-out
	tokens Tokens
}

// item says whose grant it is. The database and the keychain cannot change in one
// step, so after a crash between them the two can be of different people. Then
// the grant is not used, and the person signs in again; see Reconcile.
type item struct {
	Client  string `json:"client"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Grant   Grant  `json:"grant"`
}

func (a *Account) save(ctx context.Context, p Person, client string, g Grant) error {
	raw, err := json.Marshal(item{Client: client, Issuer: p.Issuer, Subject: p.Subject, Grant: g})
	if err != nil {
		return err
	}
	return a.Secrets.Save(ctx, a.Item, raw)
}

// grant returns the grant of a sign-in, or ErrEnded when there is none for it.
func (a *Account) grant(ctx context.Context, r Record) (Grant, error) {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	raw, err := a.Secrets.Load(ctx, a.Item)
	if errors.Is(err, ErrNoSecret) {
		return Grant{}, ErrEnded
	}
	if err != nil {
		return Grant{}, err
	}
	var it item
	if json.Unmarshal(raw, &it) != nil || it.Client != r.Client || !r.Person.same(Person{Issuer: it.Issuer, Subject: it.Subject}) || it.Grant.Refresh == "" {
		return Grant{}, ErrEnded
	}
	return it.Grant, nil
}

// Status returns who is signed in. The error is ErrSignedOut for nobody, and
// ErrEnded for a person who has to sign in again; what waits for them is kept.
func (a *Account) Status() (Person, error) {
	r, found, err := a.People.Read()
	if err != nil {
		return Person{}, err
	}
	if !found {
		return Person{}, ErrSignedOut
	}
	p, err := a.Provider()
	if err != nil {
		return r.Person, err
	}
	if !r.Holds(p.Client()) {
		return r.Person, ErrEnded
	}
	return r.Person, nil
}

// Token returns the person who is signed in and an ID token of theirs, a new one
// when the last is about to end. refused is a token that somebody did not take, or
// empty: when it is still the last one, there is a new one too. Callers at the same
// time share it. The error is ErrSignedOut for nobody and ErrEnded for a person who
// has to sign in again; after any other one it can work later.
func (a *Account) Token(ctx context.Context, refused string) (Person, string, error) {
	a.renewing.Lock()
	defer a.renewing.Unlock()
	with, cached, err := a.toRenew(ctx, refused)
	if err != nil {
		return Person{}, "", err
	}
	if cached != "" {
		return with.record.Person, cached, nil
	}
	got, err := with.provider.Refresh(ctx, with.grant) // Without the lock: a sign-out does not wait for it.
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.change != with.change:
		return Person{}, "", ErrOvertaken
	case errors.Is(err, ErrEnded):
		return Person{}, "", errors.Join(err, a.end(ctx))
	case err != nil:
		return Person{}, "", err
	case !got.Person.same(with.record.Person):
		return Person{}, "", errors.New("the provider answered for somebody else")
	}
	if got.Grant != with.grant {
		// The provider may have ended the old one, so this is done in any case.
		ctx, cancel := tidy(ctx)
		defer cancel()
		if err := a.save(ctx, with.record.Person, with.record.Client, got.Grant); err != nil {
			return Person{}, "", err
		}
	}
	a.tokens = got
	p, err := a.Provider()
	switch {
	case err != nil:
		return Person{}, "", err
	case p.Client() != with.record.Client:
		return Person{}, "", ErrOvertaken
	case got.ID == "" || !a.Now().Before(got.Expires):
		return Person{}, "", errors.New("the provider gave a token that has ended; look at the clock of this machine")
	}
	return with.record.Person, got.ID, nil
}

// renewal is what a token is renewed with.
type renewal struct {
	provider Provider
	record   Record
	grant    Grant
	change   int
}

// toRenew returns the token of before while it is of use, or what a renewal needs.
func (a *Account) toRenew(ctx context.Context, refused string) (with renewal, cached string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, found, err := a.People.Read()
	if err != nil {
		return with, "", err
	}
	if !found {
		return with, "", ErrSignedOut
	}
	p, err := a.Provider()
	if err != nil {
		return with, "", err
	}
	if !r.Holds(p.Client()) {
		return with, "", ErrEnded // Nothing is noted: other settings can come back.
	}
	with = renewal{provider: p, record: r, change: a.change}
	if a.tokens.ID != "" && a.tokens.ID != refused && a.Now().Add(early).Before(a.tokens.Expires) {
		return with, a.tokens.ID, nil
	}
	with.grant, err = a.grant(ctx, r)
	if errors.Is(err, ErrEnded) {
		err = errors.Join(err, a.end(ctx))
	}
	return with, "", err
}

// end notes that the sign-in is of no use any more. The caller has the lock.
func (a *Account) end(ctx context.Context) error {
	a.change++
	a.tokens = Tokens{}
	ctx, cancel := tidy(ctx)
	defer cancel()
	return errors.Join(a.People.End(), a.Secrets.Delete(ctx, a.Item))
}

// clean removes the item of nobody. When it fails, People still remembers that
// the item has to go. The caller has the lock.
func (a *Account) clean(ctx context.Context) error {
	if err := a.Secrets.Delete(ctx, a.Item); err != nil {
		return err
	}
	return a.People.Cleaned()
}

// SignOut forgets the person on this machine first, and then tells the provider.
// told is why the provider could not be told; the person is signed out anyway.
func (a *Account) SignOut(ctx context.Context) (told, err error) {
	p, grant, told, err := a.forget(ctx)
	if p != nil {
		ctx, cancel := tidy(ctx)
		defer cancel()
		told = p.Revoke(ctx, grant)
	}
	return told, err
}

// forget returns the provider only when it has to be told.
func (a *Account) forget(ctx context.Context) (p Provider, g Grant, told, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.drop()
	r, found, err := a.People.Read()
	if err != nil {
		return nil, g, nil, err
	}
	if found && !r.Ended {
		var gone error
		if g, gone = a.grant(ctx, r); gone == nil {
			p, gone = a.Provider()
			if gone == nil && p.Client() != r.Client {
				gone = errors.New("the settings name another provider or client now")
			}
			if gone != nil {
				p = nil
			}
		}
		if !errors.Is(gone, ErrEnded) {
			told = gone
		}
	}
	// The person goes first. An item without a person is of no use to anybody.
	if err := a.People.SignOut(); err != nil {
		return nil, g, nil, err
	}
	a.change++
	a.tokens = Tokens{}
	ctx, cancel := tidy(ctx)
	defer cancel()
	if err := a.clean(ctx); err != nil {
		return p, g, told, fmt.Errorf("nobody is signed in any more, but the keychain still has the sign-in; herdsman tries again later: %w", err)
	}
	return p, g, told, nil
}

// Reconcile puts right what a crash left between the database and the keychain.
// A sign-in whose item is missing or somebody else's has ended, and an item that
// nobody is signed in for goes. After an error nothing is known yet, as with a
// keychain that does not answer, and it has to be called again.
func (a *Account) Reconcile(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, found, err := a.People.Read()
	if err != nil {
		return err
	}
	if !found {
		ctx, cancel := context.WithTimeout(ctx, patience)
		defer cancel()
		return a.clean(ctx)
	}
	if !r.Ended {
		if _, err := a.grant(ctx, r); !errors.Is(err, ErrEnded) {
			return err
		}
	}
	return a.end(ctx)
}
