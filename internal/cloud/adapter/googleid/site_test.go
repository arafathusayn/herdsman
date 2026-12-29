package googleid

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/idtoken"
)

const siteSecret, comeBack = "GOCSPX-very-secret", "https://cloud.example.org/sign-in/callback"

// endpoint is Google's address for codes.
type endpoint func(*http.Request, url.Values) (int, string)

func (e endpoint) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	status, text := e(r, form)
	if status == 0 {
		return nil, errors.New("no connection for " + form.Get("client_secret"))
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://evil.example/"}}, Body: io.NopCloser(strings.NewReader(text)), Request: r}, nil
}

func newTestSite(t *testing.T, e endpoint) *Site {
	t.Helper()
	keys := NewKeys(func(context.Context) (idtoken.KeySet, time.Duration, error) {
		return published(map[string]*rsa.PrivateKey{"k1": key}), time.Hour, nil
	}, time.Now)
	v, err := New(web, domain, keys, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSite(v, siteSecret, comeBack, http.Client{Transport: e})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func good() people.Back { return people.Back{State: "state", Issuer: Issuer, Code: "4/code"} }

func TestWhereABrowserGoesToSignIn(t *testing.T) {
	s := newTestSite(t, nil)
	u, err := url.Parse(s.Address(people.Question{State: "the state", Nonce: "the&nonce", Verifier: "the verifier"}))
	if err != nil || u.Scheme+"://"+u.Host+u.Path != "https://accounts.google.com/o/oauth2/v2/auth" {
		t.Fatal(u, err)
	}
	sum := sha256.Sum256([]byte("the verifier"))
	want := url.Values{"client_id": {web}, "redirect_uri": {comeBack}, "response_type": {"code"}, "scope": {"openid email"}, "state": {"the state"}, "nonce": {"the&nonce"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}, "hd": {domain}, "prompt": {"select_account"}}
	if got := u.Query(); got.Encode() != want.Encode() {
		t.Errorf("%v\nwant %v", got, want)
	}
	if strings.Contains(u.String(), "verifier") || strings.Contains(u.String(), siteSecret) {
		t.Error("a secret is in the address", u)
	}
}

func TestACodeIsRedeemedAtGoogleAlone(t *testing.T) {
	token := sign(key, nil, claims(time.Now(), object{"aud": web, "azp": web, "nonce": "n"}))
	calls := 0
	s := newTestSite(t, func(r *http.Request, form url.Values) (int, string) {
		calls++
		want := url.Values{"grant_type": {"authorization_code"}, "code": {"4/code"}, "code_verifier": {"the verifier"}, "redirect_uri": {comeBack}, "client_id": {web}, "client_secret": {siteSecret}}
		if r.Method != "POST" || r.URL.String() != "https://oauth2.googleapis.com/token" || form.Encode() != want.Encode() || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Error(r.Method, r.URL, form, r.Header)
		}
		return 200, `{"access_token":"a","id_token":"` + token + `"}`
	})
	got, err := s.Redeem(t.Context(), good(), "the verifier")
	if err != nil || got != token || calls != 1 {
		t.Fatal(got, err, calls)
	}
	proof, err := s.Verify(t.Context(), got)
	if err != nil || proof.Client != web || proof.Nonce != "n" {
		t.Error(proof, err)
	}
	// A token for the client of the terminals is none for browsers.
	if _, err := s.Verify(t.Context(), sign(key, nil, claims(time.Now(), nil))); people.ReasonOf(err) != people.BadProof {
		t.Error(err)
	}
	for name, change := range map[string]func(*people.Back){
		"no issuer":             func(b *people.Back) { b.Issuer = "" },
		"another issuer":        func(b *people.Back) { b.Issuer = "https://evil.example" },
		"the other spelling":    func(b *people.Back) { b.Issuer = "accounts.google.com" },
		"with a slash behind":   func(b *people.Back) { b.Issuer += "/" },
		"no code":               func(b *people.Back) { b.Code = "" },
		"a code without an end": func(b *people.Back) { b.Code = strings.Repeat("x", 4097) },
	} {
		b := good()
		change(&b)
		if _, err := s.Redeem(t.Context(), b, "the verifier"); people.ReasonOf(err) != people.BadProof || calls != 1 {
			t.Errorf("%s: %v, %d calls", name, err, calls)
		}
	}
}

func TestWhatGoogleAnswersToACode(t *testing.T) {
	for name, x := range map[string]struct {
		status  int
		text    string
		refused bool
		word    string
	}{
		"a used code":        {400, `{"error":"invalid_grant","error_description":"Bad ` + siteSecret + `"}`, true, ""},
		"a wrong secret":     {401, `{"error":"invalid_client"}`, false, "invalid_client"},
		"a wrong address":    {400, `{"error":"redirect_uri_mismatch"}`, false, "redirect_uri_mismatch"},
		"a word of its own":  {400, `{"error":"` + siteSecret + `"}`, false, ""},
		"no token":           {200, `{"access_token":"a"}`, false, ""},
		"no JSON":            {200, `<html>`, false, ""},
		"a token with a 500": {500, `{"id_token":"x"}`, false, ""},
		"invalid with a 500": {500, `{"error":"invalid_grant"}`, false, ""},
		"another address":    {307, `{"id_token":"x"}`, false, ""},
		"too long":           {200, `{"id_token":"x","y":"` + strings.Repeat("y", 64<<10) + `"}`, false, ""},
		"nothing":            {0, "", false, ""},
	} {
		calls := 0
		s := newTestSite(t, func(*http.Request, url.Values) (int, string) {
			if calls++; calls > 3 { // Somebody who followed redirects would never stop.
				return 0, ""
			}
			return x.status, x.text
		})
		token, err := s.Redeem(t.Context(), good(), "v")
		setup, isSetup := errors.AsType[SetupError](err)
		if token != "" || (people.ReasonOf(err) == people.BadProof) != x.refused || errors.Is(err, people.ErrUnavailable) == x.refused || isSetup != (x.word != "") || setup.Word != x.word || calls != 1 {
			t.Errorf("%s: %q %v after %d calls", name, token, err, calls)
		}
		if err == nil || strings.Contains(err.Error(), siteSecret) {
			t.Errorf("%s: the error is %v", name, err)
		}
	}
}

func TestAFewCodesAreAtGoogleAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now, most := 0, 0
		s := newTestSite(t, nil)
		turn := make(chan struct{}, 1)
		s.client.Transport = endpoint(func(*http.Request, url.Values) (int, string) {
			turn <- struct{}{}
			now++
			most = max(most, now)
			<-turn
			time.Sleep(time.Second)
			turn <- struct{}{}
			now--
			<-turn
			return 200, `{"id_token":"x"}`
		})
		results := make(chan error, 100)
		for range 100 {
			go func() { _, err := s.Redeem(t.Context(), good(), "v"); results <- err }()
		}
		done, late := 0, 0
		for range 100 {
			switch err := <-results; {
			case err == nil:
				done++
			case errors.Is(err, people.ErrUnavailable):
				late++
			default:
				t.Error(err)
			}
		}
		// Ten seconds are enough for ten rounds of eight. The others do not wait any longer.
		if most != 8 || done < 72 || late < 12 || done+late != 100 {
			t.Errorf("%d at once, %d done, %d gave up", most, done, late)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := s.Redeem(ctx, good(), "v"); !errors.Is(err, people.ErrUnavailable) {
			t.Error("for a caller who left:", err)
		}
	})
}

func TestTheSecretOfTheSiteIsNotPrinted(t *testing.T) {
	s := newTestSite(t, nil)
	var log strings.Builder
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "site", s)
	if text := fmt.Sprintf("%v %+v %#v %s", s, s, s, &log); strings.Contains(text, siteSecret) {
		t.Error(text)
	}
	v := s.Verifier
	for _, err := range []error{second(NewSite(nil, "s", "r", http.Client{})), second(NewSite(v, "", "r", http.Client{})), second(NewSite(v, "s", "", http.Client{}))} {
		if err == nil {
			t.Error("a part is missing, and nobody says so")
		}
	}
}

func second(_ *Site, err error) error { return err }
