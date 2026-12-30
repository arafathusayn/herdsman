package identity_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

const item = "sign-in/acme"

// fake is a provider, a keychain and a database.
type fake struct {
	client  atomic.Pointer[string] // in the settings; an attempt looks at any time
	tokens  identity.Tokens
	err     error
	calls   int
	revoked string
	browser chan struct{} // a person who takes their time, until it is closed
	// during runs while a person is in the browser or a token is renewed.
	during func()
	secret bool   // the provider demands a client secret
	given  string // the one that it got

	secrets map[string]string
	loads   error // of the keychain
	broken  error
	stuck   error  // of a deletion
	saved   func() // after a save

	person  *identity.Record
	left    bool // the item has to go
	peopleE error
	waited  identity.Deleted // goes with the next sign-in
}

func (f *fake) set(client string) { f.client.Store(&client) }

func (f *fake) SignIn(ctx context.Context, with identity.Dialog) (identity.Tokens, error) {
	got, err := f.tokens, f.err
	with.Show("https://id.example/authorize")
	if f.secret {
		if f.given, err = with.Secret(ctx); err != nil {
			return identity.Tokens{}, err
		}
	}
	if f.browser != nil {
		select {
		case <-f.browser:
		case <-ctx.Done():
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
	if err := errors.Join(ctx.Err(), f.broken, f.stuck); err != nil {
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

func (p people) SignIn(ctx context.Context, r identity.Record) (identity.Deleted, error) {
	if err := ctx.Err(); err != nil {
		return identity.Deleted{}, err
	}
	if p.peopleE == nil {
		p.person, p.left = &r, false
	}
	return p.waited, p.peopleE
}
func (p people) End() error     { p.person.Ended = true; return nil }
func (p people) SignOut() error { p.person, p.left = nil, true; return nil }
func (p people) Cleaned() error { p.left = false; return nil }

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
			client := *f.client.Load() // The settings of this moment.
			if client == "" {
				return nil, errors.New("not set up")
			}
			return &settled{fake: f, client: client}, nil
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
	f := &fake{secrets: map[string]string{}, tokens: tokens(ada, "id1", "r1", 1)}
	f.set("c")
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
	if _, _, err := nobody.Token(t.Context(), ""); !errors.Is(err, identity.ErrSignedOut) {
		t.Fatal(err)
	}
	f, a, at := signedIn(t)
	if _, got, err := a.Token(t.Context(), ""); err != nil || got != "id1" || f.calls != 0 {
		t.Errorf("%q, %v, %d", got, err, f.calls)
	}
	*at = now.Add(59 * time.Minute)
	f.tokens = tokens(ada, "id2", "r1", 2)
	if _, got, err := a.Token(t.Context(), ""); err != nil || got != "id2" || !f.has("r1") {
		t.Errorf("%q, %v", got, err)
	}
	// The caller goes away while the provider changes the grant.
	*at = now.Add(2 * time.Hour)
	f.tokens = tokens(ada, "id3", "r2", 3)
	ctx, cancel := context.WithCancel(t.Context())
	f.during = cancel
	if _, got, err := a.Token(ctx, ""); err != nil || got != "id3" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	// Somebody else with the same email is somebody else.
	*at = now.Add(3 * time.Hour)
	f.tokens = tokens(bob, "id4", "r3", 4)
	if _, got, err := a.Token(t.Context(), ""); err == nil || got != "" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	f.tokens = tokens(ada, "id5", "r5", 3) // It has ended already, and the grant is good.
	if _, got, err := a.Token(t.Context(), ""); err == nil || got != "" || !f.has("r5") {
		t.Errorf("%q, %v", got, err)
	}
	f.err = identity.ErrEnded
	if _, _, err := a.Token(t.Context(), ""); !errors.Is(err, identity.ErrEnded) || !f.is(ada) || len(f.secrets) != 0 {
		t.Errorf("%v", err)
	}
	// The end is known after a restart, and the person is not forgotten.
	if _, _, err := account(f, at).Token(t.Context(), ""); !errors.Is(err, identity.ErrEnded) || !f.is(ada) {
		t.Errorf("%v", err)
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
		if _, got, err := a.Token(t.Context(), ""); err == nil || got != "" || !f.is(ada) || f.person.Ended || !f.has("r2") {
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
		// The database would delete what waits for the person of before.
		"other settings during the save": func(f *fake) { f.saved = func() { f.set("other") } },
		"no settings during the save":    func(f *fake) { f.saved = func() { f.set("") } },
		"no settings":                    func(f *fake) { f.set("") },
	} {
		f, a, _ := setup()
		worse(f)
		if _, err := signIn(t.Context(), a); err == nil || f.person != nil || len(f.secrets) != 0 || f.left {
			t.Errorf("%s, nobody before: %v, %+v", name, err, f.person)
		}
		f, a, _ = signedIn(t)
		f.tokens = tokens(bob, "id2", "r2", 1)
		worse(f)
		if _, err := signIn(t.Context(), a); err == nil || !f.is(ada) || !f.has("r1") {
			t.Errorf("%s, ada before: %v, %+v", name, err, f.person)
		}
	}
}

func TestSignOutWorksWithoutTheProvider(t *testing.T) {
	for name, worse := range map[string]func(f *fake){
		"cannot be reached": func(f *fake) { f.err = errors.New("no") },
		"other settings":    func(f *fake) { f.set("other") },
		"no settings":       func(f *fake) { f.set("") },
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
	if _, _, err := a.Token(t.Context(), ""); !errors.Is(err, identity.ErrSignedOut) {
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
		"other settings": func(_ *identity.Account, f *fake) { f.set("other") },
		"no settings":    func(_ *identity.Account, f *fake) { f.set("") },
		"the end of all": func(a *identity.Account, _ *fake) { go a.Close(); synctest.Wait() },
	} {
		synctest.Test(t, func(t *testing.T) {
			f, a, _ := setup()
			f.during = func() { step(a, f) }
			if _, err := signIn(t.Context(), a); !errors.Is(err, identity.ErrOvertaken) || f.has("r1") || f.is(ada) {
				t.Errorf("%s: %v, %+v", name, err, f.person)
			}
		})
	}
}

func TestASignInThatNobodyClaims(t *testing.T) { synctest.Test(t, testASignInThatNobodyClaims) }

func testASignInThatNobodyClaims(t *testing.T) {
	f, a, _ := signedIn(t)
	f.tokens = tokens(bob, "id2", "r2", 1)
	left, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	synctest.Wait() // The browser is done, and nobody asks.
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

// What a sign-in deleted is known only when it counts.
func TestASignInSaysWhatItDeleted(t *testing.T) {
	f, a, _ := signedIn(t)
	f.waited, f.secret = identity.Deleted{Personal: 3, Other: 2}, true
	begin := func() *identity.Attempt {
		t.Helper()
		at, err := a.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, wants, err := at.Finish(t.Context(), ""); err != nil || !wants || at.Deleted() != (identity.Deleted{}) {
			t.Fatalf("before the secret: %v, %v, %+v", wants, err, at.Deleted())
		}
		return at
	}
	f.peopleE = errors.New("the database is full")
	at := begin()
	if _, _, err := at.Finish(t.Context(), "s3"); !errors.Is(err, f.peopleE) || at.Deleted() != (identity.Deleted{}) {
		t.Errorf("a sign-in that could not be written: %v, %+v", err, at.Deleted())
	}
	f.peopleE = nil
	at = begin()
	if _, _, err := at.Finish(t.Context(), "s3"); err != nil || at.Deleted() != f.waited {
		t.Errorf("%v, %+v", err, at.Deleted())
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
	if _, _, err := a.Token(t.Context(), ""); !errors.Is(err, identity.ErrEnded) || f.calls != 0 || !f.person.Ended {
		t.Errorf("%v, %d calls", err, f.calls)
	}
	f, a, _ = signedIn(t)
	f.person = nil // Nobody at all: the item goes.
	if err := a.Reconcile(t.Context()); err != nil || len(f.secrets) != 0 {
		t.Errorf("%v, %v", err, f.secrets)
	}
}

// The daemon's start asks before anything is collected.
func TestReconcile(t *testing.T) {
	no, later := errors.New("no"), now.Add(time.Hour)
	again := func(f *fake) { // The same person, with another grant.
		f.tokens = tokens(ada, "id2", "r2", 2)
		if _, err := signIn(t.Context(), account(f, &later)); err != nil || !f.has("r2") {
			t.Errorf("%v", err)
		}
	}
	for name, c := range map[string]struct {
		crash func(f *fake)
		err   error
		ended bool
		items int
	}{
		"nothing happened":                {func(*fake) {}, nil, false, 1},
		"no item":                         {func(f *fake) { clear(f.secrets) }, nil, true, 0},
		"somebody else's item":            {func(f *fake) { f.person.Person = bob }, nil, true, 0},
		"an item of another client":       {func(f *fake) { f.person.Client = "other" }, nil, true, 0},
		"an item that nobody can read":    {func(f *fake) { f.secrets[item] = "x" }, nil, true, 0},
		"an end that left its item":       {func(f *fake) { f.person.Ended = true }, nil, true, 0},
		"a keychain that does not answer": {func(f *fake) { f.loads = no }, no, false, 1},
		"other settings":                  {func(f *fake) { f.set("other") }, nil, false, 1},
		"a crash before the database had the next sign-in": {func(f *fake) {
			before := *f.person
			again(f)
			f.person = &before
		}, nil, true, 0},
		"a crash after the next sign-in": {again, nil, false, 1},
		"a record without an ID": {func(f *fake) {
			f.person.ID = ""
			f.secrets[item] = strings.Replace(f.secrets[item], `"id":"`, `"was":"`, 1)
		}, nil, true, 0},
		"a renewal": {func(f *fake) {
			f.tokens = tokens(ada, "id2", "r2", 2)
			if _, got, err := account(f, &later).Token(t.Context(), ""); err != nil || got != "id2" || !f.has("r2") {
				t.Errorf("%q, %v", got, err)
			}
		}, nil, false, 1},
	} {
		f, _, at := signedIn(t)
		c.crash(f)
		if err := account(f, at).Reconcile(t.Context()); !errors.Is(err, c.err) || f.person == nil || f.person.Ended != c.ended || len(f.secrets) != c.items {
			t.Errorf("%s: %v, %+v, %d items", name, err, f.person, len(f.secrets))
		}
	}
	// The first sign-in of all: its item has to go should the person never come.
	f, a, _ := setup()
	marked := false
	f.saved = func() { marked = f.left }
	if _, err := signIn(t.Context(), a); err != nil || !marked || f.left {
		t.Errorf("%v, marked: %v, then %v", err, marked, f.left)
	}
}

// A keychain that cannot delete is asked again, and the provider is told anyway.
func TestASignOutThatLeavesItsItem(t *testing.T) {
	f, a, at := signedIn(t)
	f.stuck = errors.New("no")
	if told, err := a.SignOut(t.Context()); told != nil || !errors.Is(err, f.stuck) || f.person != nil || !f.left || f.revoked != "r1" {
		t.Errorf("%v, %v, %+v", told, err, f.person)
	}
	again := account(f, at)
	if err := again.Reconcile(t.Context()); !errors.Is(err, f.stuck) || !f.left {
		t.Errorf("%v, %v", err, f.left)
	}
	f.stuck = nil
	if err := again.Reconcile(t.Context()); err != nil || f.left || len(f.secrets) != 0 {
		t.Errorf("%v, %v", err, f.left)
	}
}

func TestOtherSettingsEndAWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, client := range []string{"other", ""} {
			f, a, _ := setup()
			f.browser = make(chan struct{})
			at, err := a.Begin()
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			f.set(client)
			if _, _, err := at.Finish(t.Context(), ""); !errors.Is(err, identity.ErrOvertaken) || time.Since(began) > 2*time.Second {
				t.Errorf("%q: %v after %v", client, err, time.Since(began))
			}
		}
	})
}

func TestTheClientsSecretGoesToNoOtherProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, a, _ := setup()
		f.secret = true
		at, err := a.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, wants, err := at.Finish(t.Context(), ""); err != nil || !wants {
			t.Fatal(wants, err)
		}
		f.set("other") // Nobody has looked yet.
		if _, _, err := at.Finish(t.Context(), "s3"); !errors.Is(err, identity.ErrOvertaken) || f.given != "" {
			t.Errorf("%v, it got %q", err, f.given)
		}
	})
}

// The account alone says which sign-in is under way, and lets go of each in the end.
func TestTheAttemptThatIsUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, _ := setup()
		begin := func() *identity.Attempt {
			at, err := a.Begin()
			if err != nil {
				t.Fatal(err)
			}
			return at
		}
		first, second := begin(), begin()
		first.Cancel() // It is late, and changes nothing for the second.
		if first.ID == second.ID || a.Attempt(first.ID) != nil || a.Attempt(second.ID) != second || a.Attempt("") != nil {
			t.Error("the second is not the one that is under way")
		}
		if who, _, err := second.Finish(t.Context(), ""); err != nil || who != ada || a.Attempt(second.ID) != nil {
			t.Error(who, err)
		}
		left := begin()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if a.Attempt(left.ID) != nil {
			t.Error("one that nobody claimed is still there")
		}
		if _, _, err := left.Finish(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "in time") {
			t.Error(err)
		}
	})
}

// A token of the client of before is of no use, and its new grant is kept.
func TestOtherSettingsDuringARenewal(t *testing.T) {
	f, a, at := signedIn(t)
	*at = now.Add(time.Hour)
	f.tokens = tokens(ada, "id2", "r2", 3)
	f.during = func() { f.set("other") }
	if _, got, err := a.Token(t.Context(), ""); !errors.Is(err, identity.ErrOvertaken) || got != "" || !f.has("r2") {
		t.Errorf("%q, %v", got, err)
	}
	f.set("c")
	if _, got, err := a.Token(t.Context(), ""); err != nil || got != "id2" || f.calls != 1 {
		t.Errorf("%q, %v, %d calls", got, err, f.calls)
	}
	f.set("") // Never a token with an error, although there is one.
	if _, got, err := a.Token(t.Context(), ""); err == nil || got != "" {
		t.Errorf("%q, %v", got, err)
	}
}

// Settings that change and change back do not cost the sign-in.
func TestOtherSettingsAndBack(t *testing.T) {
	f, a, _ := signedIn(t)
	f.set("other")
	if _, _, err := a.Token(t.Context(), ""); !errors.Is(err, identity.ErrEnded) {
		t.Error(err)
	}
	f.set("c")
	if _, got, err := a.Token(t.Context(), ""); err != nil || got != "id1" {
		t.Errorf("%q, %v", got, err)
	}
}

// Two addresses of one organisation refuse a token at once: it is renewed once.
func TestCallersShareTheRenewalOfARefusedToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, a, _ := signedIn(t)
		f.tokens = tokens(ada, "id2", "r2", 1)
		second := make(chan struct{})
		ask := func() {
			if who, got, err := a.Token(t.Context(), "id1"); err != nil || got != "id2" || who != ada {
				t.Errorf("%v, %q, %v", who, got, err)
			}
		}
		// The second comes while the first renews. A synctest.Wait would not see it
		// wait for a mutex, so the first goes on as soon as the second runs.
		f.during = func() {
			go func() { close(second); ask() }()
			<-second
		}
		ask()
		synctest.Wait()
		if f.calls != 1 {
			t.Errorf("%d renewals", f.calls)
		}
		// One that was refused long ago changes nothing.
		if _, got, err := a.Token(t.Context(), "id1"); err != nil || got != "id2" || f.calls != 1 {
			t.Errorf("%q, %v, %d renewals", got, err, f.calls)
		}
		// A failure for a while is no end, and has no person and no token.
		f.err = errors.New("no")
		if who, got, err := a.Token(t.Context(), "id2"); err == nil || errors.Is(err, identity.ErrEnded) || errors.Is(err, identity.ErrSignedOut) || got != "" || who != (identity.Person{}) {
			t.Errorf("%v, %q, %v", who, got, err)
		}
	})
}

// A provider that is done at once has shown its address.
func TestTheAddressOfASignInThatIsDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, a, _ := setup()
		defer a.Close()
		for range 20 {
			at, err := a.Begin()
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if address, err := at.Address(t.Context()); err != nil || address == "" {
				t.Fatalf("%q, %v", address, err)
			}
		}
	})
}

// The settings are read once more after the keychain has the item, and the caller
// can go away in that moment too.
func TestACallerWhoGoesAwayDuringTheLastLookAtTheSettings(t *testing.T) {
	f, a, _ := signedIn(t)
	f.tokens = tokens(bob, "id2", "r2", 1)
	ctx, cancel := context.WithCancel(t.Context())
	var saved atomic.Bool
	f.saved = func() { saved.Store(true) }
	provider := a.Provider
	a.Provider = func() (identity.Provider, error) {
		if saved.Load() {
			cancel()
		}
		return provider()
	}
	at, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := at.Finish(ctx, ""); !errors.Is(err, context.Canceled) || !f.is(ada) || !f.has("r1") {
		t.Errorf("%v, %+v", err, f.person)
	}
}
