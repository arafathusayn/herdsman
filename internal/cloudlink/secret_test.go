package cloudlink

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	right = "PLANTED-right"
	wrong = "PLANTED-wrong"
)

// tries begins a sign-in, with a client id or none, and brings a secret when it is asked for
// one. It says how often it was asked.
func (w *world) tries(clientID, secret string) (asked int, err error) {
	w.Helper()
	began, err := w.Begin(w.Context(), here, clientID)
	if err != nil {
		return 0, err
	}
	got, err := w.Finish(w.Context(), began.Attempt, "")
	for err == nil && got.NeedsSecret {
		asked++
		got, err = w.Finish(w.Context(), began.Attempt, secret)
	}
	synctest.Wait()
	return asked, err
}

// Who brings the secret is settled at the beginning. A refusal leads to no other one.
func TestWhereTheClientsSecretComesFrom(t *testing.T) {
	expired := errors.New("the provider refused the code")
	for name, c := range map[string]struct {
		wants, clouds, clientID, callers string
		refuses                          error

		named string // the client whose secret the Cloud was asked for
		asked int
		given []string
		want  error
	}{
		"the Cloud's":                          {wants: right, clouds: right, callers: wrong, named: "client", given: []string{right}},
		"nobody demands it":                    {clouds: right, callers: right, named: "client"},
		"the Cloud has none":                   {wants: right, callers: right, named: "client", asked: 1, given: []string{right}},
		"the Cloud's is wrong":                 {wants: right, clouds: wrong, callers: right, named: "client", given: []string{wrong}, want: ErrCloudsSecret},
		"a file, and the Cloud has none":       {wants: right, clientID: "client", callers: right, asked: 1, given: []string{right}},
		"a good file, and the Cloud's is bad":  {wants: right, clouds: wrong, clientID: "client", callers: right, asked: 1, given: []string{right}},
		"a bad file, and the Cloud's is good":  {wants: right, clouds: right, clientID: "client", callers: wrong, asked: 1, given: []string{wrong}, want: ErrClientRefused},
		"a bad answer, and the Cloud has none": {wants: right, callers: wrong, named: "client", asked: 1, given: []string{wrong}, want: ErrClientRefused},
		"the code is too old":                  {wants: right, clouds: right, refuses: expired, named: "client", given: []string{right}, want: expired},
		"the client itself is refused":         {clouds: right, refuses: ErrClientRefused, named: "client", want: ErrClientRefused},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				w.google.wants, w.google.refuses, w.cloud.ClientSecret = c.wants, c.refuses, c.clouds
				asked, err := w.tries(c.clientID, c.callers)
				if !errors.Is(err, c.want) || errors.Is(err, ErrCloudsSecret) != (c.want == ErrCloudsSecret) {
					t.Errorf("%v, want %v", err, c.want)
				}
				if asked != c.asked || !slices.Equal(w.google.given, c.given) || !slices.Equal(w.cloud.Named(), []string{c.named}) {
					t.Errorf("asked %d times, the provider got %q, the Cloud was asked for %q", asked, w.google.given, w.cloud.Named())
				}
				kept := ""
				if c.want == nil && c.wants != "" {
					kept = `"client_secret":"` + right + `"`
				}
				if item := w.item(); c.want == nil && !strings.Contains(item, kept) || kept == "" && strings.Contains(item, "PLANTED") {
					t.Error("the keychain has another secret than the one that was used")
				}
			})
		})
	}
}

// The keychain has the secret for the renewals, so a new one at the Cloud is for new sign-ins.
func TestARenewalUsesTheSecretOfItsSignIn(t *testing.T) {
	in(t, func(w *world) {
		w.google.wants, w.cloud.ClientSecret = right, right
		w.mustLogin("ann@example.org")
		w.cloud.ClientSecret = wrong
		w.restart()
		w.pass(13 * time.Hour)
		w.who(SignedIn, "ann@example.org")
		if len(w.google.grants) != 1 || w.google.grants[0].ClientSecret != right {
			t.Errorf("%d renewals, or not with the secret of the sign-in", len(w.google.grants))
		}
		if _, err := w.login("ann@example.org"); !errors.Is(err, ErrCloudsSecret) {
			t.Error(err)
		}
		w.who(SignedIn, "ann@example.org") // One that fails leaves the one of before.
		w.open("ann@example.org")
		w.settled(1)
	})
}

// What a Cloud gives goes to the provider and to the keychain, so not everything will do.
func TestWhatCannotBeASecret(t *testing.T) {
	for name, given := range map[string]string{
		"too long": "PLANTED" + strings.Repeat("x", 250), "a line end": "PLANTED\n", "a space": "PLANTED x", "no ASCII": "PLANTEDé", "a null": "PLANTED\x00",
	} {
		in(t, func(w *world) {
			w.google.wants, w.cloud.ClientSecret = given, given
			asked, err := w.tries("", given)
			if err == nil || asked != 0 || w.google.proves != 0 || strings.Contains(err.Error(), "PLANTED") || !strings.Contains(err.Error(), "admin") {
				t.Errorf("%s: %v", name, err)
			}
			if _, err := w.tries("client", given); err != nil {
				t.Errorf("%s: with a file nobody needs that of the Cloud: %v", name, err)
			}
		})
	}
	in(t, func(w *world) {
		longest := strings.Repeat("~", 256)
		w.google.wants, w.cloud.ClientSecret = longest, longest
		if _, err := w.tries("", ""); err != nil {
			t.Error(err)
		}
	})
}

// A secret that a caller brings without being asked is not used, and holds nothing up.
func TestASecretThatNobodyAskedFor(t *testing.T) {
	in(t, func(w *world) {
		w.google.wants, w.cloud.ClientSecret = right, right
		began, err := w.Begin(w.Context(), here, "")
		if err != nil {
			t.Fatal(err)
		}
		if got, err := w.Finish(w.Context(), began.Attempt, wrong); err != nil || got.Who.State != SignedIn || !slices.Equal(w.google.given, []string{right}) {
			t.Errorf("%+v, %v, the provider got %q", got, err, w.google.given)
		}
	})
}

// Each attempt has the secret of its own beginning, and a cancelled one uses none.
func TestAnotherAttemptHasItsOwnSecret(t *testing.T) {
	in(t, func(w *world) {
		w.google.wants, w.google.away, w.cloud.ClientSecret = right, true, wrong
		begin := func() string {
			t.Helper()
			began, err := w.Begin(w.Context(), here, "")
			if err != nil {
				t.Fatal(err)
			}
			return began.Attempt
		}
		over := func(id string) {
			t.Helper()
			if _, err := w.Finish(context.WithoutCancel(w.Context()), id, ""); !errors.Is(err, ErrOvertaken) {
				t.Error(err)
			}
		}
		first := begin()
		w.Cancel(first)
		over(first)
		second := begin()
		w.google.away, w.cloud.ClientSecret = false, right
		third := begin()
		over(second)
		if got, err := w.Finish(w.Context(), third, ""); err != nil || got.Who.State != SignedIn {
			t.Errorf("%+v, %v", got, err)
		}
		synctest.Wait()
		if !slices.Equal(w.google.given, []string{right}) {
			t.Errorf("the provider got %q", w.google.given)
		}
	})
}
