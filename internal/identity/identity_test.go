package identity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

type fake struct {
	tokens  identity.Tokens
	err     error
	calls   int
	revoked string

	secrets map[string]string
	broken  error

	person  *identity.Person
	peopleE error
}

func (f *fake) SignIn(context.Context, func(string)) (identity.Tokens, error) { return f.tokens, f.err }
func (f *fake) Refresh(context.Context, string) (identity.Tokens, error) {
	f.calls++
	return f.tokens, f.err
}
func (f *fake) Revoke(_ context.Context, r string) error { f.revoked = r; return f.err }
func (f *fake) Load(_ context.Context, n string) (string, error) {
	if s, ok := f.secrets[n]; ok || f.broken != nil {
		return s, f.broken
	}
	return "", identity.ErrNoSecret
}
func (f *fake) Save(_ context.Context, n, s string) error {
	if f.broken == nil {
		f.secrets[n] = s
	}
	return f.broken
}
func (f *fake) Delete(_ context.Context, n string) error { delete(f.secrets, n); return f.broken }

type people struct{ *fake }

func (p people) Read() (identity.Person, bool, error) {
	if p.person == nil {
		return identity.Person{}, false, nil
	}
	return *p.person, true, nil
}
func (p people) SignIn(q identity.Person) error {
	if p.peopleE == nil {
		p.person = &q
	}
	return p.peopleE
}
func (p people) SignOut() error { p.person = nil; return nil }

var (
	now = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	ada = identity.Person{Issuer: "i", Subject: "1", Email: "ada@example.org"}
	bob = identity.Person{Issuer: "i", Subject: "2", Email: "ada@example.org"}
)

func setup() (*fake, *identity.Account, *time.Time) {
	f := &fake{secrets: map[string]string{}, tokens: identity.Tokens{Person: ada, ID: "id1", Expires: now.Add(time.Hour), Refresh: "r1"}}
	at := now
	return f, &identity.Account{Provider: f, Secrets: f, People: people{f}, Now: func() time.Time { return at }}, &at
}

func TestATokenIsRenewedBeforeItEnds(t *testing.T) {
	f, a, at := setup()
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrSignedOut) {
		t.Fatal(err)
	}
	if p, err := a.SignIn(t.Context(), nil); err != nil || p != ada {
		t.Fatal(p, err)
	}
	if got, err := a.Token(t.Context()); err != nil || got != "id1" || f.calls != 0 {
		t.Errorf("%q, %v, %d", got, err, f.calls)
	}
	*at = now.Add(59 * time.Minute)
	f.tokens = identity.Tokens{Person: ada, ID: "id2", Expires: now.Add(2 * time.Hour)}
	if got, err := a.Token(t.Context()); err != nil || got != "id2" || f.secrets[identity.RefreshToken] != "r1" {
		t.Errorf("%q, %v", got, err)
	}
	*at = now.Add(2 * time.Hour)
	f.tokens = identity.Tokens{Person: ada, ID: "id3", Expires: now.Add(3 * time.Hour), Refresh: "r2"}
	if got, err := a.Token(t.Context()); err != nil || got != "id3" || f.secrets[identity.RefreshToken] != "r2" {
		t.Errorf("%q, %v", got, err)
	}
	// Somebody else with the same email is somebody else.
	*at = now.Add(3 * time.Hour)
	f.tokens = identity.Tokens{Person: bob, ID: "id4", Expires: now.Add(4 * time.Hour), Refresh: "r3"}
	if got, err := a.Token(t.Context()); err == nil || got != "" || f.secrets[identity.RefreshToken] != "r2" {
		t.Errorf("%q, %v", got, err)
	}
	f.err = identity.ErrEnded
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrEnded) || f.person == nil {
		t.Errorf("%v", err)
	}
}

func TestAFailedSignInChangesNothing(t *testing.T) {
	for name, worse := range map[string]func(f *fake){
		"the provider":     func(f *fake) { f.err = errors.New("no") },
		"no refresh token": func(f *fake) { f.tokens.Refresh = "" },
		"the keychain":     func(f *fake) { f.broken = errors.New("no") },
		"the database":     func(f *fake) { f.peopleE = errors.New("no") },
	} {
		for _, before := range []string{"", "r0"} {
			f, a, _ := setup()
			if before != "" {
				f.secrets[identity.RefreshToken] = before
			}
			worse(f)
			if _, err := a.SignIn(t.Context(), nil); err == nil || f.person != nil || f.secrets[identity.RefreshToken] != before {
				t.Errorf("%s: %v, %+v", name, err, f)
			}
		}
	}
}

func TestSignOutWorksWithoutTheProvider(t *testing.T) {
	f, a, _ := setup()
	if _, err := a.SignIn(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	f.err = errors.New("cannot be reached")
	told, err := a.SignOut(t.Context())
	if err != nil || told == nil || f.person != nil || len(f.secrets) != 0 || f.revoked != "r1" {
		t.Errorf("%v, %v, %+v", told, err, f)
	}
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrSignedOut) {
		t.Error(err)
	}
}
