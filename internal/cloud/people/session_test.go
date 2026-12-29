package people_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

func TestSignOut(t *testing.T) {
	for name, token := range map[string]func(*peopletest.World, people.Tokens) string{
		"with the access token":  func(_ *peopletest.World, have people.Tokens) string { return have.Access },
		"with the renewal token": func(_ *peopletest.World, have people.Tokens) string { return have.Renewal },
		"with a renewal token that was used": func(w *peopletest.World, have people.Tokens) string {
			_, err := w.Renew(ctx, have.Renewal) // The answer was lost.
			w.OK(err)
			return have.Renewal
		},
		"while the clock is wrong": func(w *peopletest.World, have people.Tokens) string {
			w.Clock.Correct(-time.Hour)
			return have.Renewal
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, store := world(t)
			have, elsewhere := w.SignIn("ann"), w.SignIn("ann")
			who := w.Who(have)
			stream, done, err := w.Follow(ctx, who)
			w.OK(err)
			defer done()
			other, doneToo, err := w.Follow(ctx, w.Who(elsewhere))
			w.OK(err)
			defer doneToo()
			text := token(w, have)
			for range 3 {
				w.OK(w.SignOut(ctx, text))
			}
			if stream.Err() == nil || other.Err() != nil {
				t.Error("the open answers", stream.Err(), other.Err())
			}
			if families, credentials, _ := store.Size(); families != 1 || credentials != 2 {
				t.Errorf("%d families and %d tokens are left", families, credentials)
			}
			if name == "while the clock is wrong" {
				w.Clock.Correct(time.Hour)
			}
			_, err = w.Authenticate(ctx, have.Access)
			w.Refused(err, people.NoToken)
			_, err = w.Renew(ctx, have.Renewal)
			w.Refused(err, people.NoToken)
			w.Refused(w.Confirm(who), people.NoToken)
			_, err = w.Renew(ctx, elsewhere.Renewal)
			w.OK(err)
			w.SignIn("ann")
		})
	}
	t.Run("a stranger learns nothing and writes nothing", func(t *testing.T) {
		w, _ := world(t)
		have := w.SignIn("ann")
		count := &countWrites{Store: w.Fixture.Store}
		w.Fixture.Store = count
		w.Restart(w.Fixture)
		for _, text := range []string{"", "x", have.Access + "x", w.Google.Token(w.Proof("ann", "")), "hcloud_access_" + strings.Repeat("A", 43)} {
			if err := w.SignOut(ctx, text); err != nil {
				t.Error(err)
			}
		}
		if count.n != 0 {
			t.Errorf("%d writes", count.n)
		}
		w.Who(have)
	})
}

// leftovers is a store that gives the row of before with its "not found".
type leftovers struct {
	people.Store
	row people.Credential
}

type leftoversView struct {
	people.View
	row people.Credential
}

func (v leftoversView) Credential(d people.Digest) (people.Credential, bool, error) {
	c, ok, err := v.View.Credential(d)
	if !ok {
		c = v.row
	}
	return c, ok, err
}

func (s leftovers) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	return s.Store.Read(ctx, func(ctx context.Context, v people.View) error { return fn(ctx, leftoversView{v, s.row}) })
}

func TestASignOutWithAnUnknownTokenEndsNobody(t *testing.T) {
	w, store := world(t)
	have := w.SignIn("ann")
	var row people.Credential
	w.OK(store.Read(ctx, func(_ context.Context, v people.View) (err error) {
		row, _, err = v.Credential(sha256.Sum256([]byte(have.Access)))
		return err
	}))
	w.Fixture.Store = leftovers{w.Fixture.Store, row}
	w.Restart(w.Fixture)
	w.OK(w.SignOut(ctx, "unknown"))
	w.Who(have)
}

func TestTheComputer(t *testing.T) {
	exchange := func(w *peopletest.World, computer string) (people.Tokens, error) {
		challenge, token := w.Begin("ann")
		return w.Service.Exchange(ctx, challenge, token, computer)
	}
	t.Run("it stays with the sign-in", func(t *testing.T) {
		w, _ := world(t)
		one, two := strings.Repeat("a", 22), strings.Repeat("Z9-_", 16)
		first, err := exchange(w, one)
		w.OK(err)
		second, err := exchange(w, two)
		w.OK(err)
		if a, b := w.Who(first), w.Who(second); a.Computer() != one || b.Computer() != two || a.Person() != b.Person() {
			t.Error(a.Computer(), b.Computer())
		}
		first, err = w.Renew(ctx, first.Renewal)
		w.OK(err)
		w.Clock.Add(time.Minute)
		first, err = w.Extend(ctx, first.Renewal, w.Google.Token(w.Proof("ann", "")))
		w.OK(err)
		who := w.Who(first)
		if who.Computer() != one {
			t.Errorf("a renewal changed it: %q", who.Computer())
		}
		if text := fmt.Sprintf("%v %+v %#v %s", who, who, who, []people.Subject{who}); strings.Contains(text, one) {
			t.Error("it is printed:", text)
		}
		sender, err := w.AuthenticateUsage(ctx, w.Google.Token(w.Proof("ann", "")))
		w.OK(err)
		if sender.Computer() != "" {
			t.Errorf("a token of the provider names a computer: %q", sender.Computer())
		}
	})
	t.Run("its form", func(t *testing.T) {
		w, _ := world(t)
		challenge, token := w.Begin("ann")
		for _, bad := range []string{"", strings.Repeat("a", 21), strings.Repeat("a", 65), "ann@example.org-0123456789", "Ann's computer in the office", strings.Repeat("a", 22) + "\n", strings.Repeat("\u00e9", 22), strings.Repeat("a", 22) + "/x"} {
			got, err := w.Service.Exchange(ctx, challenge, token, bad)
			if !errors.Is(err, people.ErrComputer) || people.ReasonOf(err) != "" || got != (people.Tokens{}) || bad != "" && strings.Contains(err.Error(), bad) {
				t.Errorf("%q: %v", bad, err)
			}
		}
		_, err := w.Exchange(ctx, challenge, token) // The challenge was not used up.
		w.OK(err)
	})
}

// A caller has to tell the two apart, and gets no more than that.
func TestARefusalIsOfTheProofOrOfTheSignIn(t *testing.T) {
	w, _ := world(t)
	have, gone, removed := w.SignIn("ann"), w.SignIn("ann"), w.SignIn("bob")
	w.OK(w.SignOut(ctx, gone.Access))
	bob := w.Who(removed)
	w.OK(w.Remove(ctx, bob.Person()))
	w.Clock.Add(time.Minute)
	token := func(change func(*people.Proof)) string {
		proof := w.Proof("ann", "")
		change(&proof)
		return w.Google.Token(proof)
	}
	good := token(func(*people.Proof) {})
	extend := func(renewal, token string) error { _, err := w.Extend(ctx, renewal, token); return err }
	exchange := func(challenge, token string) error { _, err := w.Exchange(ctx, challenge, token); return err }
	usage := func(token string) error { _, err := w.AuthenticateUsage(ctx, token); return err }
	challenge, bobsToken := w.Begin("bob")
	_, atRequest := w.Authenticate(ctx, "x")
	_, atRenew := w.Renew(ctx, gone.Renewal)
	_, _, atFollow := w.Follow(ctx, bob)
	for name, c := range map[string]struct {
		err  error
		want error
	}{
		"extend: no token of the provider": {extend(have.Renewal, "x"), people.ErrProofRefused},
		"extend: another person":           {extend(have.Renewal, token(func(p *people.Proof) { p.Subject = "eve" })), people.ErrProofRefused},
		"extend: too old":                  {extend(have.Renewal, token(func(p *people.Proof) { p.Issued = p.Issued.Add(-time.Hour) })), people.ErrProofRefused},
		"extend: another nonce":            {extend(have.Renewal, token(func(p *people.Proof) { p.Nonce = "x" })), people.ErrProofRefused},
		"extend: signed out":               {extend(gone.Renewal, good), people.ErrNotSignedIn},
		"extend: an access token":          {extend(have.Access, good), people.ErrNotSignedIn},
		"exchange: no challenge":           {exchange("x", good), people.ErrProofRefused},
		"exchange: no nonce":               {exchange(w.Challenge(), good), people.ErrProofRefused},
		"exchange: removed":                {exchange(challenge, bobsToken), people.ErrProofRefused},
		"usage: no token":                  {usage("x"), people.ErrProofRefused},
		"usage: removed":                   {usage(token(func(p *people.Proof) { p.Subject = "bob" })), people.ErrProofRefused},
		"request: unknown":                 {atRequest, people.ErrNotSignedIn},
		"renew: signed out":                {atRenew, people.ErrNotSignedIn},
		"open answer: removed":             {atFollow, people.ErrNotSignedIn},
		"in a transaction: removed":        {w.Confirm(bob), people.ErrNotSignedIn},
	} {
		other := people.ErrProofRefused
		if c.want == other {
			other = people.ErrNotSignedIn
		}
		if !errors.Is(c.err, c.want) || errors.Is(c.err, other) || errors.Is(c.err, people.ErrUnavailable) || c.err.Error() != "sign in again" {
			t.Errorf("%s: %v", name, c.err)
		}
	}
	// The renewal token is as good as before all of that.
	w.OK(extend(have.Renewal, good))
	w.Google.Down(true)
	for name, err := range map[string]error{"extend": extend(have.Renewal, good), "exchange": exchange(w.Challenge(), good), "usage": usage(good)} {
		if !errors.Is(err, people.ErrUnavailable) || errors.Is(err, people.ErrProofRefused) || errors.Is(err, people.ErrNotSignedIn) {
			t.Errorf("%s: an outage is no refusal: %v", name, err)
		}
	}
}

// Whoever is out hears that, also when they lost a right before or after.
func TestALostRightEndsAnswersAndNoSignIn(t *testing.T) {
	w, _ := world(t)
	who := w.Who(w.SignIn("ann"))
	follow := func() *people.Answer {
		t.Helper()
		a, err := w.Service.Follow(ctx, who)
		w.OK(err)
		t.Cleanup(a.Close)
		return a
	}
	one, two := follow(), follow()
	w.Lose(people.Loss{People: []string{"somebody"}})
	w.OK(one.May())
	w.Lose(people.Loss{People: []string{who.Person()}})
	for _, a := range []*people.Answer{one, two} {
		if err := a.May(); !errors.Is(err, people.ErrRightsLost) || !errors.Is(err, people.ErrUnavailable) || errors.Is(err, people.ErrNotSignedIn) || a.Context.Err() == nil {
			t.Error(err)
		}
	}
	w.OK(w.Confirm(who))
	all := follow()
	w.Lose(people.Loss{Everyone: true})
	if err := all.May(); !errors.Is(err, people.ErrRightsLost) {
		t.Error("everyone lost something:", err)
	}
	next := follow()
	w.OK(next.May())
	w.OK(w.EndAccess(ctx, who.Person()))
	w.Lose(people.Loss{Everyone: true})
	for _, a := range []*people.Answer{one, next} {
		if err := a.May(); !errors.Is(err, people.ErrNotSignedIn) {
			t.Error(err)
		}
	}
}
