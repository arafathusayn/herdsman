package cloudlink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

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
	given   []string // the secrets that it got at sign-ins
	refuses error    // what it says to a sign-in, after the secret when it demands one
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
		g.mu.Lock()
		g.given = append(g.given, secret)
		g.mu.Unlock()
		if secret != wants {
			return Proof{}, ErrClientRefused
		}
		grant.ClientSecret = secret
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refuses != nil {
		return Proof{}, g.refuses
	}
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
	saved              func()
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
	fault := c.save
	if c.saved != nil {
		c.saved()
	}
	return fault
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
	partly        bool // Write puts it there and fails all the same.
	lands         bool // So it does here, and then Read fails too.
}

func (p *paper) Read() (Note, error) {
	p.reads++
	if p.partly {
		return p.note, nil
	}
	return p.note, p.fault
}

func (p *paper) Write(ctx context.Context, note Note) error {
	p.writes++
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.fault == nil || p.partly || p.lands {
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
	// cloudMu is for a test that puts another Cloud there while calls are under way.
	cloudMu sync.Mutex
	began   time.Time
	slept   time.Duration
}

// now is the clock of the computer. While that slept, only the time on the wall went on. A
// synctest has no monotonic clock, so this puts one in, as package time lays it out.
func (w *world) now() time.Time {
	const since1885 = 2682288000
	now, monotonic := time.Now(), time.Since(w.began)+1
	wall := now.Add(w.slept)
	*(*uint64)(unsafe.Pointer(&now)) = 1<<63 | uint64(wall.Unix()+since1885)<<30 | uint64(wall.Nanosecond())
	*(*int64)(unsafe.Add(unsafe.Pointer(&now), 8)) = int64(monotonic)
	return now
}

// in runs a test with a clock of its own. Nobody is signed in.
func in(t *testing.T, test func(*world)) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{T: t, began: time.Now(), google: &google{person: "ann@example.org"}, chain: &chain{items: map[string][]byte{}}, paper: &paper{},
			cloud: &cloudlinktest.Cloud{Address: here, Now: time.Now, SignInSettings: cloudlinktest.SignInSettings{Issuer: issuer, ClientID: "client", Domain: "example.org"}}}
		w.restart()
		defer func() { w.Close(); w.quiet() }()
		test(w)
	})
}

// network leads to the Cloud that the world has at the moment.
type network struct{ w *world }

func (n network) RoundTrip(req *http.Request) (*http.Response, error) {
	n.w.cloudMu.Lock()
	at := n.w.cloud
	n.w.cloudMu.Unlock()
	return at.RoundTrip(req)
}

func (w *world) restart() {
	if w.Link != nil {
		w.Close()
	}
	w.Link = New(Ports{Prover: w.google, Vault: w.chain, Notes: w.paper, Issuer: issuer, Now: w.now, Base: network{w},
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

// item is what the keychain has of the sign-in that counts.
func (w *world) item() string {
	return string(w.chain.items["cloud/"+here+"/"+w.paper.note.Login])
}

func (w *world) login(person string) (Finished, error) {
	w.Helper()
	w.google.person = person
	began, err := w.Begin(w.Context(), here, "")
	if err != nil {
		return Finished{}, err
	}
	if began.Address != here || began.Open != "https://id.example/authorize" {
		w.Fatalf("%+v", began)
	}
	got, err := w.Finish(w.Context(), began.Attempt, "")
	synctest.Wait() // The end of what is over comes by itself.
	return got, err
}

func (w *world) mustLogin(person string) {
	w.Helper()
	got, err := w.login(person)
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

// settled looks for what is left of sign-ins that do not count.
func (w *world) settled(items int) {
	w.Helper()
	if len(w.chain.items) != items || len(w.paper.note.Over) != 0 || (w.paper.note.Address != "") != (w.paper.note.Login != "") {
		w.Errorf("the keychain has %d items and not %d, and the note is %+v", len(w.chain.items), items, w.paper.note)
	}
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
		if left, err := w.Logout(w.Context()); !(left == (Left{})) || err != nil {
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
		if got, err := w.login("bob@example.org"); err != nil || got.Who.State != SignedIn {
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

// Go's monotonic clock can stand still while a computer sleeps, so nothing may look at it.
func TestTheClockOnTheWallCounts(t *testing.T) {
	in(t, func(w *world) {
		before := w.now()
		if w.slept = time.Hour; w.now().Sub(before) != 0 || w.now().Round(0).Sub(before) != time.Hour || !strings.Contains(before.String(), "m=") || time.Since(before.Round(0)) != 0 {
			t.Fatalf("this test sleeps wrong: %v", w.now())
		}
		w.slept = 0
		w.mustLogin("ann@example.org")
		if ends := w.who(SignedIn, "ann@example.org").Ends; ends != ends.Round(0) {
			t.Errorf("the end is by the other clock: %v", ends)
		}
		w.pass(time.Hour)
		w.slept = 14 * time.Hour
		w.pass(2 * time.Minute)
		if w.google.renews != 1 {
			t.Errorf("%d renewals after 15 hours", w.google.renews)
		}
		w.cloud.Down(true)
		w.slept = 40 * time.Hour
		w.who(Ended, "ann@example.org")
	})
}

// The clock was set forward by days and back again. The Cloud knows better, and is not
// asked all the time.
func TestAWrongClockEndsNothing(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.slept = 72 * time.Hour
		calls := len(w.cloud.Calls())
		w.pass(2 * time.Hour)
		if n := len(w.cloud.Calls()) - calls; n < 4 || n > 40 {
			t.Errorf("the Cloud was asked %d times in 2 hours", n)
		}
		w.slept = 0
		w.pass(12 * time.Hour)
		w.who(SignedIn, "ann@example.org")
		if w.google.renews == 0 {
			t.Error("the daemon waits for the day after tomorrow")
		}
	})
}

// What a Cloud writes goes nowhere: it could be anything.
func TestTheWordsOfACloudStayOut(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		for code := range cloud.Codes() {
			w.cloud.Say(code, "PLANTED")
			if _, err := w.Begin(w.Context(), here, ""); err == nil || strings.Contains(err.Error(), "PLANTED") || cloud.CodeOf(err) != code {
				t.Errorf("%s: %v", code, err)
			}
			if got, err := w.WhoAmI(w.Context()); err != nil || code != cloud.NotSignedIn && (got.Doubt == nil || strings.Contains(got.Doubt.Error(), "PLANTED")) {
				t.Errorf("%s: %+v, %v", code, got, err)
			}
			if code == cloud.NotSignedIn {
				w.cloud.Say("", "")
				w.mustLogin("ann@example.org")
			}
		}
		w.cloud.Say(cloud.Unavailable, "PLANTED")
		w.pass(13 * time.Hour)
		if left, err := w.Logout(w.Context()); err != nil || left.Unfinished == nil || strings.Contains(left.Unfinished.Error(), "PLANTED") {
			t.Error(left, err)
		}
		logged := len(w.log)
		w.pass(time.Hour)
		if logged == 0 || logged == len(w.log) {
			t.Error("nothing was logged, so this looks at nothing")
		}
		w.cloud.Say("", "")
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
		if got, err := w.Finish(w.Context(), began.Attempt, ""); err != nil || !got.NeedsSecret {
			t.Fatal(got, err)
		}
		if got, err := w.Finish(w.Context(), began.Attempt, "PLANTED"); err != nil || got.Who.State != SignedIn {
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

// Only the same person signs in over a sign-in. Everybody else has to sign out first.
func TestNobodyTakesThePlaceOfSomebodyElse(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		item, note := w.item(), w.paper.note
		if _, err := w.login("bob@example.org"); err == nil || !strings.Contains(err.Error(), "herdsman cloud logout") || strings.Contains(err.Error(), "ann@") {
			t.Fatal(err)
		}
		if w.item() != item || !w.paper.note.same(note) || slices.Contains(w.cloud.Calls()[4:], "Exchange") {
			t.Errorf("something changed: %+v, %q", w.paper.note, w.cloud.Calls())
		}
		w.who(SignedIn, "ann@example.org")
		w.open("ann@example.org")
		// The same person needs no sign-out, and has one session after that.
		w.mustLogin("ann@example.org")
		w.open("ann@example.org")
		w.settled(1)
		if _, err := w.Logout(w.Context()); err != nil {
			t.Fatal(err)
		}
		w.mustLogin("bob@example.org")
		w.pass(30 * time.Hour)
		w.who(SignedIn, "bob@example.org")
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

// It keeps the new item, or does not, and says each time that it failed.
func TestAKeychainThatFailsLosesNothing(t *testing.T) {
	for _, partly := range []bool{false, true} {
		in(t, func(w *world) {
			w.chain.save, w.chain.partly = errFault, partly
			if _, err := w.login("ann@example.org"); !errors.Is(err, errFault) {
				t.Fatal(err)
			}
			w.settled(0)
			w.open()
			w.chain.save = nil
			w.mustLogin("ann@example.org")
			item := w.item()
			w.chain.save = errFault
			if _, err := w.login("ann@example.org"); !errors.Is(err, errFault) {
				t.Fatal(err)
			}
			w.chain.save = nil
			w.settled(1)
			if w.item() != item {
				t.Error("the sign-in of before is not what it was")
			}
			w.restart()
			w.who(SignedIn, "ann@example.org")
			w.open("ann@example.org")
		})
	}
}

// The note stays small also when the keychain deletes nothing for a long time.
func TestTheSignInsToEndDoNotPileUp(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.chain.delete = errFault
		n := 0
		for ; n < 2*mostOver; n++ {
			if _, err := w.login("ann@example.org"); err != nil {
				break
			}
		}
		if n != mostOver || len(w.paper.note.Over) != mostOver {
			t.Errorf("%d sign-ins, and %d are to be ended", n, len(w.paper.note.Over))
		}
		w.who(SignedIn, "ann@example.org")
		w.open("ann@example.org")
		w.chain.delete = nil
		w.pass(20 * time.Minute)
		w.settled(1)
		w.mustLogin("ann@example.org")
	})
}

// Neither the keychain nor the Cloud works for a moment, so only the daemon knows the new
// session. It ends that as soon as the Cloud is back.
func TestASessionThatWasNotKeptIsEnded(t *testing.T) {
	in(t, func(w *world) {
		w.chain.save = errFault
		w.cloud.Forget("SignOut")
		if _, err := w.login("ann@example.org"); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		w.open("ann@example.org")
		w.cloud.Forget("")
		w.pass(20 * time.Minute)
		w.open()
		w.settled(0)
	})
}

// The Cloud has used up the tokens of before, so the new ones may not wait until noon.
func TestAnItemThatWasNotKeptIsKeptSoon(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.pass(11*time.Hour + 58*time.Minute)
		w.chain.save = errFault
		w.pass(5 * time.Minute)
		if n := len(w.log); w.google.renews != 1 || n == 0 || !strings.Contains(w.log[0], "a fault of the test") {
			t.Fatalf("%d renewals, log %q", w.google.renews, w.log)
		}
		w.chain.save = nil
		w.pass(20 * time.Minute)
		if w.google.renews != 1 {
			t.Errorf("%d renewals", w.google.renews)
		}
		w.restart()
		if left := time.Until(w.who(SignedIn, "ann@example.org").Ends); left < 23*time.Hour {
			t.Errorf("%v left", left)
		}
	})
}

// A keychain that does not delete is a trouble like others, and is not asked all the time.
func TestAnItemThatIsNotDeletedIsTriedAgain(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.google.ended = true
		w.pass(23 * time.Hour)
		w.chain.delete = errFault
		w.pass(62 * time.Minute)
		if !strings.Contains(strings.Join(w.log, "\n"), "a fault of the test") {
			t.Error("nobody heard that it is still there")
		}
		calls := w.chain.calls
		w.pass(4 * time.Hour)
		if n := w.chain.calls - calls; n < 10 || n > 40 {
			t.Errorf("the keychain was asked %d times in 4 hours", n)
		}
		if n := len(w.log); n < 10 || n > 40 {
			t.Errorf("%d lines in the log", n)
		}
		w.who(Ended, "")
		w.chain.delete = nil
		w.pass(20 * time.Minute)
		if len(w.chain.items) != 0 {
			t.Error("it is still there")
		}
	})
}

func TestAComputerKeepsItsId(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		id := w.paper.note.Computer
		w.mustLogin("ann@example.org")
		if _, err := w.Logout(w.Context()); err != nil {
			t.Fatal(err)
		}
		w.restart()
		if w.mustLogin("bob@example.org"); id == "" || w.paper.note.Computer != id {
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
		if _, err := w.login("eve@example.org"); cloud.CodeOf(err) != cloud.ProofRefused {
			t.Fatal(err)
		}
		w.settled(0)
		w.who(SignedOut, "")
		if w.chain.calls != 0 {
			t.Error("the keychain was asked for nothing")
		}
		w.mustLogin("ann@example.org")
		w.cloud.Refuse("ann@example.org")
		if _, err := w.login("ann@example.org"); cloud.CodeOf(err) != cloud.ProofRefused {
			t.Fatal(err)
		}
		w.cloud.Refuse("")
		w.pass(30 * time.Hour)
		w.who(SignedIn, "ann@example.org")
		w.open("ann@example.org")
		w.settled(1)
	})
}

// The note is written first, so nothing can lie in the keychain that nobody looks for.
func TestWithoutANoteNobodySignsIn(t *testing.T) {
	in(t, func(w *world) {
		w.who(SignedOut, "")
		w.paper.fault = errFault
		if _, err := w.login("ann@example.org"); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		w.open()
		w.settled(0)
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
		if _, err := w.Begin(w.Context(), "https://other.example", ""); err == nil || strings.Contains(err.Error(), "herdsman cloud logout") {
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
		"a strange domain": {change: func(c *cloudlinktest.Cloud) { c.Domain = "PLANTED text.example" }},
		"a domain alone":   {change: func(c *cloudlinktest.Cloud) { c.Domain = "PLANTED" }},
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
				if _, err := w.Begin(w.Context(), address, c.client); err == nil || strings.Contains(err.Error(), "PLANTED") || w.google.proves != 0 {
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
		w.settled(0)
		if w.paper.note.Computer == "" {
			t.Error("the computer has no id any more")
		}
	})
	// offline signs out while the Cloud is away.
	offline := func(w *world) {
		w.Helper()
		w.mustLogin("ann@example.org")
		w.cloud.Down(true)
		left, err := w.Logout(w.Context())
		if err != nil || left.Address != here || left.Unfinished == nil || left.StillKept {
			w.Fatal(left, err)
		}
		// What stays is good for the sign-out alone, and says no name.
		if len(w.chain.items) != 1 || w.paper.note.Login != "" || len(w.paper.note.Over) != 1 {
			w.Fatalf("%d items, note %+v", len(w.chain.items), w.paper.note)
		}
		var kept map[string]any
		for _, raw := range w.chain.items {
			if err := json.Unmarshal(raw, &kept); err != nil {
				w.Fatal(err)
			}
		}
		if got := slices.Sorted(maps.Keys(kept)); !slices.Equal(got, []string{"address", "ends", "issuer", "renewal_token", "subject", "version"}) {
			w.Errorf("the keychain keeps %q", got)
		}
		if got := w.who(SignedOut, ""); got.Doubt == nil {
			w.Error("nothing says that it is not finished")
		}
		w.open("ann@example.org")
	}
	for name, between := range map[string]func(*world){"when the Cloud is back": func(*world) {}, "after a restart": (*world).restart} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				offline(w)
				between(w)
				w.who(SignedOut, "") // Also before the scheduler came to it.
				w.pass(time.Hour)
				between(w)
				w.open("ann@example.org")
				w.cloud.Down(false)
				w.pass(20 * time.Minute)
				w.open()
				w.settled(0)
				if got := w.who(SignedOut, ""); got != (Who{}) {
					t.Errorf("%+v", got)
				}
			})
		})
		t.Run("without the Cloud after a day, "+name, func(t *testing.T) {
			in(t, func(w *world) {
				offline(w)
				between(w)
				w.pass(23 * time.Hour)
				if len(w.paper.note.Over) != 1 {
					t.Error("it was given up before the session ended")
				}
				w.pass(2 * time.Hour)
				w.settled(0)
			})
		})
	}
	t.Run("once more by hand", func(t *testing.T) {
		in(t, func(w *world) {
			offline(w)
			w.cloud.Down(false)
			if left, err := w.Logout(w.Context()); err != nil || left != (Left{Address: here}) {
				t.Error(left, err)
			}
			w.open()
			w.settled(0)
		})
	})
	// The client of the SDK sends a refused sign-out only once, and says nothing after that.
	for name, code := range map[string]cloud.Code{"for good": cloud.Invalid, "with a code that is not known here": "a_new_one"} {
		t.Run("when the Cloud refused it "+name, func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				w.cloud.Say(code, "PLANTED")
				for try := range 3 { // Whether by hand or by the scheduler.
					left, err := w.Logout(w.Context())
					if err != nil || left.Address != here || cloud.CodeOf(left.Unfinished) != code || left.StillKept {
						t.Errorf("try %d: %v, %v", try, left, err)
					}
					w.pass(20 * time.Minute)
				}
				if got := w.who(SignedOut, ""); got.Doubt == nil || len(w.paper.note.Over) != 1 {
					t.Errorf("nothing says that it is not finished: %+v, note %+v", got, w.paper.note)
				}
				w.open("ann@example.org")
				w.cloud.Say("", "")
				w.pass(20 * time.Minute)
				w.open()
				w.settled(0)
			})
		})
		t.Run("without the Cloud after a day, refused "+name, func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				w.cloud.Say(code, "PLANTED")
				if left, err := w.Logout(w.Context()); err != nil || left.Unfinished == nil {
					t.Fatal(left, err)
				}
				w.pass(25 * time.Hour)
				w.settled(0)
			})
		})
	}
	t.Run("with a keychain that fails", func(t *testing.T) {
		in(t, func(w *world) {
			w.mustLogin("ann@example.org")
			w.chain.delete = errFault
			left, err := w.Logout(w.Context())
			if err != nil || left.StillKept || !errors.Is(left.Unfinished, errFault) || strings.Contains(string(slices.Concat(slices.Collect(maps.Values(w.chain.items))...)), "google-refresh") {
				t.Fatal(left, err)
			}
			w.who(SignedOut, "")
			w.open() // The Cloud was told all the same.
			w.chain.delete = nil
			w.pass(2 * time.Minute)
			w.settled(0)

			w.mustLogin("ann@example.org")
			w.cloud.Down(true)
			w.chain.save = errFault
			if left, err := w.Logout(w.Context()); err != nil || !left.StillKept {
				t.Fatal(left, err)
			}
		})
	})
	t.Run("and only the same person comes in before", func(t *testing.T) {
		in(t, func(w *world) {
			offline(w)
			if _, err := w.Begin(w.Context(), "https://other.example", ""); err == nil || !strings.Contains(err.Error(), "herdsman cloud logout") {
				t.Error(err)
			}
			w.cloud.Down(false)
			w.cloud.Forget("SignOut")
			if _, err := w.login("bob@example.org"); err == nil || !strings.Contains(err.Error(), "herdsman cloud logout") {
				t.Error(err)
			}
			w.open("ann@example.org")
			w.mustLogin("ann@example.org")
			if got := w.cloud.Open(); len(got) != 2 {
				t.Errorf("%q", got)
			}
			w.cloud.Forget("")
			w.pass(20 * time.Minute)
			w.open("ann@example.org")
			w.settled(1)
			w.who(SignedIn, "ann@example.org")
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
			if _, err := w.Finish(ctx, id, ""); !errors.Is(err, want) || time.Since(start) > 5*time.Minute {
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
		synctest.Wait()
		if w.find(id) != nil {
			t.Error("the proof is still held")
		}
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
		if got := w.who(SignedIn, "ann@example.org"); got.Doubt == nil || strings.Contains(got.Doubt.Error(), "PLANTED") || time.Until(got.Ends) < 22*time.Hour {
			t.Errorf("%+v", got)
		}
		time.Sleep(23 * time.Hour)
		w.who(Ended, "ann@example.org")
	})
}

// An item that this herdsman does not know is of no use, and stands in nobody's way.
func TestAnItemOfAnotherVersion(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		name := "cloud/" + here + "/" + w.paper.note.Login
		w.chain.items[name] = bytes.Replace(w.chain.items[name], []byte(`"version":1`), []byte(`"version":2`), 1)
		w.restart()
		w.who(Ended, "")
		w.mustLogin("bob@example.org")
		w.settled(1)
	})
}

// The sign-in at one Cloud has ended, so the next can be at another one.
func TestAnotherCloudAfterTheEnd(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		time.Sleep(25 * time.Hour)
		w.moves()
		if w.paper.note.Address != there || w.chain.items["cloud/"+there+"/"+w.paper.note.Login] == nil {
			t.Errorf("the note is %+v", w.paper.note)
		}
		w.restart()
		w.pass(30 * time.Hour)
		if got := w.who(SignedIn, "ann@example.org"); got.Address != there {
			t.Errorf("%+v", got)
		}
	})
}

// Whoever has given up already does not get a turn, also not by chance.
func TestNobodyGetsATurnAfterGivingUp(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	turn := make(turn, 1)
	for range 100 {
		if err := turn.take(ctx); !errors.Is(err, context.Canceled) || len(turn) != 0 {
			t.Fatal(err, len(turn))
		}
	}
}

const there = "https://other.example"

// moves signs in at another Cloud.
func (w *world) moves() {
	w.Helper()
	w.cloudMu.Lock()
	w.cloud = &cloudlinktest.Cloud{Address: there, Now: time.Now, SignInSettings: w.cloud.SignInSettings}
	w.cloudMu.Unlock()
	start := time.Now()
	began, err := w.Begin(w.Context(), there, "")
	if err != nil {
		w.Fatal(err)
	}
	if got, err := w.Finish(w.Context(), began.Attempt, ""); err != nil || got.Who.Address != there {
		w.Fatal(got, err)
	}
	w.settled(1)
	// The Cloud of before is not there any more, so asking it takes time.
	if waited := time.Since(start); waited != 0 {
		w.Errorf("it asked about a session that ended by itself, and waited for %v", waited)
	}
}

// A Cloud that does not answer takes the time of whoever waits for it, but nothing else.
func TestACloudThatStallsHoldsNothingUp(t *testing.T) {
	for _, how := range []string{cloudlinktest.Silent, cloudlinktest.Half, cloudlinktest.Lost} {
		offline := func(w *world) {
			w.Helper()
			w.mustLogin("ann@example.org")
			w.cloud.Stall(how, "")
			start := time.Now()
			left, err := w.Logout(w.Context())
			if err != nil || left.Unfinished == nil || left.StillKept || time.Since(start) > 20*time.Second {
				w.Fatalf("%+v, %v after %v", left, err, time.Since(start))
			}
			for _, raw := range w.chain.items {
				if bytes.Contains(raw, []byte("google-refresh")) || bytes.Contains(raw, []byte("access_token")) {
					w.Errorf("the keychain still has %s", raw)
				}
			}
		}
		t.Run(how, func(t *testing.T) {
			in(t, func(w *world) {
				offline(w)
				w.pass(23 * time.Hour)
				if len(w.paper.note.Over) != 1 {
					t.Error("it was given up before the session ended")
				}
				w.pass(2 * time.Hour)
				w.settled(0)
			})
		})
		t.Run(how+", and the computer sleeps", func(t *testing.T) {
			in(t, func(w *world) {
				offline(w)
				time.Sleep(25 * time.Hour)
				w.moves()
			})
		})
		t.Run(how+", and the session ended", func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				w.cloud.Stall(how, "")
				time.Sleep(25 * time.Hour)
				w.moves()
			})
		})
		t.Run(how+", beside a later sign-in", func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				w.cloud.Stall(how, "SignOut")
				for range 4 {
					w.mustLogin("ann@example.org")
				}
				if n := len(w.paper.note.Over); n != 4 {
					t.Fatalf("%d are to be ended", n)
				}
				w.pass(30 * time.Hour)
				w.who(SignedIn, "ann@example.org")
				w.settled(1)
				if w.google.renews < 2 {
					t.Errorf("%d renewals", w.google.renews)
				}
			})
		})
	}
}

// Without a clock of its own, because it is about two that run at the same moment.
func TestASignOutMissesNoSignInThatBegins(t *testing.T) {
	missed := 0
	for range 20000 {
		w := &world{T: t, google: &google{away: true}, chain: &chain{items: map[string][]byte{}}, paper: &paper{note: Note{Computer: "c", Address: here, Over: []string{"x"}}}}
		w.cloud = &cloudlinktest.Cloud{Address: here, Now: time.Now}
		w.restart()
		asked := w.supersede()
		lg, err := w.login0(here)
		if err != nil {
			t.Fatal(err)
		}
		var both sync.WaitGroup
		both.Go(func() {
			_, _ = w.start(lg, Provider{Issuer: issuer, ClientID: "client", Domain: "example.org"}, "challenge", "", asked)
		})
		both.Go(func() { runtime.Gosched(); _, _ = w.Logout(t.Context()) })
		both.Wait()
		if w.attempt != nil {
			missed++
		}
		w.Close()
	}
	if missed > 0 {
		t.Errorf("%d sign-ins were still under way after a sign-out", missed)
	}
}

func (w *world) login0(address string) (*login, error) { return w.Link.login(address, "id") }

// Somebody put an old note back. It names the item that a sign-out left.
func TestAnOldNoteSignsNobodyIn(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		old := w.paper.note
		w.cloud.Down(true)
		if _, err := w.Logout(w.Context()); err != nil {
			t.Fatal(err)
		}
		w.paper.note = old
		w.restart()
		lg, _, err := w.current()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lg.client.WhoAmI(w.Context()); cloud.CodeOf(err) != cloud.NotSignedIn {
			t.Error(err)
		}
		if got := w.who(SignedOut, ""); got.Doubt == nil {
			t.Error("nothing says that the sign-out is not finished")
		}
		if w.paper.note.Login != "" || len(w.paper.note.Over) != 1 {
			t.Errorf("the note is %+v", w.paper.note)
		}
		w.cloud.Down(false)
		w.pass(20 * time.Minute)
		w.open()
		w.settled(0)
	})
}

func TestANoteThatContradictsItselfDoesNothing(t *testing.T) {
	for name, change := range map[string]func(*Note){
		"to be ended and counts": func(n *Note) { n.Over = []string{n.Login} },
		"to be ended twice":      func(n *Note) { n.Over = []string{"x", "x"} },
		"no Cloud":               func(n *Note) { n.Address = "" },
		"no id":                  func(n *Note) { n.Over = []string{""} },
		"nothing at a Cloud":     func(n *Note) { n.Login = "" },
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				change(&w.paper.note)
				w.restart()
				calls := w.chain.calls
				if _, err := w.WhoAmI(w.Context()); err == nil || !strings.Contains(err.Error(), "contradicts itself") {
					t.Error(err)
				}
				w.pass(10 * time.Minute)
				if w.chain.calls != calls {
					t.Error("the keychain was asked")
				}
				w.open("ann@example.org")
			})
		})
	}
}

// The new note is there, but a crash can still bring the old one back. So nothing is begun
// or ended that would then be wrong.
func TestANoteThatMayNotLast(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.paper.fault, w.paper.partly = errFault, true
		calls := len(w.cloud.Calls())
		if _, err := w.login("ann@example.org"); !errors.Is(err, errFault) || slices.Contains(w.cloud.Calls()[calls:], "Exchange") {
			t.Fatalf("%v, %q", err, w.cloud.Calls()[calls:])
		}
		w.paper.fault = nil
		w.pass(20 * time.Minute)
		w.settled(1)

		w.chain.saved = func() { w.paper.fault = errFault }
		w.mustLogin("ann@example.org")
		w.chain.saved, w.paper.fault = nil, nil
		w.pass(20 * time.Minute)
		w.open("ann@example.org")
		w.settled(1)
	})
}

// The note of before comes back after a power cut, and with it the sign-in that it names.
func TestNobodyComesBackAfterAPowerCut(t *testing.T) {
	for name, c := range map[string]struct {
		again bool // it is a sign-in over their own, and not a sign-out
		save  error
	}{
		"a sign-out": {}, "a replacement": {again: true},
		"a sign-out, and the keychain fails too": {save: errFault}, "a replacement, and the keychain fails too": {again: true, save: errFault},
		"a sign-out, and the keychain hangs": {save: context.DeadlineExceeded}, "a replacement, and the keychain hangs": {again: true, save: context.DeadlineExceeded},
		"a replacement, and the keychain stops": {again: true, save: context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				old := w.paper.note.Login
				w.cloud.Stall(cloudlinktest.Silent, "SignOut")
				durable := w.paper.note
				breaks := func() {
					durable = w.paper.note
					w.paper.fault, w.paper.partly = errFault, true
				}
				var err error
				if c.again {
					w.google.person = "ann@example.org"
					var began Started
					if began, err = w.Begin(w.Context(), here, ""); err != nil {
						t.Fatal(err)
					}
					// The item of the new one is there. That of the old one may not change any more.
					w.chain.saved = func() { w.chain.saved = nil; breaks(); w.chain.save = c.save }
					_, err = w.Finish(w.Context(), began.Attempt, "")
				} else {
					breaks()
					w.chain.save = c.save
					var left Left
					if left, err = w.Logout(w.Context()); err == nil && (left.StillKept || left.Unfinished == nil) {
						t.Errorf("%+v", left)
					}
				}
				if c.save != nil {
					if !errors.Is(err, ErrCanReturn) || err.Error() != ErrCanReturn.Error() {
						t.Fatal(err)
					}
					w.paper.fault, w.chain.save = nil, nil
					w.cloud.Stall("", "")
					w.pass(20 * time.Minute)
					if raw := w.chain.items["cloud/"+here+"/"+old]; raw != nil {
						t.Errorf("the keychain still has %s", raw)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				w.paper.note, w.paper.fault = durable, nil
				w.restart()
				w.who(SignedOut, "")
				w.cloud.Stall("", "")
				w.pass(20 * time.Minute)
				w.open()
				w.settled(0)
			})
		})
	}
}

// The renewal of a call goes on after a sign-out, and its answer comes when the session has
// ended and the item is deleted.
func TestALateRenewalBringsNoItemBack(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		time.Sleep(24*time.Hour - 10*time.Second)
		w.cloud.Stall(cloudlinktest.Late, "Renew")
		asked := make(chan struct{})
		go func() { defer close(asked); _, _ = w.WhoAmI(w.Context()) }()
		time.Sleep(time.Second)
		start := time.Now()
		if left, err := w.Logout(w.Context()); err != nil || left != (Left{Address: here}) || time.Since(start) != 15*time.Second {
			t.Errorf("%+v, %v after %v", left, err, time.Since(start))
		}
		w.settled(0)
		<-asked
		time.Sleep(time.Minute)
		if calls := w.cloud.Calls(); !slices.Contains(calls, "Renew") {
			t.Errorf("%q", calls)
		}
		w.settled(0)
	})
}

// Another sign-in can have finished since a Begin read the note.
func TestABeginThatIsOvertakenByItsOwnCloud(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		lg, note, err := w.current()
		if err != nil {
			t.Fatal(err)
		}
		if err := w.beside(w.Context(), here, nil, lg, note); err != nil {
			t.Error(err)
		}
		w.cloud.Down(true)
		if _, err := w.Logout(w.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.beside(w.Context(), here, nil, nil, w.paper.note); err != nil {
			t.Error(err)
		}
	})
}

// Those that have ended by themselves do not count for the limit.
func TestEndedSignInsMakeRoom(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.cloud.Stall(cloudlinktest.Silent, "SignOut")
		for range mostOver {
			w.mustLogin("ann@example.org")
		}
		if n := len(w.paper.note.Over); n != mostOver {
			t.Fatalf("%d are to be ended", n)
		}
		time.Sleep(25 * time.Hour)
		w.moves()
	})
}

// Also when the note cannot be read, a sign-out stops the sign-in that is under way.
func TestASignOutWithoutANoteStopsASignIn(t *testing.T) {
	in(t, func(w *world) {
		w.google.person = "ann@example.org"
		began, err := w.Begin(w.Context(), here, "")
		if err != nil {
			t.Fatal(err)
		}
		w.mu.Lock()
		w.noted = false
		w.mu.Unlock()
		w.paper.fault = errFault
		if _, err := w.Logout(w.Context()); !errors.Is(err, errFault) {
			t.Error(err)
		}
		w.paper.fault = nil
		if got, err := w.Finish(w.Context(), began.Attempt, ""); !errors.Is(err, ErrOvertaken) {
			t.Errorf("%+v, %v", got, err)
		}
	})
}

// The new note is there, but nobody can read that at the moment. It counts later, and may
// not last.
func TestANoteThatNobodyCanReadBack(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.paper.lands, w.paper.fault = true, errFault
		if _, err := w.Logout(w.Context()); !errors.Is(err, errFault) {
			t.Error(err)
		}
		w.paper.lands, w.paper.fault = false, nil
		writes := w.paper.writes
		if err := w.firm(); err != nil || w.paper.writes != writes+1 {
			t.Errorf("%v, %d writes", err, w.paper.writes-writes)
		}
		w.pass(20 * time.Minute)
		w.open()
		w.settled(0)
	})
}

// After the last sign-out nothing is left to do but to make the note last.
func TestTheLastNoteIsMadeToLast(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.paper.fault, w.paper.partly = errFault, true
		if left, err := w.Logout(w.Context()); err != nil || left != (Left{Address: here}) {
			t.Fatal(left, err)
		}
		w.settled(0)
		w.paper.fault = nil
		writes := w.paper.writes
		w.pass(20 * time.Minute)
		if n := w.paper.writes - writes; n != 1 {
			t.Errorf("%d writes", n)
		}
	})
}

// Nobody knows what is in an item that cannot be read, such as one of a later herdsman.
func TestAnItemOfAnotherKindCanBeWhole(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		w.chain.items["cloud/"+here+"/"+w.paper.note.Login] = []byte(`{"version":9}`)
		w.chain.delete = errFault
		w.restart()
		if left, err := w.Logout(w.Context()); err != nil || !left.StillKept {
			t.Errorf("%+v, %v", left, err)
		}
	})
}

// A sign-out takes the attempt away first and stops its context a moment later. In between
// the sign-in must not count either.
func TestASignInThatWasTakenAwayDoesNotCount(t *testing.T) {
	in(t, func(w *world) {
		w.chain.saved = func() {
			w.chain.saved = nil
			w.mu.Lock()
			defer w.mu.Unlock()
			w.detach()
		}
		if got, err := w.login("ann@example.org"); !errors.Is(err, ErrOvertaken) {
			t.Errorf("%+v, %v", got, err)
		}
		w.who(SignedOut, "")
		w.pass(20 * time.Minute)
		w.open()
		w.settled(0)
	})
}

// An ending can have read the note before the sign-in counted.
func TestAnEndingSparesTheOneThatCounts(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		if err := w.end(w.Context(), w.paper.note.Login); err != nil {
			t.Error(err)
		}
		w.who(SignedIn, "ann@example.org")
		w.settled(1)
	})
}

// A renewal can come back after the sign-out has reduced the item.
func TestALateRenewalStaysReduced(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		lg, _, err := w.current()
		if err != nil {
			t.Fatal(err)
		}
		session, _, _ := lg.slot.peek()
		lg.slot.leave()
		session.RenewalToken = "the next one"
		if err := errors.Join(lg.slot.bare(w.Context()), lg.slot.Save(w.Context(), session)); err != nil {
			t.Fatal(err)
		}
		raw := w.chain.items[lg.slot.name]
		if !bytes.Contains(raw, []byte("the next one")) || bytes.Contains(raw, []byte("access_token")) || bytes.Contains(raw, []byte("google-refresh")) {
			t.Errorf("the keychain has %s", raw)
		}
	})
}

// A renewal can have begun to keep its tokens before the sign-out, and come to its turn
// after the item was reduced.
func TestARenewalThatWaitsMeetsAReducedItem(t *testing.T) {
	for name, next := range map[string]string{"new tokens": "the next one", "the end of the session": ""} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				w.mustLogin("ann@example.org")
				lg, _, err := w.current()
				if err != nil {
					t.Fatal(err)
				}
				s := lg.slot
				session, _, _ := s.peek()
				if session.RenewalToken = next; next == "" {
					session = cloud.Session{}
				}
				if err := s.io.take(w.Context()); err != nil {
					t.Fatal(err)
				}
				saved := make(chan error, 1)
				go func() { saved <- s.Save(w.Context(), session) }()
				synctest.Wait()
				// This is the sign-out, which has the turn.
				s.leave()
				s.mu.Lock()
				s.reduce()
				s.dirty = true
				s.mu.Unlock()
				s.io.give()
				if err := <-saved; err != nil {
					t.Fatal(err)
				}
				kept, who, _ := s.peek()
				if kept.RenewalToken == "" || next != "" && kept.RenewalToken != next || kept.AccessToken != "" || who.grant != (Grant{}) || who.subject == "" {
					t.Error("what is known is not what a sign-out needs")
				}
				if raw := w.chain.items[s.name]; raw == nil || bytes.Contains(raw, []byte("access_token")) || bytes.Contains(raw, []byte("person_id")) {
					t.Errorf("the keychain has %s", raw)
				}
			})
		})
	}
}

// Others can have a sign-in in their hands, so it does not change. One whose client does not
// know what the slot knows gives way to another.
func TestASignInKeepsItsClient(t *testing.T) {
	in(t, func(w *world) {
		var before login
		var held *login
		w.chain.saved = func() {
			w.chain.saved = nil
			w.mu.Lock()
			for _, lg := range w.logins {
				held, before = lg, *lg
			}
			w.mu.Unlock()
			w.cloud.Down(true)
			w.paper.fault = errFault
		}
		if _, err := w.login("ann@example.org"); !errors.Is(err, errFault) {
			t.Fatal(err)
		}
		if held == nil || held.client != before.client || held.ctx.Err() == nil {
			t.Error("the client of a sign-in is another one now, or the sign-in goes on")
		}
		w.paper.fault = nil
		w.cloud.Down(false)
		w.pass(20 * time.Minute)
		w.open()
		w.settled(0)
	})
}

// What is known needs no keychain, also while that hangs for somebody else.
func TestWhatIsKnownDoesNotWait(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin("ann@example.org")
		lg, _, err := w.current()
		if err != nil {
			t.Fatal(err)
		}
		if err := lg.slot.io.take(w.Context()); err != nil {
			t.Fatal(err)
		}
		defer lg.slot.io.give()
		if session, _, err := lg.slot.read(w.Context()); err != nil || session == (cloud.Session{}) {
			t.Error(err)
		}
	})
}

func TestSecretsAreNotPrinted(t *testing.T) {
	grant := Grant{Renewal: "PLANTED", Nonce: "PLANTED", ClientSecret: "PLANTED"}
	for _, value := range []any{grant, &grant, Proof{IDToken: "PLANTED", Grant: grant}, account{grant: grant}, &attempt{challenge: "PLANTED", clouds: "PLANTED"}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if text := fmt.Sprintf(verb, value); strings.Contains(text, "PLANTED") {
				t.Errorf("%s of %T is %s", verb, value, text)
			}
		}
	}
}
