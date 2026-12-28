// Package identity keeps one person signed in at the provider that their
// settings name. It holds the rules and the ports. The provider's protocol, the
// system's keychain and the database are adapters around it.
//
// The refresh token goes to the keychain alone and the ID token stays in memory.
// No error of this package holds a token, a code or an address with one.
package identity

import (
	"context"
	"encoding/json"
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

// Grant is what keeps a sign-in alive. It goes to the keychain as one item.
type Grant struct {
	Refresh string `json:"refresh"`
	// Nonce is of the sign-in. A later token that names one has to name it.
	Nonce string `json:"nonce"`
	// ClientSecret is there when the provider demanded one.
	ClientSecret string `json:"client_secret,omitempty"`
}

// Tokens is what a provider gives after its checks.
type Tokens struct {
	Person  Person
	ID      string // the ID token
	Expires time.Time
	Grant   Grant
}

// Provider signs people in at one client of one provider.
type Provider interface {
	// Client names the client, so that a grant of another one is not used.
	Client() string
	// SignIn shows an address to the person and waits until they have been there.
	SignIn(ctx context.Context, show func(address string)) (Tokens, error)
	// Refresh returns ErrEnded when the grant is of no use any more. It never asks
	// the person anything.
	Refresh(ctx context.Context, g Grant) (Tokens, error)
	// Revoke makes a grant useless, where the provider offers that.
	Revoke(ctx context.Context, g Grant) error
}

// Secrets is the system's keychain. Load returns ErrNoSecret for a name that it
// does not have, and Delete is content with one.
type Secrets interface {
	Load(ctx context.Context, name string) ([]byte, error)
	Save(ctx context.Context, name string, secret []byte) error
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

// Item is the name of the sign-in in the keychain.
const Item = "sign-in"

// item says whose grant it is. The database and the keychain cannot change in one
// step, so after a crash between them the two can be of different people. Then
// the grant is not used, and the person signs in again.
type item struct {
	Client  string `json:"client"`
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	Grant   Grant  `json:"grant"`
}

const (
	// early is how long before its end a token is not used any more.
	early = 2 * time.Minute
	// tidy is how long a step may take that has to be done after a cancellation.
	tidy = 10 * time.Second
)

// ErrOvertaken says that a later sign-in or a sign-out came before this one ended.
var ErrOvertaken = errors.New("another sign-in or a sign-out came in between")

// Account is the sign-in of this installation.
type Account struct {
	Provider Provider
	Secrets  Secrets
	People   People
	Now      func() time.Time

	mu      sync.Mutex
	attempt int
	tokens  Tokens
}

// SignIn signs a person in. A failure leaves whoever was signed in as they were.
func (a *Account) SignIn(ctx context.Context, show func(address string)) (Person, error) {
	a.mu.Lock()
	a.attempt++
	mine := a.attempt
	a.mu.Unlock()

	got, err := a.Provider.SignIn(ctx, show) // It can take minutes.
	if err != nil {
		return Person{}, err
	}
	if got.Grant.Refresh == "" {
		return Person{}, errors.New("the provider gave no refresh token, so this sign-in would end within the hour")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Person{}, err
	}
	if a.attempt != mine {
		return Person{}, ErrOvertaken
	}
	before, err := a.Secrets.Load(ctx, Item)
	if err != nil && !errors.Is(err, ErrNoSecret) {
		return Person{}, err
	}
	err = a.save(ctx, got.Person, got.Grant)
	if err == nil {
		err = a.People.SignIn(got.Person)
	}
	if err != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tidy)
		defer cancel()
		if before == nil {
			return Person{}, errors.Join(err, a.Secrets.Delete(ctx, Item))
		}
		return Person{}, errors.Join(err, a.Secrets.Save(ctx, Item, before))
	}
	a.tokens = got
	return got.Person, nil
}

func (a *Account) save(ctx context.Context, p Person, g Grant) error {
	raw, err := json.Marshal(item{Client: a.Provider.Client(), Issuer: p.Issuer, Subject: p.Subject, Grant: g})
	if err != nil {
		return err
	}
	return a.Secrets.Save(ctx, Item, raw)
}

// grant returns the grant of a person, or ErrEnded when there is none for them.
func (a *Account) grant(ctx context.Context, p Person) (Grant, error) {
	raw, err := a.Secrets.Load(ctx, Item)
	if errors.Is(err, ErrNoSecret) {
		return Grant{}, ErrEnded
	}
	if err != nil {
		return Grant{}, err
	}
	var it item
	if json.Unmarshal(raw, &it) != nil || it.Client != a.Provider.Client() || !p.same(Person{Issuer: it.Issuer, Subject: it.Subject}) || it.Grant.Refresh == "" {
		return Grant{}, ErrEnded
	}
	return it.Grant, nil
}

// Status returns who is signed in. The error is ErrSignedOut for nobody, and
// ErrEnded for a person who has to sign in again; what waits for them is kept.
func (a *Account) Status(ctx context.Context) (Person, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	person, found, err := a.People.Read()
	if err != nil {
		return Person{}, err
	}
	if !found {
		return Person{}, ErrSignedOut
	}
	_, err = a.grant(ctx, person)
	return person, err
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
	a.tokens = Tokens{}
	grant, err := a.grant(ctx, person)
	if err != nil {
		return "", err
	}
	got, err := a.Provider.Refresh(ctx, grant)
	if errors.Is(err, ErrEnded) {
		// Without the item the end is known after a restart too.
		return "", errors.Join(err, a.Secrets.Delete(ctx, Item))
	}
	if err != nil {
		return "", err
	}
	switch {
	case !got.Person.same(person):
		return "", errors.New("the provider answered for somebody else")
	case !a.Now().Before(got.Expires):
		return "", errors.New("the provider gave a token that has ended; look at the clock of this machine")
	}
	if got.Grant != grant {
		if err := a.save(ctx, person, got.Grant); err != nil {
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
	a.attempt++
	person, found, err := a.People.Read()
	if err != nil {
		return nil, err
	}
	var grant Grant
	if found {
		grant, _ = a.grant(ctx, person)
	}
	// The person goes first. An item without a person is of no use to anybody.
	if err := a.People.SignOut(); err != nil {
		return nil, err
	}
	a.tokens = Tokens{}
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), tidy)
	defer cancel()
	err = a.Secrets.Delete(clean, Item)
	if grant.Refresh != "" {
		told = a.Provider.Revoke(clean, grant)
	}
	return told, err
}

// Tidy removes an item that a sign-out left when it was interrupted.
func (a *Account) Tidy(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, found, err := a.People.Read(); err != nil || found {
		return err
	}
	return a.Secrets.Delete(ctx, Item)
}
