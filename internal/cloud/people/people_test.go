package people_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

var ctx = context.Background()

func world(t *testing.T) (*peopletest.World, *memory.Store) {
	store := memory.New()
	return peopletest.NewWorld(t, peopletest.OnMemory(store)), store
}

func TestSignInAndItsTimes(t *testing.T) {
	w, _ := world(t)
	issued := w.Clock.Now().Truncate(time.Second)
	got := w.SignIn("ann")
	if !got.Mark.Equal(issued.Add(24*time.Hour)) || !got.AccessExpires.Equal(w.Clock.Now().Truncate(time.Millisecond).Add(5*time.Minute)) {
		t.Errorf("mark %v, access until %v", got.Mark, got.AccessExpires)
	}
	who := w.Who(got)
	if who.Person() == "" || who.OnlyAddsUsage() {
		t.Errorf("%+v", who)
	}
	w.Clock.Add(5*time.Minute - time.Millisecond)
	w.Who(got)
	w.Clock.Add(time.Millisecond)
	_, err := w.Authenticate(ctx, got.Access)
	w.Refused(err, people.Expired)
}

// Whoever asks what a sign-in is gets it as it is in that transaction.
func TestASessionIsNewerThanTheLastEnd(t *testing.T) {
	w, _ := world(t)
	session := func(got people.Tokens) (out people.Session, err error) {
		who := w.Who(got)
		err = w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error { out, err = w.Session(v, who); return err })
		return out, err
	}
	first := w.SignIn("ann")
	s, err := session(first)
	w.OK(err)
	if now := w.Clock.Now().Truncate(time.Millisecond); s.Person.ID != w.Who(first).Person() || !s.Ends.Equal(first.Mark) || !s.Now.Equal(now) || !first.Given.Equal(now) ||
		!s.SignedIn.Equal(first.Mark.Add(-24*time.Hour)) {
		t.Errorf("%+v", s)
	}
	old := w.Who(first)
	w.OK(w.EndAccess(ctx, s.Person.ID))
	if err := w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error { _, err := w.Session(v, old); return err }); people.ReasonOf(err) != people.AccessEnded {
		t.Errorf("after an end: %v", err)
	}
	// The provider dates in whole seconds, so its date can be before the end.
	w.Clock.Add(time.Millisecond)
	s, err = session(w.SignIn("ann"))
	w.OK(err)
	if !s.SignedIn.After(s.Person.Ended) || s.SignedIn.After(s.Now) {
		t.Errorf("signed in at %v, ended at %v, and it is %v", s.SignedIn, s.Person.Ended, s.Now)
	}
	w.Clock.Add(2 * people.Tolerance) // Only then a token without a challenge is surely younger than the end.
	who, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
	w.OK(err)
	if err := w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error { _, err := w.Session(v, who); return err }); people.ReasonOf(err) != people.NotPresent {
		t.Errorf("a token for usage has a session: %v", err)
	}
}

func TestTheRuleOfAnEndIsTheOneThatAllowedIt(t *testing.T) {
	w, _ := world(t)
	id := w.Who(w.SignIn("ann")).Person()
	seen := &seenOrders{Changes: w.Fixture.Changes}
	w.Fixture.Changes = seen
	w.Restart(w.Fixture)
	order := w.Order()
	order.Rule = "made-up"
	order.Allowed = func(context.Context) (string, error) { return "platform-admin", nil }
	_, err := w.Service.EndAccess(ctx, order, id)
	w.OK(err)
	if seen.rule != "platform-admin" {
		t.Errorf("it is written down as %q", seen.rule)
	}
}

type seenOrders struct {
	people.Changes
	rule string
}

func (s *seenOrders) Do(ctx context.Context, o people.Order, e people.Ending) (people.Done, error) {
	s.rule = o.Rule
	return s.Changes.Do(ctx, o, e)
}

// Each row is one wrong thing in an exchange that is right in everything else.
func TestExchangeRefuses(t *testing.T) {
	other, err := origin.Parse("https://evil.example")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		with func(w *peopletest.World, challenge string, proof *people.Proof) string
		want people.Reason
	}{
		{"V8 a missing nonce", func(_ *peopletest.World, c string, p *people.Proof) string { p.Nonce = ""; return c }, people.BadNonce},
		{"V8 the challenge itself as the nonce", func(_ *peopletest.World, c string, p *people.Proof) string { p.Nonce = c; return c }, people.BadNonce},
		{"V8 the nonce of another challenge", func(w *peopletest.World, c string, p *people.Proof) string {
			p.Nonce = w.Home.Nonce(w.Challenge())
			return c
		}, people.BadNonce},
		{"T1 a token that another address got with our challenge", func(_ *peopletest.World, c string, p *people.Proof) string { p.Nonce = other.Nonce(c); return c }, people.BadNonce},
		{"a challenge that is 5 minutes old", func(w *peopletest.World, c string, _ *people.Proof) string {
			w.Clock.Add(5 * time.Minute)
			return c
		}, people.BadChallenge},
		{"a challenge of nobody", func(w *peopletest.World, _ string, p *people.Proof) string {
			p.Nonce = w.Home.Nonce("made up")
			return "made up"
		}, people.BadChallenge},
		{"an empty challenge", func(w *peopletest.World, _ string, p *people.Proof) string { p.Nonce = w.Home.Nonce(""); return "" }, people.BadChallenge},
		{"a changed challenge", func(w *peopletest.World, c string, p *people.Proof) string {
			c = changed(c)
			p.Nonce = w.Home.Nonce(c)
			return c
		}, people.BadChallenge},
		{"a challenge from before a restart", func(w *peopletest.World, c string, _ *people.Proof) string { w.Restart(w.Fixture); return c }, people.BadChallenge},
		{"a check that takes longer than the challenge lives", func(w *peopletest.World, c string, _ *people.Proof) string {
			w.Google.During(func() { w.Clock.Add(5 * time.Minute) })
			return c
		}, people.BadChallenge},
		{"a proof whose 24 hours are over", func(_ *peopletest.World, c string, p *people.Proof) string {
			p.Issued = p.Issued.Add(-24 * time.Hour)
			return c
		}, people.PastMark},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, store := world(t)
			challenge := w.Challenge()
			proof := w.Proof("ann", w.Home.Nonce(challenge))
			challenge = c.with(w, challenge, &proof)
			got, err := w.Exchange(ctx, challenge, w.Google.Token(proof))
			w.Refused(err, c.want)
			if families, credentials, spent := store.Size(); got != (people.Tokens{}) || families+credentials+spent != 0 {
				t.Error("something was made", families, credentials, spent)
			}
		})
	}
	t.Run("V8 a challenge that was used", func(t *testing.T) {
		w, _ := world(t)
		challenge, token := w.Begin("ann")
		first, err := w.Exchange(ctx, challenge, token)
		w.OK(err)
		for _, step := range []time.Duration{0, 5*time.Minute - time.Millisecond, time.Millisecond, 10 * time.Minute} {
			w.Clock.Add(step)
			w.SignIn("bob") // This takes the rows away that are of no use any more.
			_, err = w.Exchange(ctx, challenge, token)
			w.Refused(err, people.BadChallenge)
		}
		_, err = w.Renew(ctx, first.Renewal)
		w.OK(err)
	})
	t.Run("a last moment is still in time", func(t *testing.T) {
		w, _ := world(t)
		challenge, token := w.Begin("ann")
		w.Clock.Add(5*time.Minute - time.Millisecond)
		_, err := w.Exchange(ctx, challenge, token)
		w.OK(err)
	})
	t.Run("an outage is no refusal and uses nothing up", func(t *testing.T) {
		w, _ := world(t)
		challenge, token := w.Begin("ann")
		w.Google.Down(true)
		_, err := w.Exchange(ctx, challenge, token)
		if !errors.Is(err, people.ErrUnavailable) || people.ReasonOf(err) != "" {
			t.Error(err)
		}
		w.Google.Down(false)
		_, err = w.Exchange(ctx, challenge, token)
		w.OK(err)
	})
}

func TestAProviderWithAFastClockGivesNoMoreTime(t *testing.T) {
	w, _ := world(t)
	challenge := w.Challenge()
	proof := w.Proof("ann", w.Home.Nonce(challenge))
	proof.Issued = proof.Issued.Add(time.Minute)
	got, err := w.Exchange(ctx, challenge, w.Google.Token(proof))
	w.OK(err)
	if want := w.Clock.Now().Truncate(time.Millisecond).Add(24 * time.Hour); !got.Mark.Equal(want) {
		t.Errorf("mark %v, want %v", got.Mark, want)
	}
}

func TestRenewal(t *testing.T) {
	t.Run("a new pair, and the mark stays", func(t *testing.T) {
		w, _ := world(t)
		one := w.SignIn("ann")
		w.Clock.Add(time.Hour)
		two, err := w.Renew(ctx, one.Renewal)
		w.OK(err)
		if two.Access == one.Access || two.Renewal == one.Renewal || !two.Mark.Equal(one.Mark) {
			t.Error("the pair is not new, or the mark moved")
		}
		w.Who(two)
	})
	t.Run("a second use ends the family, and only that one", func(t *testing.T) {
		w, _ := world(t)
		one, elsewhere := w.SignIn("ann"), w.SignIn("ann")
		two, err := w.Renew(ctx, one.Renewal)
		w.OK(err)
		who := w.Who(two)
		stream, done, err := w.Follow(ctx, who)
		w.OK(err)
		defer done()
		_, err = w.Renew(ctx, one.Renewal)
		w.Refused(err, people.Reused)
		_, err = w.Authenticate(ctx, two.Access)
		w.Refused(err, people.NoToken)
		_, err = w.Renew(ctx, two.Renewal)
		w.Refused(err, people.NoToken)
		if stream.Err() == nil {
			t.Error("the open answer goes on")
		}
		w.Refused(w.Confirm(who), people.NoToken)
		w.Who(elsewhere)
	})
	t.Run("a second use ends the family, whatever becomes of the request", func(t *testing.T) {
		for name, full := range map[string]bool{"it is cancelled behind the commit": false, "it is cancelled and there is no room": true} {
			w, _ := world(t)
			start := w.SignIn("ann")
			next, err := w.Renew(ctx, start.Renewal)
			w.OK(err)
			asked, cancel := context.WithCancel(ctx)
			on := w.Fixture
			on.Store = &lastWrite{w.Fixture.Store, cancel, full}
			w.Restart(on)
			stream, done, err := w.Follow(ctx, w.Who(next))
			w.OK(err)
			defer done()
			_, err = w.Renew(asked, start.Renewal)
			w.Refused(err, people.Reused)
			if stream.Err() == nil {
				t.Errorf("%s: the open answer goes on", name)
			}
			w.Restart(w.Fixture)
			_, err = w.Authenticate(ctx, next.Access)
			w.Refused(err, people.NoToken)
		}
	})
	t.Run("V11 no token does the work of another", func(t *testing.T) {
		w, _ := world(t)
		got := w.SignIn("ann")
		google := w.Google.Token(w.Proof("ann", ""))
		_, err := w.Authenticate(ctx, got.Renewal)
		w.Refused(err, people.WrongKind)
		_, err = w.Renew(ctx, got.Access)
		w.Refused(err, people.WrongKind)
		for _, other := range []string{google, "", "Bearer " + got.Access} {
			_, err = w.Authenticate(ctx, other)
			w.Refused(err, people.NoToken)
			_, err = w.Renew(ctx, other)
			w.Refused(err, people.NoToken)
		}
		for _, own := range []string{got.Access, got.Renewal} {
			_, err = w.AuthenticateUsage(ctx, own)
			w.Refused(err, people.BadProof)
			_, err = w.Exchange(ctx, w.Challenge(), own)
			w.Refused(err, people.BadProof)
		}
	})
	t.Run("nothing lives past the mark", func(t *testing.T) {
		w, _ := world(t)
		got := w.SignIn("ann")
		var err error
		for w.Clock.Now().Add(4 * time.Minute).Before(got.Mark) {
			w.Clock.Add(4 * time.Minute)
			got, err = w.Renew(ctx, got.Renewal)
			w.OK(err)
		}
		if got.AccessExpires.After(got.Mark) {
			t.Errorf("access until %v, mark %v", got.AccessExpires, got.Mark)
		}
		w.Clock.Add(got.Mark.Sub(w.Clock.Now()) - time.Millisecond)
		who := w.Who(got)
		w.Clock.Add(time.Millisecond)
		_, err = w.Authenticate(ctx, got.Access)
		w.Refused(err, people.PastMark)
		_, err = w.Renew(ctx, got.Renewal)
		w.Refused(err, people.PastMark)
		_, err = w.Extend(ctx, got.Renewal, w.Google.Token(w.Proof("ann", "")))
		w.Refused(err, people.PastMark)
		w.Refused(w.Confirm(who), people.Expired)
	})
}

func TestNewMark(t *testing.T) {
	t.Run("three days on one sign-in", func(t *testing.T) {
		w, _ := world(t)
		got := w.SignIn("ann")
		for range 6 {
			w.Clock.Add(12 * time.Hour)
			next, err := w.Extend(ctx, got.Renewal, w.Google.Token(w.Proof("ann", "")))
			w.OK(err)
			if !next.Mark.Equal(w.Clock.Now().Truncate(time.Second).Add(24 * time.Hour)) {
				t.Errorf("mark %v", next.Mark)
			}
			got = next
		}
		w.Who(got)
	})
	for _, c := range []struct {
		name string
		with func(*people.Proof)
		want people.Reason
	}{
		{"another person", func(p *people.Proof) { p.Subject = "bob" }, people.OtherPerson},
		{"another issuer", func(p *people.Proof) { p.Issuer = "https://other.example" }, people.OtherPerson},
		{"another client", func(p *people.Proof) { p.Client = "client-2" }, people.OtherPerson},
		{"V7 a token that is too old", func(p *people.Proof) { p.Issued = p.Issued.Add(-5*time.Minute - time.Second) }, people.OldProof},
		{"V8 another nonce", func(p *people.Proof) { p.Nonce = "other" }, people.BadNonce},
		{"nothing wrong", func(*people.Proof) {}, ""},
		{"almost 5 minutes old", func(p *people.Proof) { p.Issued = p.Issued.Add(-4*time.Minute - 59*time.Second) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, _ := world(t)
			got := w.SignIn("ann")
			w.Clock.Add(time.Hour)
			proof := w.Proof("ann", "")
			c.with(&proof)
			next, err := w.Extend(ctx, got.Renewal, w.Google.Token(proof))
			w.Refused(err, c.want)
			if c.want == "" {
				return
			}
			if next != (people.Tokens{}) {
				t.Error("tokens came with a refusal")
			}
			// A refusal blocks nothing for good.
			_, err = w.Extend(ctx, got.Renewal, w.Google.Token(w.Proof("ann", "")))
			w.OK(err)
		})
	}
	t.Run("the original nonce is right, and the token has to be a newer one", func(t *testing.T) {
		w, _ := world(t)
		challenge, token := w.Begin("ann")
		got, err := w.Exchange(ctx, challenge, token)
		w.OK(err)
		_, err = w.Extend(ctx, got.Renewal, token)
		w.Refused(err, people.OldProof)
		w.Clock.Add(time.Second)
		again := w.Google.Token(w.Proof("ann", w.Home.Nonce(challenge)))
		next, err := w.Extend(ctx, got.Renewal, again)
		w.OK(err)
		_, err = w.Extend(ctx, next.Renewal, again)
		w.Refused(err, people.OldProof)
	})
	t.Run("while Google is away the mark stays where it is", func(t *testing.T) {
		w, _ := world(t)
		got := w.SignIn("ann")
		w.Clock.Add(23 * time.Hour)
		token := w.Google.Token(w.Proof("ann", ""))
		w.Google.Down(true)
		_, err := w.Extend(ctx, got.Renewal, token)
		if !errors.Is(err, people.ErrUnavailable) {
			t.Error(err)
		}
		got, err = w.Renew(ctx, got.Renewal)
		w.OK(err)
		w.Clock.Add(time.Hour)
		_, err = w.Renew(ctx, got.Renewal)
		w.Refused(err, people.PastMark)
		w.Google.Down(false)
		w.SignIn("ann")
	})
}

func TestUsageToken(t *testing.T) {
	t.Run("it adds somebody's own usage and nothing else", func(t *testing.T) {
		w, store := world(t)
		proof := w.Proof("ann", "whatever the computer chose")
		proof.Email = peopletest.FirstEmail
		who, err := w.AuthenticateUsage(ctx, w.Google.Token(proof))
		w.OK(err)
		if !who.OnlyAddsUsage() || who.Person() == "" {
			t.Errorf("%+v", who)
		}
		w.OK(w.Confirm(who))
		if families, credentials, _ := store.Size(); families+credentials != 0 || len(w.Around.Admins()) != 0 {
			t.Error("a session or an admin was made")
		}
		// The same person is still the first admin at an interactive sign-in.
		challenge := w.Challenge()
		proof.Nonce = w.Home.Nonce(challenge)
		_, err = w.Exchange(ctx, challenge, w.Google.Token(proof))
		w.OK(err)
		if len(w.Around.Admins()) != 1 || w.Around.Admins()[0] != who.Person() {
			t.Error(w.Around.Admins(), who.Person())
		}
	})
	t.Run("V7 no older than an hour", func(t *testing.T) {
		w, _ := world(t)
		proof := w.Proof("ann", "")
		proof.Expires = proof.Issued.Add(100 * time.Hour)
		token := w.Google.Token(proof)
		w.Clock.Add(proof.Issued.Add(time.Hour + people.Tolerance - time.Millisecond).Sub(w.Clock.Now()))
		who, err := w.AuthenticateUsage(ctx, token)
		w.OK(err)
		w.OK(w.Confirm(who))
		w.Clock.Add(time.Millisecond)
		_, err = w.AuthenticateUsage(ctx, token)
		w.Refused(err, people.OldProof)
		w.Refused(w.Confirm(who), people.Expired) // The request that came in time ends then too.
	})
	t.Run("a request ends with its token", func(t *testing.T) {
		w, _ := world(t)
		proof := w.Proof("ann", "")
		proof.Expires = proof.Issued.Add(10 * time.Minute)
		who, err := w.AuthenticateUsage(ctx, w.Google.Token(proof))
		w.OK(err)
		w.Clock.Add(proof.Expires.Add(people.Tolerance - time.Millisecond).Sub(w.Clock.Now()))
		w.OK(w.Confirm(who))
		w.Clock.Add(time.Millisecond)
		w.Refused(w.Confirm(who), people.Expired)
	})
}

func TestV12APersonIsIssuerAndSubject(t *testing.T) {
	w, _ := world(t)
	id := func(change func(*people.Proof)) string {
		challenge := w.Challenge()
		proof := w.Proof("ann", w.Home.Nonce(challenge))
		change(&proof)
		got, err := w.Exchange(ctx, challenge, w.Google.Token(proof))
		w.OK(err)
		return w.Who(got).Person()
	}
	ann := id(func(*people.Proof) {})
	if id(func(p *people.Proof) { p.Email = "married@example.org" }) != ann {
		t.Error("another email made another person")
	}
	if id(func(p *people.Proof) { p.Subject = "2" }) == ann {
		t.Error("the same email made the same person")
	}
	if id(func(p *people.Proof) { p.Issuer = "https://other.example" }) == ann {
		t.Error("two issuers share a person")
	}
}

// While an installation is closed, one person is let in, however they come.
func TestAClosedInstallationLetsOnePersonIn(t *testing.T) {
	w, _ := world(t)
	ann, bob := w.SignIn("ann"), w.SignIn("bob")
	only := w.Who(ann).Person()
	annsTab, err := begin(w, "ann").finish()
	w.OK(err)
	bobsTab, err := begin(w, "bob").finish()
	w.OK(err)
	restart := func(person string) {
		t.Helper()
		o := w.Options()
		o.OnlyPerson = person
		s, err := people.New(o)
		w.OK(err)
		w.Service = s
	}
	w.Clock.Add(2 * people.Tolerance)
	usage := func(who string) error {
		_, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof(who, "")))
		return err
	}
	enter := func(who string) error {
		challenge := w.Challenge()
		_, err := w.Exchange(ctx, challenge, w.Google.Token(w.Proof(who, w.Home.Nonce(challenge))))
		return err
	}
	w.OK(usage("ann"))
	restart(only)
	w.OK(enter("ann"))
	whoInBrowser(w, annsTab)
	again, err := begin(w, "ann").finish()
	w.OK(err)
	whoInBrowser(w, again)
	ann, err = w.Renew(ctx, ann.Renewal)
	w.OK(err)
	w.Who(ann)
	// Somebody who was here, and somebody new, with a sign-in and without one.
	for _, who := range []string{"bob", "eve"} {
		if err := enter(who); people.ReasonOf(err) != people.Closed || !errors.Is(err, people.ErrProofRefused) || strings.Contains(err.Error(), "closed") {
			t.Errorf("%s comes in: %v", who, err)
		}
		if _, err := begin(w, who).finish(); people.ReasonOf(err) != people.Closed || !errors.Is(err, people.ErrProofRefused) || strings.Contains(err.Error(), "closed") {
			t.Errorf("%s comes in with a browser: %v", who, err)
		}
	}
	_, err = w.AuthenticateBrowser(ctx, bobsTab.Secret)
	w.Refused(err, people.Closed)
	_, err = w.Authenticate(ctx, bob.Access)
	w.Refused(err, people.Closed)
	_, err = w.Renew(ctx, bob.Renewal)
	w.Refused(err, people.Closed)
	_, err = w.Extend(ctx, bob.Renewal, w.Google.Token(w.Proof("bob", "")))
	w.Refused(err, people.Closed)
	// Usage waits, and is not refused. That holds for the admin too, and for a token that is no good.
	for _, who := range []string{"ann", "bob", "eve"} {
		if err := usage(who); !errors.Is(err, people.ErrUnavailable) || people.ReasonOf(err) != "" {
			t.Errorf("usage of %s: %v", who, err)
		}
	}
	if _, err := w.AuthenticateUsage(ctx, "no token"); !errors.Is(err, people.ErrUnavailable) {
		t.Errorf("usage of nobody: %v", err)
	}
	w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error {
		if _, known, err := v.PersonBy(w.Proof("eve", "").Identity); err != nil || known {
			t.Errorf("eve was added: %v", err)
		}
		return nil
	}))
	restart("")
	w.Who(bob)
	whoInBrowser(w, bobsTab)
	w.OK(enter("eve"))
	w.OK(usage("bob"))
}

func TestFirstAdmin(t *testing.T) {
	signIn := func(w *peopletest.World, subject, email string) error {
		challenge := w.Challenge()
		proof := w.Proof(subject, w.Home.Nonce(challenge))
		proof.Email = email
		_, err := w.Exchange(ctx, challenge, w.Google.Token(proof))
		return err
	}
	w, _ := world(t)
	w.OK(signIn(w, "ann", "ann@example.org"))
	w.OK(signIn(w, "ann2", "fir\u017ft@example.org")) // A long s folds into an s.
	if len(w.Around.Admins()) != 0 {
		t.Fatal("somebody else is the first admin")
	}
	w.Around.Fail = errors.New("no")
	if err := signIn(w, "bob", peopletest.FirstEmail); !errors.Is(err, w.Around.Fail) {
		t.Error(err)
	}
	w.Around.Fail = nil
	w.OK(signIn(w, "bob", strings.ToUpper(peopletest.FirstEmail)))
	w.OK(signIn(w, "bob", peopletest.FirstEmail))
	w.OK(signIn(w, "eve", peopletest.FirstEmail)) // The address was given to somebody else.
	w.Restart(w.Fixture)
	w.OK(signIn(w, "eve", peopletest.FirstEmail))
	if len(w.Around.Admins()) != 1 {
		t.Errorf("%d first admins", len(w.Around.Admins()))
	}
}

// Each end is tried against everything that a person can hold.
func TestR1TheThreeEnds(t *testing.T) {
	for _, c := range []struct {
		name     string
		end      func(*peopletest.World, string) error
		returns  bool
		inflight people.Reason
	}{
		{"end access", func(w *peopletest.World, id string) error { return w.EndAccess(ctx, id) }, true, people.AccessEnded},
		{"R2 remove", func(w *peopletest.World, id string) error { return w.Remove(ctx, id) }, false, people.PersonRemoved},
		{"purge", func(w *peopletest.World, id string) error {
			return errors.Join(w.Remove(ctx, id), w.Purge(ctx, id))
		}, false, people.PersonRemoved},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, store := world(t)
			first, second, bystander := w.SignIn("ann"), w.SignIn("ann"), w.SignIn("bob")
			who := w.Who(first)
			usage := w.Google.Token(w.Proof("ann", ""))
			sender, err := w.AuthenticateUsage(ctx, usage)
			w.OK(err)
			stream, done, err := w.Follow(ctx, who)
			w.OK(err)
			defer done()
			theirs, doneToo, err := w.Follow(ctx, w.Who(bystander))
			w.OK(err)
			defer doneToo()
			challenge, token := w.Begin("ann") // A sign-in that is not finished.
			w.Clock.Add(time.Second)
			w.OK(c.end(w, who.Person()))

			for _, tokens := range []people.Tokens{first, second} {
				_, err = w.Authenticate(ctx, tokens.Access)
				w.Refused(err, people.NoToken)
				_, err = w.Renew(ctx, tokens.Renewal)
				w.Refused(err, people.NoToken)
				_, err = w.Extend(ctx, tokens.Renewal, w.Google.Token(w.Proof("ann", "")))
				w.Refused(err, people.NoToken)
			}
			_, err = w.Exchange(ctx, challenge, token)
			w.Refused(err, c.inflight)
			_, err = w.AuthenticateUsage(ctx, usage)
			w.Refused(err, c.inflight)
			w.Refused(w.Confirm(who), c.inflight) // R4: a request that began before.
			w.Refused(w.Confirm(sender), c.inflight)
			if stream.Err() == nil { // R3
				t.Error("an open answer goes on")
			}
			if _, _, err = w.Follow(ctx, who); people.ReasonOf(err) != c.inflight {
				t.Error(err)
			}
			if w.Around.StoppedFor(who.Person()) == 0 || w.Around.StoppedFor(w.Who(bystander).Person()) != 0 {
				t.Error("the waiting work", w.Fixture.Notes())
			}
			if theirs.Err() != nil {
				t.Error("somebody else's answer was cut")
			}
			if families, _, _ := store.Size(); families != 1 {
				t.Errorf("%d families are left", families)
			}

			// What comes after the end.
			w.Clock.Add(2 * people.Tolerance)
			later := w.Google.Token(w.Proof("ann", ""))
			challenge, token = w.Begin("ann")
			_, errUsage := w.AuthenticateUsage(ctx, later)
			back, errSignIn := w.Exchange(ctx, challenge, token)
			if c.returns {
				w.OK(errors.Join(errUsage, errSignIn))
				if w.Who(back).Person() != who.Person() {
					t.Error("they came back as somebody else")
				}
				return
			}
			w.Refused(errUsage, people.PersonRemoved)
			w.Refused(errSignIn, people.PersonRemoved)
			w.OK(w.TakeBack(ctx, who.Person()))
			_, err = w.AuthenticateUsage(ctx, later)
			w.Refused(err, people.AccessEnded) // It is from the time of the block.
			_, err = w.Exchange(ctx, challenge, token)
			w.Refused(err, people.AccessEnded)
			_, err = w.Authenticate(ctx, first.Access)
			w.Refused(err, people.NoToken)
			w.Refused(w.Confirm(who), people.AccessEnded)
			w.Clock.Add(time.Second)
			if w.Who(w.SignIn("ann")).Person() != who.Person() {
				t.Error("they came back as somebody else")
			}
		})
	}
}

// The provider's clock can be behind or ahead of ours by the tolerance, so a token with
// a time that near to an end does not count.
func TestUsageTokensAroundAnEnd(t *testing.T) {
	w, _ := world(t)
	id := w.Who(w.SignIn("ann")).Person()
	w.OK(w.EndAccess(ctx, id))
	end := w.Clock.Now().Truncate(time.Millisecond)
	w.Clock.Add(10 * time.Minute)
	for _, c := range []struct {
		after time.Duration
		want  people.Reason
	}{{-time.Hour + 11*time.Minute, people.AccessEnded}, {0, people.AccessEnded}, {people.Tolerance, people.AccessEnded}, {people.Tolerance + time.Millisecond, ""}} {
		proof := w.Proof("ann", "")
		proof.Issued = end.Add(c.after)
		proof.Expires = proof.Issued.Add(time.Hour)
		_, err := w.AuthenticateUsage(ctx, w.Google.Token(proof))
		w.Refused(err, c.want)
	}
	// An exchange needs no such distance: our own challenge says when it began.
	w.OK(w.EndAccess(ctx, id))
	w.Clock.Add(time.Millisecond)
	w.SignIn("ann")
}

func TestAnEndDuringTheCheckOfAToken(t *testing.T) {
	for name, end := range map[string]func(*peopletest.World, string) error{
		"end access": func(w *peopletest.World, id string) error { return w.EndAccess(ctx, id) },
		"remove":     func(w *peopletest.World, id string) error { return w.Remove(ctx, id) },
		"restore":    func(w *peopletest.World, _ string) error { w.Fixture.Restore(w.Clock.Now()); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			for what, do := range map[string]func(w *peopletest.World, have people.Tokens) error{
				"exchange": func(w *peopletest.World, _ people.Tokens) error {
					challenge, token := w.Begin("ann")
					_, err := w.Exchange(ctx, challenge, token)
					return err
				},
				"extend": func(w *peopletest.World, have people.Tokens) error {
					_, err := w.Extend(ctx, have.Renewal, w.Google.Token(w.Proof("ann", "")))
					return err
				},
				"usage": func(w *peopletest.World, _ people.Tokens) error {
					_, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
					return err
				},
			} {
				w, _ := world(t)
				have := w.SignIn("ann")
				id := w.Who(have).Person()
				w.Clock.Add(time.Minute)
				w.Google.During(func() { w.OK(end(w, id)) })
				if err := do(w, have); people.ReasonOf(err) == "" {
					t.Errorf("%s: %v", what, err)
				}
			}
		})
	}
}

func TestTheRulesOfAnEnd(t *testing.T) {
	w, store := world(t)
	have := w.SignIn("ann")
	id := w.Who(have).Person()
	for _, err := range []error{w.EndAccess(ctx, "nobody"), w.Remove(ctx, ""), w.TakeBack(ctx, "nobody"), w.Purge(ctx, "nobody")} {
		if !errors.Is(err, people.ErrNoPerson) {
			t.Error(err)
		}
	}
	// Somebody who is here is neither purged nor taken back, and keeps the access.
	if !errors.Is(w.Purge(ctx, id), people.ErrNotRemoved) || !errors.Is(w.TakeBack(ctx, id), people.ErrNotRemoved) {
		t.Error("it needs a removal first")
	}
	w.Around.Last = id
	if err := w.Remove(ctx, id); !errors.Is(err, peopletest.ErrLastAdmin) {
		t.Error(err)
	}
	w.Around.Last = ""
	w.Around.Fail = errors.New("no")
	if err := w.EndAccess(ctx, id); !errors.Is(err, w.Around.Fail) {
		t.Error(err)
	}
	w.Around.Fail = nil
	w.Who(have) // All of that changed nothing.

	w.OK(w.Remove(ctx, id))
	person := func() (p people.Person) {
		w.OK(store.Read(ctx, func(_ context.Context, v people.View) error { p, _, _ = v.Person(id); return nil }))
		return p
	}
	if p := person(); p.Email != "ann@example.org" || p.State != people.Removed {
		t.Errorf("a removal keeps the record: %+v", p)
	}
	w.OK(w.Purge(ctx, id))
	if p := person(); p.Email != "" || p.State != people.Removed || p.Subject != "ann" {
		t.Errorf("a purge keeps the block and no name: %+v", p)
	}
	if !person().EmailFrom.IsZero() {
		t.Error("a purge leaves the time of the email")
	}
	// An end is never dated earlier than it was, and only somebody who takes the person
	// back dates it anew.
	ended := person().Ended
	w.Clock.Correct(-time.Hour)
	w.Restart(w.Fixture)
	w.OK(errors.Join(w.EndAccess(ctx, id), w.Remove(ctx, id), w.Purge(ctx, id)))
	if !person().Ended.Equal(ended) {
		t.Error("the end moved back")
	}
	w.OK(w.TakeBack(ctx, id))
	if !person().Ended.Equal(w.Clock.Now().Truncate(time.Millisecond)) {
		t.Errorf("the end is at %v", person().Ended)
	}
}

func TestEpoch(t *testing.T) {
	w, _ := world(t)
	have := w.SignIn("ann")
	who := w.Who(have)
	stream, done, err := w.Follow(ctx, who)
	w.OK(err)
	defer done()
	known, unknown := w.Google.Token(w.Proof("ann", "")), w.Google.Token(w.Proof("bob", ""))
	sender, err := w.AuthenticateUsage(ctx, known)
	w.OK(err)
	challenge, token := w.Begin("ann")
	newChallenge, newToken := w.Begin("eve")
	w.Fixture.Restore(w.Clock.Now())
	_, err = w.Authenticate(ctx, have.Access)
	w.Refused(err, people.OlderEpoch)
	_, err = w.Extend(ctx, have.Renewal, w.Google.Token(w.Proof("ann", "")))
	w.Refused(err, people.OlderEpoch)
	w.Refused(w.Confirm(who), people.OlderEpoch)
	w.Refused(w.Confirm(sender), people.OlderEpoch)
	for _, usage := range []string{known, unknown} {
		_, err = w.AuthenticateUsage(ctx, usage)
		w.Refused(err, people.OlderEpoch)
	}
	_, err = w.Exchange(ctx, challenge, token)
	w.Refused(err, people.OlderEpoch)
	_, err = w.Exchange(ctx, newChallenge, newToken)
	w.Refused(err, people.OlderEpoch)
	w.Clock.Add(time.Second)
	fresh := w.SignIn("ann")
	later, doneToo, err := w.Follow(ctx, w.Who(fresh))
	w.OK(err)
	defer doneToo()
	w.Clock.Add(time.Minute)
	if stream.Err() == nil || later.Err() != nil {
		t.Error("the answer from before goes on, or the one from after does not", stream.Err(), later.Err())
	}
	w.Clock.Add(time.Minute)
	_, err = w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
	w.OK(err)
	// The same copy once more, at the same time as the first.
	w.Fixture.Restore(w.Clock.Now().Add(-2 * time.Minute))
	_, err = w.Renew(ctx, fresh.Renewal)
	w.Refused(err, people.OlderEpoch)
}

type noEpoch struct{ people.Store }

type noEpochView struct{ people.View }

func (noEpochView) Installation() (people.Installation, error) { return people.Installation{}, nil }

func (s noEpoch) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	return s.Store.Read(ctx, func(ctx context.Context, v people.View) error { return fn(ctx, noEpochView{v}) })
}

func TestAStoreWithoutAnEpochLetsNobodyIn(t *testing.T) {
	w, _ := world(t)
	have := w.SignIn("ann")
	who := w.Who(have)
	w.Fixture.Store = noEpoch{w.Fixture.Store}
	w.Restart(w.Fixture)
	if _, err := w.Authenticate(ctx, have.Access); err == nil || people.ReasonOf(err) != "" {
		t.Error(err)
	}
	if err := w.Confirm(who); err == nil || people.ReasonOf(err) != "" {
		t.Error(err)
	}
}

func TestR4NobodyIsNobody(t *testing.T) {
	w, _ := world(t)
	w.Refused(w.Confirm(people.Subject{}), people.NotPresent)
	if _, _, err := w.Follow(ctx, people.Subject{}); people.ReasonOf(err) != people.NotPresent {
		t.Error(err)
	}
}

func TestR6AnotherProcessKnowsOfAnEnd(t *testing.T) {
	w, _ := world(t)
	have := w.SignIn("ann")
	who := w.Who(have)
	before := w.Service
	w.Restart(w.Fixture)
	w.OK(w.Remove(ctx, who.Person()))
	_, err := before.Authenticate(ctx, have.Access)
	w.Refused(err, people.NoToken)
}

func TestOpenAnswers(t *testing.T) {
	follow := func(w *peopletest.World, who people.Subject) context.Context {
		stream, done, err := w.Follow(ctx, who)
		w.OK(err)
		t.Cleanup(done)
		return stream
	}
	t.Run("one ends at the mark and not before", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		stream := follow(w, w.Who(have))
		w.Clock.Add(have.Mark.Sub(w.Clock.Now()) - time.Millisecond)
		if stream.Err() != nil {
			t.Error("it ended before the mark")
		}
		w.Clock.Add(time.Millisecond)
		if stream.Err() == nil {
			t.Error("it goes on at the mark")
		}
	})
	t.Run("one of a usage request ends with its token", func(t *testing.T) {
		w, _ := world(t)
		proof := w.Proof("ann", "")
		who, err := w.AuthenticateUsage(ctx, w.Google.Token(proof))
		w.OK(err)
		stream := follow(w, who)
		w.Clock.Add(proof.Expires.Add(people.Tolerance - time.Millisecond).Sub(w.Clock.Now()))
		if stream.Err() != nil {
			t.Error("it ended too early")
		}
		w.Clock.Add(time.Millisecond)
		if stream.Err() == nil {
			t.Error("it goes on")
		}
	})
	t.Run("a late end does not cut the answer of somebody who came back", func(t *testing.T) {
		for name, end := range map[string]func(*peopletest.World, string) error{
			"end access": func(w *peopletest.World, id string) error { return w.EndAccess(ctx, id) },
			"take back":  func(w *peopletest.World, id string) error { return errors.Join(w.Remove(ctx, id), w.TakeBack(ctx, id)) },
		} {
			w, _ := world(t)
			id := w.Who(w.SignIn("ann")).Person()
			paused := &afterCommit{Store: w.Fixture.Store}
			var later context.Context
			paused.do = func() {
				if name == "take back" && paused.writes < 2 {
					return
				}
				paused.do = nil
				w.Clock.Add(time.Second)
				later = follow(w, w.Who(w.SignIn("ann")))
			}
			on := w.Fixture
			on.Store = paused
			w.Restart(on)
			do := paused.do
			paused.do = nil
			old := follow(w, w.Who(w.SignIn("ann")))
			paused.do, paused.writes = do, 0
			w.OK(end(w, id))
			if later == nil || later.Err() != nil {
				t.Errorf("%s: the answer of the later sign-in was cut", name)
			}
			if old.Err() == nil {
				t.Errorf("%s: the answer from before goes on", name)
			}
		}
	})
	t.Run("an end by another process cuts one within a minute", func(t *testing.T) {
		w, _ := world(t)
		who := w.Who(w.SignIn("ann"))
		stream := follow(w, who)
		w.Restart(w.Fixture)
		w.OK(w.EndAccess(ctx, who.Person()))
		w.Clock.Add(time.Minute)
		if stream.Err() == nil {
			t.Error("it goes on")
		}
	})
}

// lastWrite is a store where the request is cancelled behind its first write. That write
// is taken back when the store is full.
type lastWrite struct {
	people.Store
	cancel context.CancelFunc
	full   bool
}

func (l *lastWrite) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	defer l.cancel()
	return l.Store.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		if err := fn(ctx, tx); err != nil || !l.full {
			return err
		}
		return people.ErrUnavailable
	})
}

// afterCommit calls do when a write is kept and before anybody hears of it.
type afterCommit struct {
	people.Store
	do     func()
	writes int
}

func (a *afterCommit) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return a.after(a.Store.Write(ctx, fn))
}

func (a *afterCommit) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return a.after(a.Store.Restrict(ctx, fn))
}

func (a *afterCommit) after(err error) error {
	if a.writes++; err == nil && a.do != nil {
		a.do()
	}
	return err
}

// Whatever becomes of the time of day, the time of a server goes on by what has elapsed.
func TestTheTimeOfAServerGoesOnEvenly(t *testing.T) {
	clock := new(peopletest.Clock)
	now := people.StartTime(clock)
	want := now.Now()
	for _, by := range []time.Duration{people.Tolerance, -2 * people.Tolerance, -people.Tolerance, 3 * people.Tolerance} {
		clock.Correct(by)
		clock.Add(time.Second)
		if want = want.Add(time.Second); !now.Now().Equal(want) {
			t.Errorf("after a correction by %v it is %v, want %v", by, now.Now(), want)
		}
	}
}

func TestAClockThatJumps(t *testing.T) {
	t.Run("a little: the time goes on", func(t *testing.T) {
		w, _ := world(t)
		challenge, token := w.Begin("ann")
		have, err := w.Exchange(ctx, challenge, token)
		w.OK(err)
		w.Clock.Add(5 * time.Minute)
		_, err = w.Authenticate(ctx, have.Access)
		w.Refused(err, people.Expired)
		w.Clock.Correct(-people.Tolerance)
		_, err = w.Authenticate(ctx, have.Access)
		w.Refused(err, people.Expired)
		_, err = w.Exchange(ctx, challenge, token)
		w.Refused(err, people.BadChallenge)
	})
	t.Run("a little: an end is still later than a challenge from before", func(t *testing.T) {
		w, _ := world(t)
		id := w.Who(w.SignIn("ann")).Person()
		w.Clock.Add(time.Minute)
		challenge, token := w.Begin("ann")
		w.Clock.Correct(-people.Tolerance)
		w.OK(w.EndAccess(ctx, id))
		_, err := w.Exchange(ctx, challenge, token)
		w.Refused(err, people.AccessEnded)
	})
	t.Run("by more than the tolerance: nothing counts until it has caught up", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		who := w.Who(have)
		challenge, token := w.Begin("ann")
		usage := w.Google.Token(w.Proof("ann", ""))
		stream, done, err := w.Follow(ctx, who)
		w.OK(err)
		defer done()
		w.Clock.Correct(-people.Tolerance - time.Millisecond)
		_, atChallenge := w.Service.Challenge()
		_, atExchange := w.Exchange(ctx, challenge, token)
		_, atRenew := w.Renew(ctx, have.Renewal)
		_, atExtend := w.Extend(ctx, have.Renewal, token)
		_, atRequest := w.Authenticate(ctx, have.Access)
		_, atUsage := w.AuthenticateUsage(ctx, usage)
		_, _, atFollow := w.Follow(ctx, who)
		for i, err := range []error{atChallenge, atExchange, atRenew, atExtend, atRequest, atUsage, atFollow, w.Confirm(who)} {
			if !errors.Is(err, people.ErrClock) || !errors.Is(err, people.ErrUnavailable) || people.ReasonOf(err) != "" {
				t.Errorf("%d: %v", i, err)
			}
		}
		w.Clock.Correct(time.Millisecond)
		w.Who(have) // It is back inside the tolerance.
		w.Clock.Correct(-time.Hour)
		if stream.Err() != nil {
			t.Error("nobody has looked yet")
		}
		w.Clock.Add(time.Minute)
		if stream.Err() == nil {
			t.Error("the open answer goes on with a wrong clock")
		}
	})
	t.Run("after quiet hours, and by many small steps", func(t *testing.T) {
		for name, jump := range map[string]func(*peopletest.Clock){
			"back":    func(c *peopletest.Clock) { c.Add(3 * time.Hour); c.Correct(-2 * time.Hour) },
			"forward": func(c *peopletest.Clock) { c.Add(3 * time.Hour); c.Correct(2 * time.Hour) },
			"small steps back": func(c *peopletest.Clock) {
				for range 3 {
					c.Add(time.Hour)
					c.Correct(-21 * time.Second)
				}
			},
			"small steps forward": func(c *peopletest.Clock) {
				for range 3 {
					c.Add(time.Hour)
					c.Correct(21 * time.Second)
				}
			},
		} {
			w, _ := world(t)
			have := w.SignIn("ann")
			jump(w.Clock)
			if _, err := w.Renew(ctx, have.Renewal); !errors.Is(err, people.ErrClock) {
				t.Errorf("%s: %v", name, err)
			}
		}
		for _, off := range []time.Duration{people.Tolerance, -people.Tolerance} {
			w, _ := world(t)
			have := w.SignIn("ann")
			w.Clock.Correct(off)
			w.Who(have)
			w.Clock.Correct(off / 60_000) // A millisecond more.
			if _, err := w.Authenticate(ctx, have.Access); !errors.Is(err, people.ErrClock) {
				t.Errorf("%v: %v", off, err)
			}
		}
	})
	t.Run("during the check of a token", func(t *testing.T) {
		for _, good := range []bool{true, false} {
			w, _ := world(t)
			token := "made up"
			if good {
				token = w.Google.Token(w.Proof("ann", ""))
			}
			w.Google.During(func() { w.Clock.Correct(-time.Hour) })
			if _, err := w.AuthenticateUsage(ctx, token); !errors.Is(err, people.ErrClock) || people.ReasonOf(err) != "" {
				t.Error(err)
			}
			// It is wrong now, and somebody corrects it during the next check.
			w.Google.During(func() { w.Clock.Correct(time.Hour) })
			if _, err := w.AuthenticateUsage(ctx, token); !errors.Is(err, people.ErrClock) || people.ReasonOf(err) != "" {
				t.Error(err)
			}
		}
	})
	t.Run("while the Cloud was off: tokens from a later time do not count", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		w.Clock.Correct(-people.Tolerance)
		w.Restart(w.Fixture)
		w.Who(have)
		w.Clock.Correct(-time.Millisecond)
		w.Restart(w.Fixture)
		_, err := w.Authenticate(ctx, have.Access)
		w.Refused(err, people.LaterClock)
		_, err = w.Renew(ctx, have.Renewal)
		w.Refused(err, people.LaterClock)
		w.SignIn("ann")
	})
}

func TestTheShownEmailIsOfTheNewestProof(t *testing.T) {
	w, store := world(t)
	shown := func(want string) {
		t.Helper()
		w.OK(store.Read(ctx, func(_ context.Context, v people.View) error {
			p, _, err := v.PersonBy(people.Identity{Issuer: peopletest.Issuer, Subject: "ann"})
			if p.Email != want {
				t.Errorf("the email is %q, want %q", p.Email, want)
			}
			return err
		}))
	}
	usage := func(email string) string {
		proof := w.Proof("ann", "")
		proof.Email = email
		return w.Google.Token(proof)
	}
	send := func(token string) {
		t.Helper()
		_, err := w.AuthenticateUsage(ctx, token)
		w.OK(err)
	}
	old := usage("old@example.org")
	w.Clock.Add(time.Minute)
	challenge := w.Challenge()
	proof := w.Proof("ann", w.Home.Nonce(challenge))
	proof.Email = "new@example.org"
	between := usage("between@example.org") // The same second.
	_, err := w.Exchange(ctx, challenge, w.Google.Token(proof))
	w.OK(err)
	for _, token := range []string{old, between} {
		send(token)
		shown("new@example.org")
	}
	w.Clock.Add(time.Minute)
	late := usage("late@example.org")
	w.Clock.Add(time.Minute)
	send(usage("new@example.org")) // The same email, and a newer word for it.
	send(late)
	shown("new@example.org")
	w.Clock.Add(time.Minute)
	send(usage("newest@example.org"))
	shown("newest@example.org")
	have := w.SignIn("ann")
	w.Clock.Add(time.Minute)
	_, err = w.Extend(ctx, have.Renewal, usage("extended@example.org"))
	w.OK(err)
	shown("extended@example.org")
}

type countWrites struct {
	people.Store
	n int
}

func (c *countWrites) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	c.n++
	return c.Store.Write(ctx, fn)
}

func TestSomebodyWhoIsRefusedWritesNothing(t *testing.T) {
	w, _ := world(t)
	who, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
	w.OK(err)
	w.OK(errors.Join(w.Remove(ctx, who.Person()), w.Purge(ctx, who.Person())))
	w.Clock.Add(5 * time.Minute)
	count := &countWrites{Store: w.Fixture.Store}
	w.Fixture.Store = count
	w.Restart(w.Fixture)
	_, err = w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
	w.Refused(err, people.PersonRemoved)
	if count.n != 0 {
		t.Errorf("%d writes", count.n)
	}
}

func TestChangedChangesEveryChallenge(t *testing.T) {
	for _, c := range []string{"Axyz", "Bxyz", "Cxyz"} {
		if got := changed(c); got == c || len(got) != len(c) || got[1:] != c[1:] {
			t.Errorf("%s became %s", c, got)
		}
	}
}

// changed gives another first letter.
func changed(challenge string) string {
	if challenge[0] == 'A' {
		return "B" + challenge[1:]
	}
	return "A" + challenge[1:]
}

func TestAMarkDoesNotWaitForTheStore(t *testing.T) {
	for name, before := range map[string]time.Duration{"the last question went well": 30 * time.Second, "a question hangs across the mark": 90 * time.Second} {
		t.Run(name, func(t *testing.T) {
			w, _ := world(t)
			have := w.SignIn("ann")
			who := w.Who(have)
			w.Clock.Add(have.Mark.Sub(w.Clock.Now()) - before)
			stream, done, err := w.Follow(ctx, who)
			w.OK(err)
			writing, free, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(over)
				w.OK(w.Fixture.Store.Write(ctx, func(context.Context, people.Tx) error { close(writing); <-free; return nil }))
			}()
			<-writing
			w.Clock.AddBusy(before - time.Millisecond)
			if stream.Err() != nil {
				t.Error("it ended before the mark")
			}
			w.Clock.AddBusy(time.Millisecond)
			select {
			case <-stream.Done():
			case <-time.After(10 * time.Second):
				t.Error("it goes on past the mark while somebody writes")
			}
			close(free)
			<-over
			done()
		})
	}
}

// While a machine sleeps its timers stand still.
func TestAMachineThatSlept(t *testing.T) {
	t.Run("no part of an answer goes out after the mark", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		who := w.Who(have)
		w.Clock.Add(have.Mark.Sub(w.Clock.Now()) - 30*time.Second)
		answer, err := w.Service.Follow(ctx, who)
		w.OK(err)
		defer answer.Close()
		w.OK(answer.May())
		w.Clock.Sleep(30*time.Second - time.Millisecond)
		w.OK(answer.May())
		w.Clock.Sleep(time.Millisecond)
		if answer.Context.Err() != nil {
			t.Fatal("a timer rang, so this tests nothing")
		}
		// Somebody writes, so whoever asks the store would wait here.
		writing, free, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(over)
			w.OK(w.Fixture.Store.Write(ctx, func(context.Context, people.Tx) error { close(writing); <-free; return nil }))
		}()
		<-writing
		said := make(chan error, 1)
		go func() { said <- answer.May() }()
		select {
		case err := <-said:
			w.Refused(err, people.Expired)
		case <-time.After(10 * time.Second):
			t.Error("it waits for the store")
		}
		if answer.Context.Err() == nil {
			t.Error("the answer stays open")
		}
		close(free)
		<-over
	})
	t.Run("the next question sees the time before the store", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		who := w.Who(have)
		w.Clock.Add(have.Mark.Sub(w.Clock.Now()) - 90*time.Second)
		answer, err := w.Service.Follow(ctx, who)
		w.OK(err)
		defer answer.Close()
		w.Clock.Sleep(90 * time.Second)
		writing, free, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(over)
			w.OK(w.Fixture.Store.Write(ctx, func(context.Context, people.Tx) error { close(writing); <-free; return nil }))
		}()
		<-writing
		// The timer of the mark is 90 seconds late, and this one comes first.
		go w.Clock.Add(time.Minute)
		select {
		case <-answer.Context.Done():
		case <-time.After(10 * time.Second):
			t.Error("the answer stays open while the store is busy")
		}
		close(free)
		<-over
	})
	t.Run("it needs no restart, and what is in time goes on", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		answer, err := w.Service.Follow(ctx, w.Who(have))
		w.OK(err)
		defer answer.Close()
		w.Clock.Sleep(3 * time.Hour)
		w.OK(answer.May())
		_, err = w.Authenticate(ctx, have.Access)
		w.Refused(err, people.Expired)
		have, err = w.Renew(ctx, have.Renewal)
		w.OK(err)
		w.OK(w.EndAccess(ctx, w.Who(have).Person()))
		w.Refused(answer.May(), people.AccessEnded)
		w.Clock.Add(time.Second)
		w.SignIn("ann")
	})
	t.Run("a clock that was set as well is noticed", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		answer, err := w.Service.Follow(ctx, w.Who(have))
		w.OK(err)
		defer answer.Close()
		w.Clock.Sleep(3 * time.Hour)
		w.Clock.Correct(-2 * time.Minute)
		if err := answer.May(); !errors.Is(err, people.ErrClock) || answer.Context.Err() == nil {
			t.Error(err)
		}
		_, err = w.Renew(ctx, have.Renewal)
		if !errors.Is(err, people.ErrClock) {
			t.Error(err)
		}
		w.Clock.Correct(2 * time.Minute)
		_, err = w.Renew(ctx, have.Renewal)
		w.OK(err)
	})
}

func TestWhatAnAnswerSaysAtItsEnd(t *testing.T) {
	w, _ := world(t)
	who := w.Who(w.SignIn("ann"))
	open := func(ctx context.Context) *people.Answer {
		answer, err := w.Service.Follow(ctx, who)
		w.OK(err)
		return answer
	}
	closed := open(ctx)
	closed.Close()
	if err := closed.May(); !errors.Is(err, context.Canceled) {
		t.Error("a part goes out after the close:", err)
	}
	theirs, leave := context.WithCancel(ctx)
	left := open(theirs)
	defer left.Close()
	leave()
	if err := left.May(); !errors.Is(err, context.Canceled) {
		t.Error("a part goes to somebody who left:", err)
	}
	// The end comes from another process, and the next question to the store finds it.
	asked := open(ctx)
	defer asked.Close()
	w.Restart(w.Fixture)
	w.OK(w.Remove(ctx, who.Person()))
	w.OK(asked.May())
	w.Clock.Add(time.Minute)
	w.Refused(asked.May(), people.PersonRemoved)
}

func TestADoneAnswerLeavesNoTimer(t *testing.T) {
	w, _ := world(t)
	who := w.Who(w.SignIn("ann"))
	_, done, err := w.Follow(ctx, who)
	w.OK(err)
	w.Clock.Add(10 * time.Minute)
	if w.Clock.Waiting() == 0 {
		t.Error("nobody watches the answer")
	}
	done()
	done()
	if n := w.Clock.Waiting(); n != 0 {
		t.Errorf("%d timers are left", n)
	}
	w.OK(w.EndAccess(ctx, who.Person()))
	if _, _, err := w.Follow(ctx, who); err == nil || w.Clock.Waiting() != 0 {
		t.Error("a refused one leaves a timer", err)
	}
}

type leastDelay struct {
	*peopletest.Clock
	least time.Duration
}

func (c *leastDelay) AfterFunc(d time.Duration, fn func()) func() {
	c.least = min(c.least, d)
	return c.Clock.AfterFunc(d, fn)
}

func TestATimerWaitsAtLeastAMillisecond(t *testing.T) {
	w, _ := world(t)
	clock := &leastDelay{Clock: w.Clock, least: time.Hour}
	o := w.Options()
	o.Time = people.StartTime(clock)
	s, err := people.New(o)
	w.OK(err)
	proof := w.Proof("ann", "")
	proof.Expires = w.Clock.Now().Add(-people.Tolerance + 10*time.Microsecond)
	who, err := s.AuthenticateUsage(ctx, w.Google.Token(proof))
	w.OK(err)
	answer, err := s.Follow(ctx, who)
	w.OK(err)
	answer.Close()
	if clock.least != time.Millisecond {
		t.Errorf("a timer of %v", clock.least)
	}
}

func TestAnEndWorksWithAnyClock(t *testing.T) {
	const year = 365 * 24 * time.Hour
	for name, off := range map[string]time.Duration{"set back": -2 * time.Minute, "a year ahead": year, "a year back": -year} {
		for what, c := range map[string]struct {
			end     func(*peopletest.World, string) error
			removed bool
		}{
			"end access": {func(w *peopletest.World, id string) error { return w.EndAccess(ctx, id) }, false},
			"remove":     {func(w *peopletest.World, id string) error { return w.Remove(ctx, id) }, true},
			"purge":      {func(w *peopletest.World, id string) error { return errors.Join(w.Remove(ctx, id), w.Purge(ctx, id)) }, true},
		} {
			for again, restart := range map[string]bool{"the same process": false, "after a restart": true} {
				t.Run(name+", "+what+", "+again, func(t *testing.T) {
					w, store := world(t)
					have := w.SignIn("ann")
					who := w.Who(have)
					usage := w.Google.Token(w.Proof("ann", ""))
					challenge, token := w.Begin("ann")
					stream, done, err := w.Follow(ctx, who)
					w.OK(err)
					defer done()
					w.Clock.Add(5 * time.Second)
					w.Clock.Correct(off)
					w.OK(c.end(w, who.Person()))
					if stream.Err() == nil {
						t.Error("the open answer goes on")
					}
					if err := w.TakeBack(ctx, who.Person()); c.removed && !errors.Is(err, people.ErrClock) {
						t.Errorf("somebody comes in with a wrong clock: %v", err)
					}
					w.OK(store.Read(ctx, func(_ context.Context, v people.View) error {
						p, _, err := v.Person(who.Person())
						if !p.Undated || p.Ended.After(w.Clock.Now().Add(-off)) {
							t.Errorf("a time that nobody trusts was kept: %+v", p)
						}
						return err
					}))
					w.Clock.Add(5 * time.Second)
					w.Clock.Correct(-off)
					if restart {
						w.Restart(w.Fixture)
						challenge, token = w.Begin("ann")
					}
					_, err = w.Authenticate(ctx, have.Access)
					w.Refused(err, people.NoToken)
					_, err = w.Renew(ctx, have.Renewal)
					w.Refused(err, people.NoToken)
					first, second := people.EndUndated, people.AccessEnded
					if c.removed {
						first, second = people.PersonRemoved, people.PersonRemoved
					}
					_, err = w.AuthenticateUsage(ctx, usage)
					w.Refused(err, first)
					_, err = w.AuthenticateUsage(ctx, usage)
					w.Refused(err, second)
					_, err = w.Exchange(ctx, challenge, token)
					w.Refused(err, second)
					w.Clock.Add(time.Second)
					if c.removed {
						w.OK(w.TakeBack(ctx, who.Person()))
						_, err = w.AuthenticateUsage(ctx, usage)
						w.Refused(err, people.AccessEnded)
						w.Clock.Add(time.Second)
					}
					w.SignIn("ann") // Nobody is locked out for a year.
				})
			}
		}
	}
	t.Run("a sign-in gives the end its time as well", func(t *testing.T) {
		w, _ := world(t)
		id := w.Who(w.SignIn("ann")).Person()
		w.Clock.Correct(time.Hour)
		w.OK(w.EndAccess(ctx, id))
		w.Clock.Correct(-time.Hour)
		challenge, token := w.Begin("ann")
		_, err := w.Exchange(ctx, challenge, token)
		w.Refused(err, people.EndUndated)
		_, err = w.Exchange(ctx, challenge, token)
		w.Refused(err, people.AccessEnded)
		w.Clock.Add(time.Second)
		w.SignIn("ann")
	})
	t.Run("a later end with a right clock is dated", func(t *testing.T) {
		w, _ := world(t)
		id := w.Who(w.SignIn("ann")).Person()
		w.Clock.Correct(time.Hour)
		w.OK(w.EndAccess(ctx, id))
		w.Clock.Correct(-time.Hour)
		w.OK(w.EndAccess(ctx, id))
		w.Clock.Add(time.Second)
		w.SignIn("ann")
	})
	t.Run("a clock that was wrong from the start: taking back helps", func(t *testing.T) {
		w, _ := world(t)
		w.Clock.Correct(year)
		w.Restart(w.Fixture)
		id := w.Who(w.SignIn("ann")).Person()
		w.OK(w.Remove(ctx, id))
		w.Clock.Correct(-year)
		w.Restart(w.Fixture)
		w.OK(w.TakeBack(ctx, id))
		w.Clock.Add(time.Second)
		w.SignIn("ann")
	})
}

func TestAUsedChallengeIsKeptAsLongAsItsProof(t *testing.T) {
	w, store := world(t)
	have := w.SignIn("ann")
	ends := w.Clock.Now().Truncate(time.Second).Add(time.Hour + people.Tolerance)
	for _, c := range []struct {
		at   time.Time
		want int
	}{{ends.Add(-time.Millisecond), 1}, {ends, 0}} {
		w.Clock.Add(c.at.Sub(w.Clock.Now()))
		var err error
		have, err = w.Renew(ctx, have.Renewal)
		w.OK(err)
		if _, _, spent := store.Size(); spent != c.want {
			t.Errorf("%d challenges at %v, want %d", spent, c.at, c.want)
		}
	}
}

func TestTheStoreStaysSmall(t *testing.T) {
	w, store := world(t)
	have := w.SignIn("ann")
	var err error
	for range 24 * 60 / 4 * 3 {
		w.Clock.Add(4 * time.Minute)
		if have.Mark.Sub(w.Clock.Now()) < 12*time.Hour {
			have, err = w.Extend(ctx, have.Renewal, w.Google.Token(w.Proof("ann", "")))
		} else {
			have, err = w.Renew(ctx, have.Renewal)
		}
		w.OK(err)
		w.Challenge() // One that nobody uses.
	}
	families, credentials, spent := store.Size()
	if families != 1 || spent != 0 || credentials > 24*60/4+5 {
		t.Errorf("%d families, %d tokens, %d challenges", families, credentials, spent)
	}
	w.Clock.Add(25 * time.Hour)
	w.SignIn("bob")
	if families, credentials, spent = store.Size(); families != 1 || credentials != 2 || spent != 1 {
		t.Errorf("%d families, %d tokens, %d challenges", families, credentials, spent)
	}
}

func TestNoTokenIsStoredOrPrinted(t *testing.T) {
	w, store := world(t)
	var seen strings.Builder
	look := func() {
		w.OK(store.Read(ctx, func(_ context.Context, v people.View) error {
			fmt.Fprintf(&seen, "%+v", v)
			return nil
		}))
	}
	have := w.SignIn("ann")
	look()
	next, err := w.Renew(ctx, have.Renewal)
	w.OK(err)
	look() // Both pairs are of a family that lives.
	_, again := w.Renew(ctx, have.Renewal)
	_, bad := w.Exchange(ctx, "a-challenge", "a-token")
	all := fmt.Sprintf("%+v %#v %v %s %+v %v %v", have, have, []people.Tokens{next}, &next, w.Google, again, bad)
	inJSON, err := json.Marshal(map[string]any{"one": have, "more": []*people.Tokens{&next}})
	w.OK(err)
	var log strings.Builder
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "one", have, "more", &next)
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "one", have, "more", &next)
	all += string(inJSON) + log.String()
	live := w.SignIn("bob")
	w.OK(store.Read(ctx, func(_ context.Context, v people.View) error {
		fmt.Fprintf(&seen, "%+v", v)
		if _, ok, _ := v.Credential(sha256.Sum256([]byte(live.Renewal))); !ok {
			t.Error("the store does not have the SHA-256 of the token")
		}
		return nil
	}))
	for _, secret := range []string{have.Access, have.Renewal, next.Access, next.Renewal, live.Access, live.Renewal} {
		if strings.Contains(all+seen.String(), secret) {
			t.Error("a token can be read")
		}
	}
	if again.Error() != bad.Error() {
		t.Errorf("a stranger learns the reason: %v, %v", again, bad)
	}
}

func TestNewWantsEverything(t *testing.T) {
	w, _ := world(t)
	for i := range 8 {
		o := w.Options()
		switch i {
		case 0:
			o.Address = origin.Address{}
		case 1:
			o.SignIn = nil
		case 2:
			o.Usage = nil
		case 3:
			o.Store = nil
		case 4:
			o.Admins = nil
		case 5:
			o.Waiting = nil
		case 6:
			o.Time = people.Time{}
		case 7:
			o.Rights = nil
		}
		if _, err := people.New(o); err == nil {
			t.Errorf("option %d is missing and nobody says so", i)
		}
	}
}
