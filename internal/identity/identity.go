// Package identity keeps people signed in at the providers that their settings
// name. It holds the rules and the ports. The provider's protocol, the system's
// keychain and the database are adapters around it.
//
// The refresh token goes to the keychain alone and the ID token stays in memory.
// No error of this package holds a token, a code or an address with one.
package identity

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrSignedOut says that nobody is signed in.
	ErrSignedOut = errors.New("nobody is signed in")
	// ErrEnded says that a sign-in is of no use any more: the provider ended it, or
	// the settings name another provider, client or claim now.
	ErrEnded = errors.New("this sign-in has ended")
	// ErrNoSecret says that the keychain works and has nothing of that name.
	ErrNoSecret = errors.New("the keychain has nothing of that name")
	// ErrOvertaken says that something else came before a step ended: a later
	// sign-in, a sign-out or a change of the settings.
	ErrOvertaken = errors.New("another sign-in, a sign-out or a change of the settings came in between")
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

// Dialog is the person at the other end of a sign-in.
type Dialog interface {
	// Show gives them the address to open in their browser.
	Show(address string)
	// Secret asks for the client's secret, when the provider says that it misses
	// one.
	Secret(ctx context.Context) (string, error)
}

// Provider signs people in at one client of one provider.
type Provider interface {
	// Client names the provider, the client and what a person must have there. A
	// grant of another one is not used.
	Client() string
	// SignIn waits until the person has been at the provider.
	SignIn(ctx context.Context, with Dialog) (Tokens, error)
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

// Record is what is remembered of a sign-in, besides the grant.
type Record struct {
	// ID names this one sign-in. Each has another, also of the same person, and it is
	// in the keychain's item too. A renewal keeps it. It is no secret.
	ID     string
	Person Person
	Client string // as Provider names it
	Ended  bool   // the provider ended it
}

// Holds says whether the sign-in is of use for a client.
func (r Record) Holds(client string) bool { return r.ID != "" && !r.Ended && r.Client == client }

// Deleted counts what waited to be sent and went with a sign-in.
type Deleted struct {
	Personal int64 // about the person's own account
	Other    int64
}

// People remembers who is signed in.
type People interface {
	Read() (Record, bool, error)
	// SignIn forgets what waits for somebody else, and what was for one sign-in only,
	// and counts it in the same step. It changes nothing when ctx is over by the time
	// that it may write. The count means nothing when there is an error.
	SignIn(ctx context.Context, r Record) (Deleted, error)
	// End notes that the sign-in is of no use any more. What waits is kept.
	End() error
	// SignOut forgets the person and all that waits for them, and remembers that
	// the keychain's item has to go. It does so when nobody is signed in too.
	SignOut() error
	// Cleaned says that the item is gone after a SignOut.
	Cleaned() error
}
