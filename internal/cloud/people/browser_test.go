package people_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

func (b *tab) finish() (people.BrowserSession, error) {
	return b.w.FinishBrowser(ctx, b.Secret, b.Back)
}

// tab is a sign-in that is under way in a browser.
type tab struct {
	*peopletest.Visit
	w *peopletest.World
}

func begin(w *peopletest.World, subject string) *tab { return &tab{w.Visit(subject), w} }

func whoInBrowser(w *peopletest.World, s people.BrowserSession) people.Subject {
	w.T.Helper()
	who, err := w.AuthenticateBrowser(ctx, s.Secret)
	w.OK(err)
	return who
}

func TestABrowserSessionLastsEightHours(t *testing.T) {
	w, store := world(t)
	now := w.Clock.Now().Truncate(time.Millisecond)
	got, err := begin(w, "ann").finish()
	w.OK(err)
	if !got.Ends.Equal(now.Add(8*time.Hour)) || !strings.HasPrefix(got.Secret, "hcloud_browser_") {
		t.Errorf("it ends at %v", got.Ends)
	}
	who := whoInBrowser(w, got)
	if who.Person() == "" || who.OnlyAddsUsage() || len(who.Computer()) < 22 {
		t.Errorf("%q on %q", who.Person(), who.Computer())
	}
	if families, credentials, spent := store.Size(); families != 1 || credentials != 1 || spent != 1 {
		t.Error("stored", families, credentials, spent)
	}
	stream, done, err := w.Follow(ctx, who)
	w.OK(err)
	defer done()
	w.Clock.Add(8*time.Hour - time.Millisecond)
	whoInBrowser(w, got)
	if stream.Err() != nil {
		t.Error("the open answer ended too early")
	}
	w.Clock.Add(time.Millisecond)
	if _, err = w.AuthenticateBrowser(ctx, got.Secret); people.ReasonOf(err) == "" {
		t.Error("it counts after eight hours", err)
	}
	if stream.Err() == nil {
		t.Error("the open answer goes on after eight hours")
	}
}

// A provider can give a token that it made hours ago. The 24 hours count from there.
func TestABrowserSessionNeverPassesTheMark(t *testing.T) {
	w, _ := world(t)
	b := begin(w, "ann")
	b.Proof.Issued = b.Proof.Issued.Add(-20 * time.Hour)
	got, err := b.finish()
	w.OK(err)
	if want := b.Proof.Issued.Add(24 * time.Hour); !got.Ends.Equal(want) {
		t.Errorf("it ends at %v, want %v", got.Ends, want)
	}
	w.Clock.Add(got.Ends.Sub(w.Clock.Now()))
	_, err = w.AuthenticateBrowser(ctx, got.Secret)
	w.Refused(err, people.PastMark)

	b = begin(w, "ann")
	b.Proof.Issued = b.Proof.Issued.Add(-24 * time.Hour)
	_, err = b.finish()
	w.Refused(err, people.PastMark)
}

func TestWhatTheBrowserBringsBackHasToBeItsOwn(t *testing.T) {
	for name, x := range map[string]struct {
		change func(*peopletest.World, *tab)
		want   people.Reason
		asked  bool // Whether the provider is asked for the token.
	}{
		"no attempt":                       {func(_ *peopletest.World, b *tab) { b.Secret = "" }, people.BadChallenge, false},
		"an attempt that somebody made up": {func(_ *peopletest.World, b *tab) { b.Secret = strings.Repeat("A", len(b.Secret)) }, people.BadChallenge, false},
		"a challenge of a terminal":        {func(w *peopletest.World, b *tab) { b.Secret = w.Challenge() }, people.BadChallenge, false},
		"no state":                         {func(_ *peopletest.World, b *tab) { b.Back.State = "" }, people.BadState, false},
		"another state":                    {func(_ *peopletest.World, b *tab) { b.Back.State += "x" }, people.BadState, false},
		"begun in another browser":         {func(w *peopletest.World, b *tab) { b.Secret = begin(w, "eve").Secret }, people.BadState, false},
		"the state of another attempt":     {func(w *peopletest.World, b *tab) { b.Back.State = begin(w, "eve").Back.State }, people.BadState, false},
		"after five minutes":               {func(w *peopletest.World, b *tab) { w.Clock.Add(5 * time.Minute) }, people.BadChallenge, false},
		"after a restart":                  {func(w *peopletest.World, b *tab) { w.Restart(w.Fixture) }, people.BadChallenge, false},
		"a code of another attempt":        {func(w *peopletest.World, b *tab) { b.Back.Code = begin(w, "eve").Back.Code }, people.BadProof, true},
		"no code":                          {func(_ *peopletest.World, b *tab) { b.Back.Code = "" }, people.BadProof, true},
		"another issuer":                   {func(_ *peopletest.World, b *tab) { b.Back.Issuer = "https://evil.example" }, people.BadProof, true},
		"no nonce":                         {func(_ *peopletest.World, b *tab) { b.Proof.Nonce = "" }, people.BadNonce, true},
		"another nonce":                    {func(w *peopletest.World, b *tab) { b.Proof.Nonce = w.Home.Nonce(w.Challenge()) }, people.BadNonce, true},
	} {
		t.Run(name, func(t *testing.T) {
			w, store := world(t)
			b := begin(w, "ann")
			x.change(w, b)
			got, err := b.finish()
			w.Refused(err, x.want)
			if !errors.Is(err, people.ErrProofRefused) || got != (people.BrowserSession{}) {
				t.Error(got, err)
			}
			if families, credentials, spent := store.Size(); families+credentials+spent != 0 {
				t.Error("stored", families, credentials, spent)
			}
			w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error {
				if _, known, err := v.PersonBy(people.Identity{Issuer: peopletest.Issuer, Subject: "ann"}); known || err != nil {
					t.Error("the person is known", err)
				}
				return nil
			}))
			if asked := w.Site.Asked() > 0; asked != x.asked {
				t.Errorf("the provider was asked: %v", asked)
			}
		})
	}
}

func TestAnAttemptMakesOneSession(t *testing.T) {
	w, store := world(t)
	b := begin(w, "ann")
	_, err := b.finish()
	w.OK(err)
	_, err = b.finish()
	w.Refused(err, people.BadChallenge)

	b = begin(w, "ann")
	var all sync.WaitGroup
	var made, refused, other int
	var mu sync.Mutex
	for range 8 {
		all.Go(func() {
			_, err := b.finish()
			mu.Lock()
			defer mu.Unlock()
			switch people.ReasonOf(err) {
			case people.BadChallenge:
				refused++
			case "":
				if err == nil {
					made++
					break
				}
				fallthrough
			default:
				other++
			}
		})
	}
	all.Wait()
	if families, _, _ := store.Size(); made != 1 || refused != 7 || other != 0 || families != 2 {
		t.Errorf("%d made, %d refused, %d else, %d families", made, refused, other, families)
	}
}

// listener keeps what an attempt sends to the provider.
type listener struct {
	*peopletest.Site
	heard []people.Question
}

func (l *listener) Address(q people.Question) string {
	l.heard = append(l.heard, q)
	return l.Site.Address(q)
}

// Whoever sees the address in a browser must not learn the verifier or the secret from it.
func TestWhatAnAttemptSaysGivesNothingElseAway(t *testing.T) {
	w, _ := world(t)
	o, l := w.Options(), &listener{Site: w.Site}
	o.Browser = l
	s, err := people.New(o)
	w.OK(err)
	seen := map[string]bool{}
	for range 3 {
		begun, err := s.BeginBrowser()
		w.OK(err)
		q := l.heard[len(l.heard)-1]
		for _, text := range []string{begun.Secret, q.State, q.Nonce, q.Verifier} {
			if len(text) < 43 || len(text) > 128 || seen[text] {
				t.Errorf("%q is short, long or there twice", text)
			}
			seen[text] = true
		}
	}
}

// The check at the provider can take its time.
func TestAnAttemptEndsWhileTheProviderIsAsked(t *testing.T) {
	w, _ := world(t)
	b := begin(w, "ann")
	w.Site.During(func() { w.Clock.Add(5 * time.Minute) })
	_, err := b.finish()
	w.Refused(err, people.BadChallenge)
}

func TestABrowserSessionIsNothingElse(t *testing.T) {
	w, _ := world(t)
	got, err := begin(w, "ann").finish()
	w.OK(err)
	terminal := w.SignIn("ann")
	_, err = w.Authenticate(ctx, got.Secret)
	w.Refused(err, people.WrongKind)
	_, err = w.Renew(ctx, got.Secret)
	w.Refused(err, people.WrongKind)
	_, err = w.Extend(ctx, got.Secret, w.Google.Token(w.Proof("ann", "")))
	w.Refused(err, people.WrongKind)
	whoInBrowser(w, got) // Nothing of this ended it.
	for _, token := range []string{terminal.Access, terminal.Renewal} {
		_, err = w.AuthenticateBrowser(ctx, token)
		w.Refused(err, people.WrongKind)
	}
	for _, token := range []string{"", "x", got.Secret + "x"} {
		_, err = w.AuthenticateBrowser(ctx, token)
		w.Refused(err, people.NoToken)
	}
	// The terminal takes no proof that was made for the browser's client, and the other way round.
	challenge := w.Challenge()
	_, err = w.Exchange(ctx, challenge, w.Site.Token(w.Proof("ann", w.Home.Nonce(challenge))))
	w.Refused(err, people.BadProof)
}

func TestTheSessionSaysThatItIsInABrowser(t *testing.T) {
	w, _ := world(t)
	got, err := begin(w, "ann").finish()
	w.OK(err)
	session := func(who people.Subject) (out people.Session) {
		w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) (err error) { out, err = w.Session(v, who); return err }))
		return out
	}
	if s := session(whoInBrowser(w, got)); s.Kind != people.Browser || !s.Ends.Equal(got.Ends) {
		t.Errorf("%+v", s)
	}
	if s := session(w.Who(w.SignIn("ann"))); s.Kind != people.Access {
		t.Errorf("%+v", s)
	}
}

func TestEveryEndEndsABrowserSession(t *testing.T) {
	for name, x := range map[string]struct {
		end  func(*peopletest.World, people.BrowserSession, people.Subject) error
		cut  bool // The open answer ends at once, and not only at the next question.
		want people.Reason
	}{
		"sign-out": {func(w *peopletest.World, s people.BrowserSession, _ people.Subject) error {
			return w.SignOut(ctx, s.Secret)
		}, true, people.NoToken},
		"end of the access": {func(w *peopletest.World, _ people.BrowserSession, who people.Subject) error {
			return w.EndAccess(ctx, who.Person())
		}, true, people.NoToken},
		"removal": {func(w *peopletest.World, _ people.BrowserSession, who people.Subject) error {
			return w.Remove(ctx, who.Person())
		}, true, people.NoToken},
		"restore": {func(w *peopletest.World, _ people.BrowserSession, _ people.Subject) error {
			w.Fixture.Restore(w.Clock.Now())
			return nil
		}, false, people.OlderEpoch},
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := world(t)
			got, err := begin(w, "ann").finish()
			w.OK(err)
			late := begin(w, "ann") // Begun before the end, and finished after it.
			who := whoInBrowser(w, got)
			stream, done, err := w.Follow(ctx, who)
			w.OK(err)
			defer done()
			w.Clock.Add(time.Second)
			w.OK(x.end(w, got, who))
			if (stream.Err() != nil) != x.cut {
				t.Error("the open answer", stream.Err())
			}
			w.Clock.Add(time.Minute)
			if stream.Err() == nil {
				t.Error("the open answer goes on")
			}
			_, err = w.AuthenticateBrowser(ctx, got.Secret)
			w.Refused(err, x.want)
			if name != "sign-out" {
				if _, err := late.finish(); people.ReasonOf(err) == "" {
					t.Error("an attempt from before the end counts", err)
				}
			}
		})
	}
	t.Run("a lost right", func(t *testing.T) {
		w, _ := world(t)
		got, err := begin(w, "ann").finish()
		w.OK(err)
		who := whoInBrowser(w, got)
		stream, done, err := w.Follow(ctx, who)
		w.OK(err)
		defer done()
		w.Lose(people.Loss{People: []string{who.Person()}})
		if !errors.Is(context.Cause(stream), people.ErrRightsLost) {
			t.Error("the open answer", context.Cause(stream))
		}
		whoInBrowser(w, got)
	})
}

func TestWithoutABrowserClientThereIsNoSignInInABrowser(t *testing.T) {
	w, _ := world(t)
	b := begin(w, "ann")
	o := w.Options()
	o.Browser = nil
	s, err := people.New(o)
	w.OK(err)
	if _, err := s.BeginBrowser(); err == nil {
		t.Error("a sign-in begins")
	}
	if _, err := s.FinishBrowser(ctx, b.Secret, b.Back); err == nil {
		t.Error("a sign-in finishes")
	}
}

// Only HTTPS keeps the cookie of a browser safe. A try on one computer has one name.
func TestTheAddressForABrowser(t *testing.T) {
	w := peopletest.NewWorld(t, peopletest.OnMemory(memory.New()))
	for raw, good := range map[string]bool{
		"https://cloud.example.org": true, "https://cloud.example.org:8443": true, "http://127.0.0.1": true, "http://127.0.0.1:7881": true,
		"http://localhost:7881": false, "http://[::1]:7881": false, "http://127.0.0.2:7881": false, "http://127.0.0.11": false,
	} {
		o := w.Options()
		var err error
		o.Address, err = origin.Parse(raw)
		w.OK(err)
		if _, err = people.New(o); (err == nil) != good || !good && !errors.Is(err, people.ErrBrowserAddress) {
			t.Errorf("%s: %v", raw, err)
		}
		o.Browser = nil
		if _, err = people.New(o); err != nil {
			t.Errorf("%s without a browser: %v", raw, err)
		}
	}
}

func TestTheSecretOfABrowserIsNotPrinted(t *testing.T) {
	w, _ := world(t)
	b := begin(w, "ann")
	got, err := b.finish()
	w.OK(err)
	var log strings.Builder
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "session", got, "back", b.Back, "visit", b.Begun)
	text := fmt.Sprintf("%v %+v %#v %s %v %+v %#v %v %#v", got, got, got, log.String(), b.Back, b.Back, b.Back, b.Begun, b.Begun)
	for _, secret := range []string{got.Secret, b.Back.Code, b.Back.State, b.Secret} {
		if strings.Contains(text, secret) {
			t.Error("a secret is in", text)
		}
	}
}
