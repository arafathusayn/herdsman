// Package cloudlink keeps the person of this computer signed in to one Herdsman Cloud. It
// is the only owner of that session. It holds the rules and the ports: the provider's
// protocol, the keychain and the file with the note are adapters around it.
//
// Until somebody signs in it opens no connection and asks the keychain nothing.
package cloudlink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

var (
	// ErrOvertaken says that a sign-in is not under way any more.
	ErrOvertaken = errors.New("this sign-in is over: it took more than five minutes, or another sign-in or a sign-out came in between")
	// ErrProofEnded says that the provider gives no more proofs for a grant.
	ErrProofEnded = errors.New("the provider wants the person to sign in again")
	// ErrClientRefused says that the provider refused the client, by its id or its secret,
	// and not the person.
	ErrClientRefused = errors.New("the provider did not take the client or its secret")
	// ErrCloudsSecret is ErrClientRefused when the secret was the one that the Cloud gave.
	// The person cannot repair that.
	ErrCloudsSecret = errors.New("the provider did not take the client's secret that this Cloud gives; the Cloud's admin has to look at the client's file on the server")
)

// Provider is the identity provider of a Cloud, with the client and the domain of an
// organisation.
type Provider struct {
	Issuer   string
	ClientID string
	Domain   string
}

// Grant is what gets new proofs without the person.
type Grant struct {
	Renewal string
	// Nonce is of the sign-in. A later proof that has one has to have this.
	Nonce string
	// ClientSecret is there when the provider demanded one.
	ClientSecret string
}

// Format keeps the secrets out of everything that fmt writes.
func (g Grant) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "a grant") }

// Proof is what a provider says about a person, after its checks.
type Proof struct {
	Subject string // who it is at the provider, because an email can move to somebody else
	Email   string
	IDToken string
	Grant   Grant
}

// Format keeps the token out of everything that fmt writes.
func (p Proof) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "a proof") }

// Dialog is the person at the other end of a sign-in.
type Dialog interface {
	// Show gives them the address to open in their browser.
	Show(address string)
	// Secret asks for the client's secret, when the provider says that it misses one.
	Secret(ctx context.Context) (string, error)
}

// Prover gets proofs from the provider.
type Prover interface {
	// Prove waits until the person has been at the provider. The proof is for this nonce. It
	// returns ErrClientRefused when the provider refuses the client. It asks for the secret
	// only when the provider demands one, and once at most.
	Prove(ctx context.Context, at Provider, nonce string, with Dialog) (Proof, error)
	// Renew gets a new proof and asks the person nothing. It returns ErrProofEnded when
	// that does not work any more.
	Renew(ctx context.Context, at Provider, grant Grant) (Proof, error)
}

// Vault is the system's keychain. It has one item of a name, whole or not at all. After a
// Save that fails it can have either the old one or the new one.
type Vault interface {
	// Load returns nil when there is nothing of that name.
	Load(ctx context.Context, name string) ([]byte, error)
	// Save has read the item again when it returns no error.
	Save(ctx context.Context, name string, secret []byte) error
	// Delete is content with a name that is not there.
	Delete(ctx context.Context, name string) error
}

// Note says without the keychain whether there is anything to look for in it. It has no
// secret and names no person. It also decides which sign-in counts: what the keychain has
// of any other is only good for ending that one at the Cloud.
type Note struct {
	// Computer is the random id of this computer. It stays after a sign-out.
	Computer string
	// Address is the Cloud of everything below, or empty.
	Address string
	// Login is the id of the sign-in that counts, or empty.
	Login string
	// Over are the ids of those that the Cloud still has to end: after a sign-out, after a
	// later sign-in took their place, and while a new one is not finished.
	Over []string
}

// sound says whether a note can be one that this package wrote. An id that counts and has to
// be ended too would end the sign-in that counts.
func (n Note) sound() bool {
	ids := slices.Clone(n.Over)
	if n.Login != "" {
		ids = append(ids, n.Login)
	}
	slices.Sort(ids)
	return len(slices.Compact(slices.Clone(ids))) == len(ids) && !slices.Contains(ids, "") && (len(ids) == 0) == (n.Address == "")
}

func (n Note) same(m Note) bool {
	return n.Computer == m.Computer && n.Address == m.Address && n.Login == m.Login && slices.Equal(n.Over, m.Over)
}

// Notes keeps the note. Read returns the zero Note when there is none. Write puts the new
// one in the place of the old one at once, so that a crash leaves one of the two. When all is
// ready for that it looks at ctx, and after this last look it does not stop any more. It can
// fail after the new one is there, when that may not last through a crash. Another Write
// makes it last.
type Notes interface {
	Read() (Note, error)
	Write(ctx context.Context, note Note) error
}

// Ports is what a Link needs.
type Ports struct {
	Prover Prover
	Vault  Vault
	Notes  Notes
	// Issuer is the only provider that a person is sent to, whatever a Cloud names.
	Issuer string
	// Now is the clock on the wall. It goes on while the computer sleeps.
	Now func() time.Time
	Log func(format string, args ...any)
	// Base carries the requests to the Cloud. Nil is the SDK's own.
	Base http.RoundTripper
}
