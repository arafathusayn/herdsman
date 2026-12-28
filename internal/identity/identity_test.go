package identity_test

import (
	"context"
	"errors"
	"strings"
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
	during  func()
	broken  error

	person   *identity.Person
	peopleE  error
	onPeople func()
}

func (f *fake) Client() string { return "c" }
func (f *fake) SignIn(context.Context, func(string)) (identity.Tokens, error) {
	got := f.tokens
	if f.during != nil {
		f.during()
	}
	return got, f.err
}
func (f *fake) Refresh(context.Context, identity.Grant) (identity.Tokens, error) {
	f.calls++
	return f.tokens, f.err
}
func (f *fake) Revoke(_ context.Context, g identity.Grant) error { f.revoked = g.Refresh; return f.err }
func (f *fake) Load(_ context.Context, n string) ([]byte, error) {
	if s, ok := f.secrets[n]; ok || f.broken != nil {
		return []byte(s), f.broken
	}
	return nil, identity.ErrNoSecret
}
func (f *fake) Save(ctx context.Context, n string, s []byte) error {
	if err := errors.Join(ctx.Err(), f.broken); err != nil {
		return err
	}
	f.secrets[n] = string(s)
	return nil
}
func (f *fake) Delete(ctx context.Context, n string) error {
	if err := errors.Join(ctx.Err(), f.broken); err != nil {
		return err
	}
	delete(f.secrets, n)
	return nil
}

// has says whether the keychain has this refresh token.
func (f *fake) has(refresh string) bool {
	return strings.Contains(f.secrets[identity.Item], `"refresh":"`+refresh+`"`)
}

type people struct{ *fake }

func (p people) Read() (identity.Person, bool, error) {
	if p.person == nil {
		return identity.Person{}, false, nil
	}
	return *p.person, true, nil
}
func (p people) SignIn(q identity.Person) error {
	if p.onPeople != nil {
		p.onPeople()
	}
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
	f := &fake{secrets: map[string]string{}, tokens: identity.Tokens{Person: ada, ID: "id1", Expires: now.Add(time.Hour), Grant: identity.Grant{Refresh: "r1"}}}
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
	f.tokens = identity.Tokens{Person: ada, ID: "id2", Expires: now.Add(2 * time.Hour), Grant: identity.Grant{Refresh: "r1"}}
	if got, err := a.Token(t.Context()); err != nil || got != "id2" || !f.has("r1") {
		t.Errorf("%q, %v", got, err)
	}
	*at = now.Add(2 * time.Hour)
	f.tokens = identity.Tokens{Person: ada, ID: "id3", Expires: now.Add(3 * time.Hour), Grant: identity.Grant{Refresh: "r2"}}
	if got, err := a.Token(t.Context()); err != nil || got != "id3" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	// Somebody else with the same email is somebody else.
	*at = now.Add(3 * time.Hour)
	f.tokens = identity.Tokens{Person: bob, ID: "id4", Expires: now.Add(4 * time.Hour), Grant: identity.Grant{Refresh: "r3"}}
	if got, err := a.Token(t.Context()); err == nil || got != "" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	f.err = identity.ErrEnded
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrEnded) || f.person == nil {
		t.Errorf("%v", err)
	}
	// The end is known after a restart, and the person is not forgotten.
	again := &identity.Account{Provider: f, Secrets: f, People: people{f}, Now: a.Now}
	if p, err := again.Status(t.Context()); p != ada || !errors.Is(err, identity.ErrEnded) {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestAFailedSignInChangesNothing(t *testing.T) {
	for name, worse := range map[string]func(f *fake){
		"the provider":     func(f *fake) { f.err = errors.New("no") },
		"no refresh token": func(f *fake) { f.tokens.Grant.Refresh = "" },
		"the keychain":     func(f *fake) { f.broken = errors.New("no") },
		"the database":     func(f *fake) { f.peopleE = errors.New("no") },
	} {
		for _, before := range []string{"", "r0"} {
			f, a, _ := setup()
			if before != "" {
				f.secrets[identity.Item] = before
			}
			worse(f)
			if _, err := a.SignIn(t.Context(), nil); err == nil || f.person != nil || f.secrets[identity.Item] != before {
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

func TestALaterStepOvertakesASignIn(t *testing.T) {
	for name, step := range map[string]func(a *identity.Account, f *fake) error{
		"a sign-out": func(a *identity.Account, _ *fake) error { _, err := a.SignOut(context.Background()); return err },
		"a sign-in": func(a *identity.Account, f *fake) error {
			f.during, f.tokens = nil, identity.Tokens{Person: bob, ID: "id2", Expires: now.Add(time.Hour), Grant: identity.Grant{Refresh: "r2"}}
			_, err := a.SignIn(context.Background(), nil)
			return err
		},
	} {
		f, a, _ := setup()
		f.during = func() {
			f.during = nil
			if err := step(a, f); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := a.SignIn(t.Context(), nil); !errors.Is(err, identity.ErrOvertaken) || f.has("r1") || f.person != nil && *f.person == ada {
			t.Errorf("%s: %v, %+v", name, err, f)
		}
	}
}

// A crash between the keychain and the database leaves two people.
func TestAGrantOfSomebodyElseIsNotUsed(t *testing.T) {
	f, a, _ := setup()
	if _, err := a.SignIn(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	f.person = &bob
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrEnded) || f.calls != 0 {
		t.Errorf("%v, %d calls", err, f.calls)
	}
	// Nobody at all: the item goes.
	f.person = nil
	if err := a.Tidy(t.Context()); err != nil || len(f.secrets) != 0 {
		t.Errorf("%v, %v", err, f.secrets)
	}
}

func TestACancelledSignInPutsTheOldOneBack(t *testing.T) {
	f, a, _ := setup()
	if _, err := a.SignIn(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.tokens = identity.Tokens{Person: bob, ID: "id2", Expires: now.Add(time.Hour), Grant: identity.Grant{Refresh: "r2"}}
	f.peopleE = errors.New("no")
	f.onPeople = cancel
	if _, err := a.SignIn(ctx, nil); err == nil || !f.has("r1") || *f.person != ada {
		t.Errorf("%v, %+v", err, f)
	}
}

func TestATokenThatHasEndedIsNotGiven(t *testing.T) {
	f, a, at := setup()
	if _, err := a.SignIn(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	*at = now.Add(time.Hour + 10*time.Second)
	if got, err := a.Token(t.Context()); err == nil || got != "" || f.calls != 1 {
		t.Errorf("%q, %v", got, err)
	}
}
