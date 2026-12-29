package cloudlink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

const (
	here   = "https://cloud.example"
	issuer = "https://id.example"
)

var errFault = errors.New("a fault of the test")

// google agrees to whoever is asked for.
type google struct {
	mu      sync.Mutex
	person  string
	wants   string // the client's secret that it demands
	away    bool   // nobody comes to the browser
	ended   bool
	fault   error
	rotates bool
	proves  int
	renews  int
	grants  []Grant // those that it was asked to renew with
	made    []string
}

func (g *google) proof(nonce string, grant Grant) Proof {
	token := cloudlinktest.Token(g.person, nonce, time.Now())
	g.made = append(g.made, token)
	return Proof{Subject: g.person, Email: g.person, IDToken: token, Grant: grant}
}

func (g *google) Prove(ctx context.Context, at Provider, nonce string, with Dialog) (Proof, error) {
	g.mu.Lock()
	g.proves++
	wants, away := g.wants, g.away
	g.mu.Unlock()
	if at != (Provider{Issuer: issuer, ClientID: "client", Domain: "example.org"}) {
		return Proof{}, fmt.Errorf("the provider is %v", at)
	}
	with.Show("https://id.example/authorize")
	if away {
		<-ctx.Done()
		return Proof{}, ctx.Err()
	}
	grant := Grant{Renewal: "google-refresh-1", Nonce: nonce}
	if wants != "" {
		secret, err := with.Secret(ctx)
		if err != nil {
			return Proof{}, err
		}
		if secret != wants {
			return Proof{}, errors.New("the provider refused the secret")
		}
		grant.ClientSecret = secret
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.proof(nonce, grant), nil
}

func (g *google) Renew(_ context.Context, _ Provider, grant Grant) (Proof, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.renews++
	g.grants = append(g.grants, grant)
	switch {
	case g.ended:
		return Proof{}, ErrProofEnded
	case g.fault != nil:
		return Proof{}, g.fault
	}
	if g.rotates {
		grant.Renewal = fmt.Sprintf("google-refresh-%d", g.renews+1)
	}
	return g.proof("", grant), nil
}

// chain is a keychain in memory.
type chain struct {
	mu                 sync.Mutex
	items              map[string][]byte
	calls              int
	read, save, delete error
	partly             bool // Save keeps it and fails all the same.
}

func (c *chain) Load(_ context.Context, name string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return c.items[name], c.read
}

func (c *chain) Save(_ context.Context, name string, secret []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.save == nil || c.partly {
		c.items[name] = bytes.Clone(secret)
	}
	return c.save
}

func (c *chain) Delete(_ context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.delete == nil {
		delete(c.items, name)
	}
	return c.delete
}

// paper is the file with the note.
type paper struct {
	note          Note
	reads, writes int
	fault         error
}

func (p *paper) Read() (Note, error) { p.reads++; return p.note, p.fault }

func (p *paper) Write(note Note) error {
	p.writes++
	if p.fault == nil {
		p.note = note
	}
	return p.fault
}

type world struct {
	*testing.T
	*Link
	cloud  *cloudlinktest.Cloud
	google *google
	chain  *chain
	paper  *paper
	log    []string
	logMu  sync.Mutex
}

// in runs a test with a clock of its own. Nobody is signed in.
func in(t *testing.T, test func(*world)) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{T: t, google: &google{person: "ann@example.org"}, chain: &chain{items: map[string][]byte{}}, paper: &paper{},
			cloud: &cloudlinktest.Cloud{Address: here, Now: time.Now, SignInSettings: cloudlinktest.SignInSettings{Issuer: issuer, ClientID: "client", Domain: "example.org"}}}
		w.restart()
		defer func() { w.Close(); w.quiet() }()
		test(w)
	})
}

func (w *world) restart() {
	if w.Link != nil {
		w.Close()
	}
	w.Link = New(Ports{Prover: w.google, Vault: w.chain, Notes: w.paper, Issuer: issuer, Now: time.Now, Base: w.cloud,
		Log: func(format string, args ...any) {
			w.logMu.Lock()
			defer w.logMu.Unlock()
			w.log = append(w.log, fmt.Sprintf(format, args...))
		}})
}

// quiet looks for secrets in what was logged and noted.
func (w *world) quiet() {
	w.Helper()
	note, _ := json.Marshal(w.paper.note)
	text := string(note) + strings.Join(w.log, "\n")
	for _, secret := range slices.Concat(w.cloud.Secrets(), w.google.made, []string{"google-refresh", "PLANTED"}) {
		if strings.Contains(text, secret) {
			w.Errorf("%s is in the log or the note: %s", secret, text)
		}
	}
}

func (w *world) login(person string, replace bool) (Finished, error) {
	w.Helper()
	w.google.person = person
	began, err := w.Begin(w.Context(), here, "")
	if err != nil {
		return Finished{}, err
	}
	if began.Address != here || began.Open != "https://id.example/authorize" {
		w.Fatalf("%+v", began)
	}
	return w.Finish(w.Context(), began.Attempt, "", replace)
}

func (w *world) mustLogin(person string) {
	w.Helper()
	got, err := w.login(person, true)
	if err != nil || got.Who.State != SignedIn || got.Who.Email != person || got.Who.Address != here || time.Until(got.Who.Ends).Round(time.Minute) != 24*time.Hour {
		w.Fatalf("%+v, %v", got, err)
	}
}

func (w *world) who(state State, email string) Who {
	w.Helper()
	got, err := w.WhoAmI(w.Context())
	if err != nil || got.State != state || got.Email != email {
		w.Fatalf("who am I: %+v, %v; want %d %q", got, err, state, email)
	}
	return got
}

// pass lets the scheduler of the daemon run for a while.
func (w *world) pass(long time.Duration) {
	for end := time.Now().Add(long); time.Now().Before(end); {
		w.Tick()
		time.Sleep(time.Minute)
	}
	synctest.Wait()
}

func (w *world) open(want ...string) {
	w.Helper()
	if got := w.cloud.Open(); !slices.Equal(got, want) {
		w.Errorf("open at the Cloud: %q, want %q", got, want)
	}
}

func TestNothingHappensBeforeASignIn(t *testing.T) {
	in(t, func(w *world) {
		w.pass(72 * time.Hour)
		w.who(SignedOut, "")
		if left, err := w.Logout(w.Context()); left != (Left{}) || err != nil {
			t.Error(left, err)
		}
		if n := len(w.cloud.Calls()) + w.chain.calls + w.google.proves + w.google.renews + w.paper.writes; n != 0 || w.paper.reads != 1 || len(w.log) != 0 {
			t.Errorf("%q at the Cloud, %d at the keychain, %d and %d at the provider, %d writes and %d reads of the note, log %q", w.cloud.Calls(), w.chain.calls, w.google.proves, w.google.renews, w.paper.writes, w.paper.reads, w.log)
		}
	})
}

func TestADayIsAddedInTime(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.pass(11*time.Hour + 58*time.Minute)
		if w.google.renews != 0 {
			t.Fatal("the provider was asked too early")
		}
		w.pass(5 * time.Minute)
		if left := time.Until(w.who(SignedIn, "ann@example.org").Ends); w.google.renews != 1 || left < 23*time.Hour {
			t.Fatalf("%d renewals, %v left", w.google.renews, left)
		}
		w.pass(72 * time.Hour)
		w.who(SignedIn, "ann@example.org")
		if w.google.renews != 7 {
			t.Errorf("%d renewals in 84 hours", w.google.renews)
		}
		w.open("ann@example.org")
		if len(w.log) != 0 {
			t.Errorf("log %q", w.log)
		}
	})
}

// Without a new proof the session ends 24 hours after the last one, and nothing of it is
// kept.
func TestTheSessionEndsWithoutAProof(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.google.ended = true
		w.pass(23*time.Hour + 58*time.Minute)
		w.who(SignedIn, "ann@example.org")
		if w.google.renews != 1 {
			t.Errorf("a provider that said no was asked %d times", w.google.renews)
		}
		w.pass(5 * time.Minute)
		if len(w.chain.items) != 0 {
			t.Error("the keychain still has it, although nobody asked")
		}
		if got := w.who(Ended, ""); got.Address != here || !got.Ends.IsZero() {
			t.Errorf("%+v", got)
		}
		// The next one can sign in without a question, and gets days again.
		if got, err := w.login("bob@example.org", false); err != nil || got.Replaces != "" {
			t.Fatal(got, err)
		}
		w.google.ended = false
		w.pass(30 * time.Hour)
		w.who(SignedIn, "bob@example.org")
	})
}

func TestAComputerThatSleptSignsInAgain(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		time.Sleep(30 * time.Hour)
		w.pass(2 * time.Minute)
		w.who(Ended, "")
		if w.google.renews != 0 || len(w.chain.items) != 0 {
			t.Errorf("%d renewals, %d items", w.google.renews, len(w.chain.items))
		}
	})
}

func TestATroubleIsWaitedOut(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.google.fault = errFault
		w.pass(20 * time.Hour)
		if n := w.google.renews; n < 20 || n > 40 {
			t.Errorf("%d tries in 8 hours", n)
		}
		w.google.fault = nil
		w.pass(20 * time.Minute)
		if left := time.Until(w.who(SignedIn, "ann@example.org").Ends); left < 23*time.Hour {
			t.Errorf("%v left", left)
		}
	})
}

// A keychain can show a question at each try, so it is not asked at every tick.
func TestAKeychainThatFailsIsAskedSeldom(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.chain.read = errFault
		w.restart()
		w.chain.calls = 0
		w.pass(4 * time.Hour)
		if n := w.chain.calls; n < 5 || n > 25 {
			t.Errorf("%d tries in 4 hours", n)
		}
		if _, err := w.WhoAmI(w.Context()); !errors.Is(err, errFault) {
			t.Error(err)
		}
		w.chain.read = nil
		w.pass(20 * time.Minute)
		w.who(SignedIn, "ann@example.org")
	})
}

func TestARestartGoesOn(t *testing.T) {
	in(t, func(w *world) {
		w.google.wants = "PLANTED"
		began, err := w.Begin(w.Context(), "HTTPS://Cloud.Example:443/", "client")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := w.Finish(w.Context(), began.Attempt, "", false); err != nil || !got.NeedsSecret {
			t.Fatal(got, err)
		}
		if got, err := w.Finish(w.Context(), began.Attempt, "PLANTED", false); err != nil || got.Who.State != SignedIn {
			t.Fatal(got, err)
		}
		computer := w.paper.note.Computer
		w.restart()
		w.google.rotates = true
		w.pass(40 * time.Hour)
		w.restart()
		w.who(SignedIn, "ann@example.org")
		if len(w.google.grants) != 3 || w.google.grants[0] != (Grant{Renewal: "google-refresh-1", Nonce: w.google.grants[0].Nonce, ClientSecret: "PLANTED"}) || w.google.grants[0].Nonce == "" {
			t.Errorf("%d grants", len(w.google.grants))
		}
		if w.google.grants[2].Renewal != "google-refresh-3" {
			t.Errorf("a grant that the provider changed was not kept")
		}
		if w.paper.note.Computer != computer || len(computer) < 22 {
			t.Errorf("the computer was %q and is %q", computer, w.paper.note.Computer)
		}
	})
}

func TestSomebodyElseIsAskedFor(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.google.person = "bob@example.org"
		began, err := w.Begin(w.Context(), here, "")
		if err != nil {
			t.Fatal(err)
		}
		item := string(w.chain.items["cloud/"+here])
		got, err := w.Finish(w.Context(), began.Attempt, "", false)
		if err != nil || got != (Finished{Replaces: "ann@example.org"}) {
			t.Fatalf("%+v, %v", got, err)
		}
		if string(w.chain.items["cloud/"+here]) != item {
			t.Error("the keychain changed before the answer")
		}
		w.open("ann@example.org")
		w.who(SignedIn, "ann@example.org")
		if got, err := w.Finish(w.Context(), began.Attempt, "", true); err != nil || got.Who.Email != "bob@example.org" {
			t.Fatalf("%+v, %v", got, err)
		}
		w.who(SignedIn, "bob@example.org")
		w.open("bob@example.org") // Ann's session is over there too.
		w.google.person = "bob@example.org"
		w.pass(30 * time.Hour)
		w.who(SignedIn, "bob@example.org")
		// The same person needs no yes.
		if got, err := w.login("bob@example.org", false); err != nil || got.Who.State != SignedIn {
			t.Fatalf("%+v, %v", got, err)
		}
		w.open("bob@example.org")
	})
}

// The provider gives a proof about another person for the grant of this one.
func TestAProofAboutSomebodyElseExtendsNothing(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.google.person = "bob@example.org"
		w.pass(23 * time.Hour)
		w.who(SignedIn, "ann@example.org")
		if n := w.google.renews; n != 1 || slices.Contains(w.cloud.Calls(), "Extend") {
			t.Errorf("%d renewals, and the Cloud was asked %q", n, w.cloud.Calls())
		}
	})
}

// It writes a part, or all, and says that it failed.
func TestAKeychainThatKeepsAPart(t *testing.T) {
	in(t, func(w *world) {
		w.chain.save, w.chain.partly = errFault, true
		if _, err := w.login("ann@example.org", false); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		if len(w.chain.items) != 0 || w.paper.note.Address != "" {
			t.Errorf("%d items stay, and the note is %+v", len(w.chain.items), w.paper.note)
		}
		w.open()
	})
}

func TestAComputerKeepsItsId(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		id := w.paper.note.Computer
		w.mustLogin("bob@example.org")
		if _, err := w.Logout(w.Context()); err != nil {
			t.Fatal(err)
		}
		w.restart()
		if w.mustLogin("ann@example.org"); id == "" || w.paper.note.Computer != id {
			t.Errorf("it was %q and is %q", id, w.paper.note.Computer)
		}
	})
}

func TestNothingBeginsAfterTheEnd(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.Close()
		calls := len(w.cloud.Calls())
		if _, err := w.WhoAmI(w.Context()); !errors.Is(err, ErrOvertaken) {
			t.Error(err)
		}
		if _, err := w.Logout(w.Context()); !errors.Is(err, ErrOvertaken) {
			t.Error(err)
		}
		if len(w.cloud.Calls()) != calls {
			t.Errorf("%q", w.cloud.Calls()[calls:])
		}
	})
}

func TestASignInThatFailsChangesNothing(t *testing.T) {
	in(t, func(w *world) {
		w.cloud.Refuse("eve@example.org")
		empty := func(what string) {
			t.Helper()
			if len(w.chain.items) != 0 || w.paper.note.Address != "" {
				t.Errorf("%s: %d items, note %+v", what, len(w.chain.items), w.paper.note)
			}
			w.who(SignedOut, "")
			w.open()
		}
		if _, err := w.login("eve@example.org", false); cloud.CodeOf(err) != cloud.ProofRefused {
			t.Fatal(err)
		}
		empty("a proof that is refused")
		w.chain.save = errFault
		if _, err := w.login("ann@example.org", false); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		empty("a keychain that keeps nothing")
		w.chain.save = nil

		w.mustLogin("ann@example.org")
		if _, err := w.login("eve@example.org", true); cloud.CodeOf(err) != cloud.ProofRefused {
			t.Fatal(err)
		}
		w.who(SignedIn, "ann@example.org")
		w.chain.save = errFault
		if _, err := w.login("bob@example.org", true); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		w.chain.save = nil
		w.google.person = "ann@example.org"
		w.pass(30 * time.Hour)
		w.who(SignedIn, "ann@example.org")
		w.open("ann@example.org")
	})
}

// The note is written first, so nothing can lie in the keychain that nobody looks for.
func TestWithoutANoteNobodySignsIn(t *testing.T) {
	in(t, func(w *world) {
		w.who(SignedOut, "")
		w.paper.fault = errFault
		if _, err := w.login("ann@example.org", false); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		w.open()
		if len(w.chain.items) != 0 {
			t.Error("the keychain has something")
		}
		w.restart()
		if _, err := w.WhoAmI(w.Context()); !errors.Is(err, errFault) {
			t.Error(err)
		}
	})
}

func TestOneCloudAtATime(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		calls := len(w.cloud.Calls())
		if _, err := w.Begin(w.Context(), "https://other.example", ""); err == nil || !strings.Contains(err.Error(), here) || len(w.cloud.Calls()) != calls {
			t.Fatalf("%v, %q", err, w.cloud.Calls())
		}
		time.Sleep(25 * time.Hour)
		w.who(Ended, "")
		// Now there is nothing to lose. This Cloud is not reached, which is as good.
		if _, err := w.Begin(w.Context(), "https://other.example", ""); err == nil || strings.Contains(err.Error(), "one Cloud at a time") {
			t.Error(err)
		}
	})
}

func TestACloudSendsNobodyElsewhere(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(*cloudlinktest.Cloud)
		address string
		client  string
	}{
		"another provider": {change: func(c *cloudlinktest.Cloud) { c.Issuer = "https://evil.example" }},
		"no organisation":  {change: func(c *cloudlinktest.Cloud) { c.Domain = "" }},
		"another client":   {client: "mine"},
		"another address":  {change: func(c *cloudlinktest.Cloud) { c.Address = "https://moved.example" }, address: "https://moved.example/"},
		"plain HTTP":       {address: "http://cloud.example"},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				if c.change != nil {
					c.change(w.cloud)
				}
				address := here
				if name != "another address" && c.address != "" {
					address = c.address
				}
				if _, err := w.Begin(w.Context(), address, c.client); err == nil || w.google.proves != 0 {
					t.Errorf("%v, %d at the provider", err, w.google.proves)
				}
			})
		})
	}
}

func TestASignOutIsFinished(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		if left, err := w.Logout(w.Context()); err != nil || left != (Left{Address: here}) {
			t.Fatal(left, err)
		}
		w.open()
		w.who(SignedOut, "")
		if len(w.chain.items) != 0 || w.paper.note.Address != "" || w.paper.note.Computer == "" {
			t.Errorf("%d items, note %+v", len(w.chain.items), w.paper.note)
		}
	})
	t.Run("when the Cloud is back", func(t *testing.T) {
		in(t, func(w *world) {
			w.mustLogin("ann@example.org")
			w.cloud.Down(true)
			left, err := w.Logout(w.Context())
			if err != nil || left.Address != here || left.Unfinished == nil || left.StillKept || len(w.chain.items) != 0 {
				t.Fatal(left, err)
			}
			if got := w.who(SignedOut, ""); got.Doubt == nil {
				t.Error("nothing says that it is not finished")
			}
			w.pass(time.Hour)
			w.open("ann@example.org")
			w.cloud.Down(false)
			w.pass(20 * time.Minute)
			w.open()
			if got := w.who(SignedOut, ""); got != (Who{}) {
				t.Errorf("%+v", got)
			}
		})
	})
	t.Run("after a restart", func(t *testing.T) {
		in(t, func(w *world) {
			w.mustLogin("ann@example.org")
			w.cloud.Down(true)
			w.chain.delete = errFault
			if left, err := w.Logout(w.Context()); err != nil || !left.StillKept {
				t.Fatal(left, err)
			}
			w.cloud.Down(false)
			w.chain.delete = nil
			w.restart()
			w.who(SignedOut, "") // Also before the scheduler came to it.
			w.pass(2 * time.Minute)
			w.open()
			if len(w.chain.items) != 0 || w.paper.note.Leaving {
				t.Errorf("%d items, note %+v", len(w.chain.items), w.paper.note)
			}
		})
	})
	t.Run("without the Cloud after a day", func(t *testing.T) {
		in(t, func(w *world) {
			w.mustLogin("ann@example.org")
			w.cloud.Down(true)
			if _, err := w.Logout(w.Context()); err != nil {
				t.Fatal(err)
			}
			w.pass(25 * time.Hour)
			if w.paper.note.Address != "" {
				t.Errorf("note %+v", w.paper.note)
			}
		})
	})
	t.Run("before the next sign-in", func(t *testing.T) {
		in(t, func(w *world) {
			w.mustLogin("ann@example.org")
			w.cloud.Down(true)
			if _, err := w.Logout(w.Context()); err != nil {
				t.Fatal(err)
			}
			w.cloud.Down(false)
			w.mustLogin("bob@example.org")
			w.open("bob@example.org")
			w.google.person = "bob@example.org"
			w.pass(30 * time.Hour)
			w.who(SignedIn, "bob@example.org")
		})
	})
}

func TestAnAttemptEnds(t *testing.T) {
	in(t, func(w *world) {
		w.google.away = true
		began := func() string {
			t.Helper()
			got, err := w.Begin(w.Context(), here, "")
			if err != nil {
				t.Fatal(err)
			}
			return got.Attempt
		}
		finish := func(ctx context.Context, id string, want error) {
			t.Helper()
			start := time.Now()
			if _, err := w.Finish(ctx, id, "", false); !errors.Is(err, want) || time.Since(start) > 5*time.Minute {
				t.Errorf("%v after %v, want %v", err, time.Since(start), want)
			}
		}
		finish(w.Context(), began(), ErrOvertaken) // Nobody came.
		short, cancel := context.WithTimeout(w.Context(), time.Second)
		defer cancel()
		id := began()
		finish(short, id, context.DeadlineExceeded)
		finish(w.Context(), id, ErrOvertaken) // The caller went away.
		first := began()
		second := began()
		start := time.Now()
		if finish(w.Context(), first, ErrOvertaken); time.Since(start) > time.Second {
			t.Error("the id of another sign-in is taken for this one")
		}
		w.Cancel(second)
		finish(w.Context(), second, ErrOvertaken)
		third := began()
		if _, err := w.Logout(w.Context()); err != nil {
			t.Error(err)
		}
		start = time.Now()
		if finish(w.Context(), third, ErrOvertaken); time.Since(start) > time.Second {
			t.Error("a sign-out leaves a sign-in waiting")
		}

		// One that was proven and is claimed too late counts no more.
		w.google.away = false
		id = began()
		time.Sleep(5*time.Minute + time.Second)
		finish(w.Context(), id, ErrOvertaken)
		w.open()

		w.google.away = true
		id = began()
		go func() { time.Sleep(time.Second); w.Close() }()
		finish(w.Context(), id, ErrOvertaken)
		if _, err := w.Begin(w.Context(), here, ""); !errors.Is(err, ErrOvertaken) {
			t.Errorf("after the end: %v", err)
		}
	})
}

func TestTheCloudIsNotNeededForAnAnswer(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.cloud.Down(true)
		time.Sleep(time.Hour)
		if got := w.who(SignedIn, "ann@example.org"); got.Doubt == nil || time.Until(got.Ends) < 22*time.Hour {
			t.Errorf("%+v", got)
		}
		time.Sleep(23 * time.Hour)
		w.who(Ended, "ann@example.org")
	})
}

// A renewal that runs beside a sign-in is not kept with the new person's grant, and a
// sign-in that is not kept leaves the one of before.
func TestASessionStaysWithItsAccount(t *testing.T) {
	c := &chain{items: map[string][]byte{}}
	s := &slot{vault: c, name: "x"}
	ann, bob := account{subject: "ann", grant: Grant{Renewal: "a"}}, account{subject: "bob", grant: Grant{Renewal: "b"}}
	as := func(who account) context.Context { return context.WithValue(t.Context(), joining{}, who) }
	is := func(what, renewal string, want account) {
		t.Helper()
		for _, from := range []*slot{s, {vault: c, name: "x"}} {
			if session, who, err := from.read(t.Context()); err != nil || session.RenewalToken != renewal || who != want {
				t.Errorf("%s: %s of %s, want %s of %s, %v", what, session.RenewalToken, who.subject, renewal, want.subject, err)
			}
		}
	}
	if err := s.Save(as(ann), cloud.Session{RenewalToken: "a1"}); err != nil {
		t.Fatal(err)
	}
	is("a sign-in", "a1", ann)
	c.save = errFault
	if err := s.Save(as(bob), cloud.Session{RenewalToken: "b1"}); !errors.Is(err, errFault) {
		t.Fatal(err)
	}
	c.save = nil
	is("a sign-in that is not kept", "a1", ann)
	if err := s.Save(t.Context(), cloud.Session{RenewalToken: "a2"}); err != nil {
		t.Fatal(err)
	}
	is("a renewal", "a2", ann)
	if err := s.Save(as(bob), cloud.Session{RenewalToken: "b1"}); err != nil {
		t.Fatal(err)
	}
	is("somebody else", "b1", bob)
	if err := s.Save(t.Context(), cloud.Session{}); err != nil {
		t.Fatal(err)
	}
	is("nobody", "", account{})
	c.items["x"] = []byte(`{"version":2,"renewal_token":"z"}`)
	if session, _, err := (&slot{vault: c, name: "x"}).read(t.Context()); err != nil || session != (cloud.Session{}) {
		t.Error("an item of another version was used")
	}
}

func TestSecretsAreNotPrinted(t *testing.T) {
	grant := Grant{Renewal: "PLANTED", Nonce: "PLANTED", ClientSecret: "PLANTED"}
	for _, value := range []any{grant, &grant, Proof{IDToken: "PLANTED", Grant: grant}, account{grant: grant}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if text := fmt.Sprintf(verb, value); strings.Contains(text, "PLANTED") {
				t.Errorf("%s of %T is %s", verb, value, text)
			}
		}
	}
}
