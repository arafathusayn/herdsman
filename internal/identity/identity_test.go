package identity_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

const item = "sign-in/acme"

// fake is a provider, a keychain and a database.
type fake struct {
	client  string
	tokens  identity.Tokens
	err     error
	calls   int
	revoked string
	// during runs while a person is in the browser or a token is renewed.
	during func()
	secret bool   // the provider demands a client secret
	given  string // the one that it got

	secrets map[string]string
	loads   error // of the keychain
	broken  error
	saved   func() // after a save

	person  *identity.Record
	peopleE error
}

func (f *fake) Client() string { return f.client }

func (f *fake) SignIn(ctx context.Context, with identity.Dialog) (identity.Tokens, error) {
	got, err := f.tokens, f.err
	with.Show("https://id.example/authorize")
	if f.secret {
		if f.given, err = with.Secret(ctx); err != nil {
			return identity.Tokens{}, err
		}
	}
	if during := f.during; during != nil {
		f.during = nil
		during()
	}
	return got, errors.Join(err, ctx.Err())
}

func (f *fake) Refresh(context.Context, identity.Grant) (identity.Tokens, error) {
	f.calls++
	if during := f.during; during != nil {
		f.during = nil
		during()
	}
	return f.tokens, f.err
}

func (f *fake) Revoke(_ context.Context, g identity.Grant) error { f.revoked = g.Refresh; return f.err }

func (f *fake) Load(_ context.Context, n string) ([]byte, error) {
	if err := errors.Join(f.loads, f.broken); err != nil {
		return nil, err
	}
	if s, ok := f.secrets[n]; ok {
		return []byte(s), nil
	}
	return nil, identity.ErrNoSecret
}

func (f *fake) Save(ctx context.Context, n string, s []byte) error {
	if err := errors.Join(ctx.Err(), f.broken); err != nil {
		return err
	}
	f.secrets[n] = string(s)
	if f.saved != nil {
		f.saved()
	}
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
	return strings.Contains(f.secrets[item], `"refresh":"`+refresh+`"`)
}

// is says who is signed in.
func (f *fake) is(p identity.Person) bool { return f.person != nil && f.person.Person == p }

type people struct{ *fake }

func (p people) Read() (identity.Record, bool, error) {
	if p.person == nil {
		return identity.Record{}, false, nil
	}
	return *p.person, true, nil
}

func (p people) SignIn(q identity.Person, client string) error {
	if p.peopleE == nil {
		p.person = &identity.Record{Person: q, Client: client}
	}
	return p.peopleE
}
func (p people) End() error     { p.person.Ended = true; return nil }
func (p people) SignOut() error { p.person = nil; return nil }

var (
	now = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	ada = identity.Person{Issuer: "i", Subject: "1", Email: "ada@example.org"}
	bob = identity.Person{Issuer: "i", Subject: "2", Email: "ada@example.org"}
)

func tokens(p identity.Person, id, refresh string, hours time.Duration) identity.Tokens {
	return identity.Tokens{Person: p, ID: id, Expires: now.Add(hours * time.Hour), Grant: identity.Grant{Refresh: refresh}}
}

func account(f *fake, at *time.Time) *identity.Account {
	return &identity.Account{Item: item, Secrets: f, People: people{f}, Now: func() time.Time { return *at },
		Provider: func() (identity.Provider, error) {
			if f.client == "" {
				return nil, errors.New("not set up")
			}
			p := *f // The settings of this moment.
			return &settled{fake: f, client: p.client}, nil
		}}
}

// settled is the provider as the settings named it at one moment.
type settled struct {
	*fake
	client string
}

func (s *settled) Client() string { return s.client }

func setup() (*fake, *identity.Account, *time.Time) {
	at := now
	f := &fake{client: "c", secrets: map[string]string{}, tokens: tokens(ada, "id1", "r1", 1)}
	return f, account(f, &at), &at
}

func signIn(ctx context.Context, a *identity.Account) (identity.Person, error) {
	t, err := a.Begin()
	if err != nil {
		return identity.Person{}, err
	}
	if _, err := t.Address(ctx); err != nil {
		return identity.Person{}, err
	}
	who, _, err := t.Finish(ctx, "")
	return who, err
}

func signedIn(t *testing.T) (*fake, *identity.Account, *time.Time) {
	t.Helper()
	f, a, at := setup()
	if p, err := signIn(t.Context(), a); err != nil || p != ada || !f.has("r1") {
		t.Fatal(p, err)
	}
	return f, a, at
}

func TestATokenIsRenewedBeforeItEnds(t *testing.T) {
	_, nobody, _ := setup()
	if _, err := nobody.Token(t.Context()); !errors.Is(err, identity.ErrSignedOut) {
		t.Fatal(err)
	}
	f, a, at := signedIn(t)
	if got, err := a.Token(t.Context()); err != nil || got != "id1" || f.calls != 0 {
		t.Errorf("%q, %v, %d", got, err, f.calls)
	}
	*at = now.Add(59 * time.Minute)
	f.tokens = tokens(ada, "id2", "r1", 2)
	if got, err := a.Token(t.Context()); err != nil || got != "id2" || !f.has("r1") {
		t.Errorf("%q, %v", got, err)
	}
	// The caller goes away while the provider changes the grant.
	*at = now.Add(2 * time.Hour)
	f.tokens = tokens(ada, "id3", "r2", 3)
	ctx, cancel := context.WithCancel(t.Context())
	f.during = cancel
	if got, err := a.Token(ctx); err != nil || got != "id3" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	// Somebody else with the same email is somebody else.
	*at = now.Add(3 * time.Hour)
	f.tokens = tokens(bob, "id4", "r3", 4)
	if got, err := a.Token(t.Context()); err == nil || got != "" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	f.tokens = tokens(ada, "id5", "r2", 3) // It has ended already.
	if got, err := a.Token(t.Context()); err == nil || got != "" {
		t.Errorf("%q, %v", got, err)
	}
	f.err = identity.ErrEnded
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrEnded) || !f.is(ada) || len(f.secrets) != 0 {
		t.Errorf("%v", err)
	}
	// The end is known after a restart, and the person is not forgotten.
	if p, err := account(f, at).Status(); p != ada || !errors.Is(err, identity.ErrEnded) {
		t.Errorf("%+v, %v", p, err)
	}
}

// A sign-out does not wait for a provider that hangs, and what the provider
// answers after it counts for nobody.
func TestASignOutDuringARenewal(t *testing.T) {
	f, a, at := signedIn(t)
	*at = now.Add(time.Hour)
	for _, answer := range []error{nil, identity.ErrEnded} {
		f.tokens, f.err = tokens(ada, "id2", "r2", 3), answer
		f.during = func() {
			f.err = nil
			if _, err := a.SignOut(t.Context()); err != nil {
				t.Error(err)
			}
			if _, err := signIn(t.Context(), a); err != nil {
				t.Error(err)
			}
			f.err = answer
		}
		if got, err := a.Token(t.Context()); err == nil || got != "" || !f.is(ada) || f.person.Ended || !f.has("r2") {
			t.Errorf("%q, %v, %+v", got, err, f.person)
		}
		f.err, *at = nil, now.Add(3*time.Hour)
	}
}

func TestAFailedSignInChangesNothing(t *testing.T) {
	for name, worse := range map[string]func(f *fake){
		"the provider":     func(f *fake) { f.err = errors.New("no") },
		"no refresh token": func(f *fake) { f.tokens.Grant.Refresh = "" },
		"the keychain":     func(f *fake) { f.broken = errors.New("no") },
		"the database":     func(f *fake) { f.peopleE = errors.New("no") },
		"no settings":      func(f *fake) { f.client = "" },
	} {
		for _, before := range []string{"", "r0"} {
			f, a, _ := setup()
			if before != "" {
				f.secrets[item] = before
			}
			worse(f)
			if _, err := signIn(t.Context(), a); err == nil || f.person != nil || f.secrets[item] != before {
				t.Errorf("%s: %v, %+v", name, err, f)
			}
		}
	}
}

func TestSignOutWorksWithoutTheProvider(t *testing.T) {
	for name, worse := range map[string]func(f *fake){
		"cannot be reached": func(f *fake) { f.err = errors.New("no") },
		"other settings":    func(f *fake) { f.client = "other" },
		"no settings":       func(f *fake) { f.client = "" },
		"the keychain":      func(f *fake) { f.loads = errors.New("no") },
	} {
		f, a, _ := signedIn(t)
		worse(f)
		told, err := a.SignOut(t.Context())
		if err != nil || told == nil || f.person != nil || len(f.secrets) != 0 {
			t.Errorf("%s: %v, %v, %+v", name, told, err, f)
		}
	}
	f, a, _ := signedIn(t)
	if told, err := a.SignOut(t.Context()); told != nil || err != nil || f.revoked != "r1" {
		t.Errorf("%v, %v", told, err)
	}
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrSignedOut) {
		t.Error(err)
	}
}

// What a sign-in brings counts only while it is the newest thing that happened.
func TestALaterStepOvertakesASignIn(t *testing.T) {
	for name, step := range map[string]func(a *identity.Account, f *fake){
		"a sign-out": func(a *identity.Account, _ *fake) { _, _ = a.SignOut(context.Background()) },
		"a sign-in": func(a *identity.Account, f *fake) {
			f.tokens = tokens(bob, "id2", "r2", 1)
			if _, err := signIn(context.Background(), a); err != nil {
				t.Error(err)
			}
		},
		"other settings": func(_ *identity.Account, f *fake) { f.client = "other" },
		"no settings":    func(_ *identity.Account, f *fake) { f.client = "" },
		"the end of all": func(a *identity.Account, _ *fake) { go a.Close(); time.Sleep(20 * time.Millisecond) },
	} {
		f, a, _ := setup()
		f.during = func() { step(a, f) }
		if _, err := signIn(t.Context(), a); !errors.Is(err, identity.ErrOvertaken) || f.has("r1") || f.is(ada) {
			t.Errorf("%s: %v, %+v", name, err, f)
		}
	}
}

func TestASignInThatNobodyClaims(t *testing.T) {
	f, a, _ := signedIn(t)
	f.tokens = tokens(bob, "id2", "r2", 1)
	left, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // The browser is done, and nobody asks.
	if !f.is(ada) || !f.has("r1") {
		t.Error("it counts although nobody claimed it")
	}
	ctx, cancel := context.WithCancel(t.Context())
	f.saved = cancel // The caller goes away in the last moment.
	if _, _, err := left.Finish(ctx, ""); !errors.Is(err, context.Canceled) || !f.is(ada) || !f.has("r1") {
		t.Errorf("%v, %+v", err, f.person)
	}
	f.saved = nil
	if _, _, err := left.Finish(t.Context(), ""); !errors.Is(err, identity.ErrOvertaken) {
		t.Errorf("a second claim: %v", err)
	}
	// One that was finished is not told again after a sign-out.
	done, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := done.Finish(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SignOut(t.Context()); err != nil {
		t.Fatal(err)
	}
	if who, _, err := done.Finish(t.Context(), ""); !errors.Is(err, identity.ErrOvertaken) || who != (identity.Person{}) {
		t.Errorf("%v, %v", who, err)
	}
	a.Close()
	if _, err := a.Begin(); err == nil {
		t.Error("it began after the end")
	}
}

func TestTheClientsSecretIsAskedFor(t *testing.T) {
	f, a, _ := setup()
	f.secret = true
	at, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, wants, err := at.Finish(t.Context(), ""); err != nil || !wants {
		t.Fatal(wants, err)
	}
	if who, wants, err := at.Finish(t.Context(), "s3"); err != nil || wants || who != ada || f.given != "s3" {
		t.Fatal(who, wants, err)
	}
	// A person who gives none ends it.
	if at, err = a.Begin(); err != nil {
		t.Fatal(err)
	}
	if _, wants, _ := at.Finish(t.Context(), ""); !wants {
		t.Fatal("it does not ask")
	}
	at.Cancel()
	if _, _, err := at.Finish(t.Context(), "s3"); !errors.Is(err, identity.ErrOvertaken) {
		t.Error(err)
	}
}

// A crash between the keychain and the database leaves two people.
func TestAGrantOfSomebodyElseIsNotUsed(t *testing.T) {
	f, a, at := signedIn(t)
	f.person.Person = bob
	*at = now.Add(time.Hour)
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrEnded) || f.calls != 0 || !f.person.Ended {
		t.Errorf("%v, %d calls", err, f.calls)
	}
	f, a, _ = signedIn(t)
	f.person = nil // Nobody at all: the item goes.
	if err := a.Tidy(t.Context()); err != nil || len(f.secrets) != 0 {
		t.Errorf("%v, %v", err, f.secrets)
	}
}

// Settings that change and change back do not cost the sign-in.
func TestOtherSettingsAndBack(t *testing.T) {
	f, a, _ := signedIn(t)
	f.client = "other"
	if _, err := a.Token(t.Context()); !errors.Is(err, identity.ErrEnded) {
		t.Error(err)
	}
	if _, err := a.Status(); !errors.Is(err, identity.ErrEnded) {
		t.Error(err)
	}
	f.client = "c"
	if got, err := a.Token(t.Context()); err != nil || got != "id1" {
		t.Errorf("%q, %v", got, err)
	}
}
