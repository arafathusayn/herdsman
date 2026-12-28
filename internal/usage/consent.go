package usage

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
)

var (
	// ErrNoSignIn is a yes from nobody.
	ErrNoSignIn = errors.New("usage: nobody is signed in")
	// ErrOtherQuestion is a yes to a question that would be another one by now.
	ErrOtherQuestion = errors.New("usage: the sign-in or the addresses have changed since the question")
)

// Consent is what a person said yes to: that an organisation gets how they use
// their own account at one service. It holds for the sign-in that it was given in,
// and for the addresses that were shown. Nothing else gets anything under it.
type Consent struct {
	Service   string
	SignIn    string   // names one sign-in; a renewed token is still the same one
	Addresses []string // in order
	// Series names the totals that began with it. Another yes begins new ones, so
	// that nobody gets what was used before they were named.
	Series string
}

// Reaches returns those of the addresses that get the reports in a sign-in.
func (c Consent) Reaches(signIn string, addresses []string) (out []string) {
	if signIn == "" || c.SignIn != signIn {
		return nil
	}
	for _, address := range addresses {
		if slices.Contains(c.Addresses, address) {
			out = append(out, address)
		}
	}
	return out
}

// Consents keeps what the person of one organisation said yes to. All the calls of
// Agree are in one transaction of it.
type Consents interface {
	// SignIn names the sign-in of now. It is empty when nobody is signed in or the
	// sign-in has ended.
	SignIn() (string, error)
	// Consent returns the one for a service; false is none.
	Consent(service string) (Consent, bool, error)
	// Put replaces the one for its service.
	Put(Consent) error
}

// Revision names what a question about personal reports shows: the sign-in and the
// addresses. It says nothing about them to anybody.
func Revision(signIn string, addresses []string) string {
	return digest(append([]string{"personal reports", signIn}, slices.Sorted(slices.Values(addresses))...)...)
}

// Agree notes a yes to the question that revision names. The addresses are those of
// the settings now. A yes to what is on already changes nothing.
func Agree(in Consents, service string, addresses []string, revision string) error {
	signIn, err := in.SignIn()
	switch {
	case err != nil:
		return err
	case signIn == "":
		return ErrNoSignIn
	case revision != Revision(signIn, addresses):
		return ErrOtherQuestion
	}
	addresses = slices.Compact(slices.Sorted(slices.Values(addresses)))
	held, found, err := in.Consent(service)
	if err != nil {
		return err
	}
	if found && held.SignIn == signIn && slices.Equal(held.Addresses, addresses) {
		return nil
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return err
	}
	return in.Put(Consent{Service: service, SignIn: signIn, Addresses: addresses, Series: hex.EncodeToString(random)})
}

// NotAgreed says whether an address came after what a person said yes to: there is a
// yes, and none names it. It returns the service of one. A person who was never asked
// agreed to the addresses of their own settings, by signing in with them.
func NotAgreed(agreed []Consent, address string) (service string, yes bool) {
	if len(agreed) == 0 || slices.ContainsFunc(agreed, func(c Consent) bool { return slices.Contains(c.Addresses, address) }) {
		return "", false
	}
	return agreed[0].Service, true
}
