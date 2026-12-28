// Package identity keeps one person signed in at the provider that their
// settings name. It holds the rules and the ports. The provider's protocol, the
// system's keychain and the database are adapters around it.
//
// The refresh token goes to the keychain alone and the ID token stays in memory.
// No error of this package holds a token, a code or an address with one.
package identity

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrSignedOut says that nobody is signed in.
	ErrSignedOut = errors.New("nobody is signed in")
	// ErrEnded says that the provider ended the sign-in.
	ErrEnded = errors.New("the provider ended this sign-in")
	// ErrNoSecret says that the keychain works and has nothing of that name.
	ErrNoSecret = errors.New("the keychain has nothing of that name")
)

// Person is somebody at a provider. The issuer and the subject say who it is,
// because an email can move to somebody else.
type Person struct {
	Issuer  string
	Subject string
	Email   string
}

func (p Person) same(q Person) bool { return p.Issuer == q.Issuer && p.Subject == q.Subject }

// Tokens is what a provider gives after its checks.
type Tokens struct {
	Person  Person
	ID      string // the ID token
	Expires time.Time
	Refresh string // empty when the provider keeps the one of before
}

// Provider signs people in.
type Provider interface {
	// SignIn shows an address to the person and waits until they have been there.
	SignIn(ctx context.Context, show func(address string)) (Tokens, error)
	// Refresh returns ErrEnded when the refresh token is of no use any more.
	Refresh(ctx context.Context, refresh string) (Tokens, error)
	// Revoke makes a refresh token useless, where the provider offers that.
	Revoke(ctx context.Context, refresh string) error
}

// Secrets is the system's keychain. Load returns ErrNoSecret for a name that it
// does not have, and Delete is content with one.
type Secrets interface {
	Load(ctx context.Context, name string) (string, error)
	Save(ctx context.Context, name, secret string) error
	Delete(ctx context.Context, name string) error
}

// People remembers who is signed in.
type People interface {
	Read() (Person, bool, error)
	// SignIn forgets what waits for somebody else.
	SignIn(p Person) error
	// SignOut forgets the person and all that waits for them.
	SignOut() error
}

// RefreshToken is the name of the refresh token in the keychain.
const RefreshToken = "refresh-token"

// early is how long before its end a token is not used any more.
const early = 2 * time.Minute

// Account is the sign-in of this installation.
type Account struct {
	Provider Provider
	Secrets  Secrets
	People   People
	Now      func() time.Time

	mu     sync.Mutex
	tokens Tokens
}

// SignIn signs a person in. A failure leaves whoever was signed in as they were.
func (a *Account) SignIn(ctx context.Context, show func(address string)) (Person, error) {
	got, err := a.Provider.SignIn(ctx, show)
	if err != nil {
		return Person{}, err
	}
	if got.Refresh == "" {
		return Person{}, errors.New("the provider gave no refresh token, so this sign-in would end within the hour")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	before, err := a.Secrets.Load(ctx, RefreshToken)
	if err != nil && !errors.Is(err, ErrNoSecret) {
		return Person{}, err
	}
	if err := a.Secrets.Save(ctx, RefreshToken, got.Refresh); err != nil {
		return Person{}, err
	}
	if err := a.People.SignIn(got.Person); err != nil {
		// The keychain must not hold the token of somebody who is not signed in.
		if before == "" {
			return Person{}, errors.Join(err, a.Secrets.Delete(ctx, RefreshToken))
		}
		return Person{}, errors.Join(err, a.Secrets.Save(ctx, RefreshToken, before))
	}
	a.tokens = got
	return got.Person, nil
}

// Token returns an ID token of the person who is signed in, a new one when the
// last is about to end.
func (a *Account) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	person, found, err := a.People.Read()
	if err != nil {
		return "", err
	}
	if !found {
		a.tokens = Tokens{}
		return "", ErrSignedOut
	}
	if a.tokens.ID != "" && a.tokens.Person.same(person) && a.Now().Add(early).Before(a.tokens.Expires) {
		return a.tokens.ID, nil
	}
	refresh, err := a.Secrets.Load(ctx, RefreshToken)
	if errors.Is(err, ErrNoSecret) {
		return "", ErrEnded
	}
	if err != nil {
		return "", err
	}
	got, err := a.Provider.Refresh(ctx, refresh)
	if err != nil {
		return "", err
	}
	if !got.Person.same(person) {
		return "", errors.New("the provider answered for somebody else")
	}
	if got.Refresh != "" && got.Refresh != refresh {
		if err := a.Secrets.Save(ctx, RefreshToken, got.Refresh); err != nil {
			return "", err
		}
	}
	a.tokens = got
	return got.ID, nil
}

// SignOut forgets the person on this machine first, and then tells the provider.
// told is why the provider could not be told; the person is signed out anyway.
func (a *Account) SignOut(ctx context.Context) (told, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	refresh, loadErr := a.Secrets.Load(ctx, RefreshToken)
	if errors.Is(loadErr, ErrNoSecret) {
		loadErr = nil
	}
	a.tokens = Tokens{}
	err = errors.Join(a.People.SignOut(), loadErr)
	if loadErr == nil {
		err = errors.Join(err, a.Secrets.Delete(ctx, RefreshToken))
	}
	if refresh != "" && a.Provider != nil {
		told = a.Provider.Revoke(ctx, refresh)
	}
	return told, err
}
