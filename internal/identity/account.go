package identity

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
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

	mu      sync.Mutex
	closed  bool
	attempt *Attempt // the sign-in that is under way
	change  int      // goes up with every sign-in and sign-out
	tokens  Tokens
}

// item says whose grant it is. The database and the keychain cannot change in one
// step, so after a crash between them the two can be of different people. Then
// the grant is not used, and the person signs in again.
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

// Token returns an ID token of the person who is signed in, a new one when the
// last is about to end.
func (a *Account) Token(ctx context.Context) (string, error) {
	a.renewing.Lock()
	defer a.renewing.Unlock()
	p, r, grant, change, err := a.toRenew(ctx)
	if errors.Is(err, ErrEnded) {
		return "", errors.Join(err, a.end(ctx, change))
	}
	if err != nil || p == nil {
		return a.current(change), err
	}
	got, err := p.Refresh(ctx, grant) // Without the lock: a sign-out does not wait for it.
	if errors.Is(err, ErrEnded) {
		return "", errors.Join(err, a.end(ctx, change))
	}
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.change != change:
		return "", ErrOvertaken
	case !got.Person.same(r.Person):
		return "", errors.New("the provider answered for somebody else")
	case !a.Now().Before(got.Expires):
		return "", errors.New("the provider gave a token that has ended; look at the clock of this machine")
	}
	if got.Grant != grant {
		// The provider may have ended the old one, so this is done in any case.
		ctx, cancel := tidy(ctx)
		defer cancel()
		if err := a.save(ctx, r.Person, r.Client, got.Grant); err != nil {
			return "", err
		}
	}
	a.tokens = got
	return got.ID, nil
}

// toRenew returns what a renewal needs, and no provider when the token of before
// is still good.
func (a *Account) toRenew(ctx context.Context) (Provider, Record, Grant, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, found, err := a.People.Read()
	if err != nil {
		return nil, r, Grant{}, a.change, err
	}
	if !found {
		return nil, r, Grant{}, a.change, ErrSignedOut
	}
	p, err := a.Provider()
	if err != nil {
		return nil, r, Grant{}, a.change, err
	}
	if r.Client != p.Client() {
		// Other settings can come back, so this is no end for good.
		return nil, r, Grant{}, -1, ErrEnded
	}
	if r.Ended {
		return nil, r, Grant{}, a.change, ErrEnded
	}
	if a.tokens.ID != "" && a.Now().Add(early).Before(a.tokens.Expires) {
		return nil, r, Grant{}, a.change, nil
	}
	g, err := a.grant(ctx, r)
	return p, r, g, a.change, err
}

func (a *Account) current(change int) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.change != change {
		return ""
	}
	return a.tokens.ID
}

// end notes that the sign-in is of no use, unless it is another one by now.
func (a *Account) end(ctx context.Context, change int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.change != change {
		return nil
	}
	a.tokens = Tokens{}
	ctx, cancel := tidy(ctx)
	defer cancel()
	return errors.Join(a.People.End(), a.Secrets.Delete(ctx, a.Item))
}

// SignOut forgets the person on this machine first, and then tells the provider.
// told is why the provider could not be told; the person is signed out anyway.
func (a *Account) SignOut(ctx context.Context) (told, err error) {
	p, grant, told, err := a.forget(ctx)
	if p != nil && err == nil {
		ctx, cancel := tidy(ctx)
		defer cancel()
		told = p.Revoke(ctx, grant)
	}
	return told, err
}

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
	return p, g, told, a.Secrets.Delete(ctx, a.Item)
}

// Tidy removes an item that a sign-out left when it was interrupted.
func (a *Account) Tidy(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, found, err := a.People.Read(); err != nil || found {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	return a.Secrets.Delete(ctx, a.Item)
}
