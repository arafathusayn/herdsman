package oidc_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
)

const planted = "PLANTED"

var key = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// provider is a provider on this machine that each test can make worse.
type provider struct {
	*httptest.Server
	t         *testing.T
	discovery map[string]any
	header    map[string]any
	claims    map[string]any
	signWith  *rsa.PrivateKey
	secret    string // demanded when it is set
	refuse    string // an error code for the token endpoint
	asked     url.Values
	challenge string
	revoked   string
	calls     int
	during    func() // while the tokens are asked for
	noKeys    bool
}

var now = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

func newProvider(t *testing.T) *provider {
	p := &provider{t: t, signWith: key(), header: map[string]any{"alg": "RS256", "kid": "k1"}}
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) { answer(w, 200, p.discovery) })
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		if p.noKeys {
			answer(w, 500, nil)
			return
		}
		answer(w, 200, map[string]any{"keys": []any{
			map[string]any{"kty": "EC", "kid": "k1"},
			map[string]any{"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
				"n": base64.RawURLEncoding.EncodeToString(key().N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key().E)).Bytes())},
		}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		p.calls++
		_ = r.ParseForm()
		p.asked = r.PostForm
		if p.during != nil {
			p.during()
		}
		if given := r.PostForm.Get("client_secret"); p.secret != "" && given == "" {
			answer(w, 400, map[string]any{"error": "invalid_request", "error_description": "client_secret is missing."})
			return
		} else if p.secret != "" && given != p.secret {
			answer(w, 401, map[string]any{"error": "invalid_client", "error_description": "The provided client secret is invalid. " + planted})
			return
		}
		if p.refuse != "" {
			answer(w, 400, map[string]any{"error": p.refuse, "error_description": planted})
			return
		}
		if r.PostForm.Get("grant_type") == "authorization_code" {
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
				answer(w, 400, map[string]any{"error": "invalid_grant"})
				return
			}
		}
		answer(w, 200, map[string]any{"id_token": p.token(), "refresh_token": "refresh-" + planted, "access_token": planted})
	})
	mux.HandleFunc("POST /revoke", func(_ http.ResponseWriter, r *http.Request) { p.revoked = r.PostFormValue("token") })
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	p.discovery = map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize?x=1", "token_endpoint": p.URL + "/token",
		"jwks_uri": p.URL + "/keys", "revocation_endpoint": p.URL + "/revoke"}
	p.claims = map[string]any{"iss": p.URL, "sub": "42", "aud": "herdsman", "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(),
		"email": "ada@example.org", "email_verified": true, "hd": "example.org"}
	return p
}

func (p *provider) token() string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	text := encode(p.header) + "." + encode(p.claims)
	sum := sha256.Sum256([]byte(text))
	s, err := rsa.SignPKCS1v15(rand.Reader, p.signWith, crypto.SHA256, sum[:])
	if err != nil {
		p.t.Error(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(s)
}

// client is the provider's client with a person beside it.
type client struct {
	*oidc.Provider
	Secret func(context.Context) (string, error)
}

type person struct {
	show   func(string)
	secret func(context.Context) (string, error)
}

func (p person) Show(address string) { p.show(address) }
func (p person) Secret(ctx context.Context) (string, error) {
	if p.secret == nil {
		return "", errors.New("nobody to ask")
	}
	return p.secret(ctx)
}

func (c *client) SignIn(ctx context.Context, show func(string)) (identity.Tokens, error) {
	return c.Provider.SignIn(ctx, person{show, c.Secret})
}

func (p *provider) client() *client {
	return &client{Provider: &oidc.Provider{Issuer: p.URL, ClientID: "herdsman", Required: map[string]string{"hd": "example.org"}, Now: func() time.Time { return now }}}
}

func get(t *testing.T, address string) (int, string) {
	t.Helper()
	res, err := http.Get(address)
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

// browser agrees at the provider and comes back.
func (p *provider) browser(address string) {
	u, _ := url.Parse(address)
	q := u.Query()
	p.challenge = q.Get("code_challenge")
	if _, fixed := p.claims["nonce"]; !fixed {
		p.claims["nonce"] = q.Get("nonce")
	}
	status, page := get(p.t, q.Get("redirect_uri")+"?"+url.Values{"code": {"code-" + planted}, "state": q["state"]}.Encode())
	if status != 200 || strings.Contains(page, planted) {
		p.t.Errorf("the page: %d %q", status, page)
	}
}

func TestSignIn(t *testing.T) {
	p := newProvider(t)
	var shown url.Values
	got, err := p.client().SignIn(t.Context(), func(address string) {
		u, _ := url.Parse(address)
		shown = u.Query()
		back := shown.Get("redirect_uri")
		// Others who know the port cannot end the wait.
		for _, other := range []string{back, back + "?code=x&state=wrong", back + "?error=access_denied", back + "?code=x&state=a&state=" + shown.Get("state")} {
			if status, _ := get(t, other); status != 400 {
				t.Errorf("%s: %d", other, status)
			}
		}
		p.browser(address)
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := (identity.Person{Issuer: p.URL, Subject: "42", Email: "ada@example.org"}); got.Person != want || got.Grant.Refresh != "refresh-"+planted || got.Grant.Nonce != shown.Get("nonce") || !got.Expires.Equal(now.Add(time.Hour)) {
		t.Errorf("%+v", got.Person)
	}
	if shown.Get("x") != "1" || shown.Get("code_challenge_method") != "S256" || shown.Get("scope") != "openid email" || shown.Get("access_type") != "offline" ||
		!strings.HasPrefix(shown.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Errorf("%v", shown)
	}
	if p.asked.Has("client_secret") {
		t.Error("it sent a secret that nobody asked for")
	}
}

// A Cloud chooses the nonce, so that the token counts for it alone.
func TestANonceThatIsGiven(t *testing.T) {
	p := newProvider(t)
	client := p.client()
	client.Nonce = "given"
	got, err := client.SignIn(t.Context(), func(a string) {
		if u, _ := url.Parse(a); u.Query().Get("nonce") != "given" {
			t.Error(u.Query())
		}
		p.browser(a)
	})
	if err != nil || got.Grant.Nonce != "given" {
		t.Fatal(got.Grant.Nonce, err)
	}
	p.claims["nonce"] = "another"
	if _, err := client.SignIn(t.Context(), p.browser); err == nil {
		t.Error("a token with another nonce was taken")
	}
}

func TestTheScopeForARefreshToken(t *testing.T) {
	p := newProvider(t)
	p.discovery["scopes_supported"] = []string{"openid", "offline_access"}
	if _, err := p.client().SignIn(t.Context(), func(a string) {
		u, _ := url.Parse(a)
		if u.Query().Get("scope") != "openid email offline_access" || u.Query().Has("access_type") {
			t.Error(u.Query())
		}
		p.browser(a)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestATokenThatIsNotRight(t *testing.T) {
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for name, worse := range map[string]func(p *provider){
		"another key":            func(p *provider) { p.signWith = other },
		"no signature":           func(p *provider) { p.header["alg"] = "none" },
		"a shared key":           func(p *provider) { p.header["alg"] = "HS256" },
		"an unknown key":         func(p *provider) { p.header["kid"] = "k2" },
		"a critical header":      func(p *provider) { p.header["crit"] = []string{"x"} },
		"another issuer":         func(p *provider) { p.claims["iss"] = "https://other.example" },
		"no subject":             func(p *provider) { delete(p.claims, "sub") },
		"another client":         func(p *provider) { p.claims["aud"] = "other" },
		"two clients":            func(p *provider) { p.claims["aud"] = []string{"herdsman", "other"} },
		"two clients, one asked": func(p *provider) { p.claims["aud"], p.claims["azp"] = []string{"herdsman", "other"}, "herdsman" },
		"another party":          func(p *provider) { p.claims["azp"] = "other" },
		"ended":                  func(p *provider) { p.claims["exp"] = now.Add(-2 * time.Minute).Unix() },
		"no end":                 func(p *provider) { delete(p.claims, "exp") },
		"of the future":          func(p *provider) { p.claims["iat"] = now.Add(time.Hour).Unix() },
		"another nonce":          func(p *provider) { p.claims["nonce"] = "x" },
		"email not verified":     func(p *provider) { p.claims["email_verified"] = false },
		"email said verified":    func(p *provider) { p.claims["email_verified"] = "true" },
		"no email":               func(p *provider) { delete(p.claims, "email") },
		"a personal account":     func(p *provider) { delete(p.claims, "hd") },
		"another organisation":   func(p *provider) { p.claims["hd"] = "example.org.evil.example" },
		"a list as a claim":      func(p *provider) { p.claims["hd"] = []string{"example.org"} },
		"another provider":       func(p *provider) { p.discovery["issuer"] = "https://other.example" },
		"a token over http":      func(p *provider) { p.discovery["token_endpoint"] = "http://other.example/token" },
		"a name in the address":  func(p *provider) { p.discovery["jwks_uri"] = "https://me:pw@other.example/keys" },
	} {
		p := newProvider(t)
		worse(p)
		got, err := p.client().SignIn(t.Context(), p.browser)
		if err == nil || got != (identity.Tokens{}) || strings.Contains(err.Error(), planted) || strings.Contains(err.Error(), "ey") && strings.Contains(err.Error(), ".ey") {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	for name, fine := range map[string]func(p *provider){
		"a list of one client":  func(p *provider) { p.claims["aud"], p.claims["azp"] = []string{"herdsman"}, "herdsman" },
		"clocks a little apart": func(p *provider) { p.claims["iat"] = now.Add(30 * time.Second).Unix() },
	} {
		p := newProvider(t)
		fine(p)
		if _, err := p.client().SignIn(t.Context(), p.browser); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheProviderSaysNo(t *testing.T) {
	p := newProvider(t)
	_, err := p.client().SignIn(t.Context(), func(a string) {
		u, _ := url.Parse(a)
		get(t, u.Query().Get("redirect_uri")+"?"+url.Values{"error": {"access_denied"}, "state": u.Query()["state"]}.Encode())
	})
	if err == nil || !strings.Contains(err.Error(), "access_denied") || p.calls != 0 {
		t.Errorf("%v", err)
	}
	p.refuse = "server_error"
	if _, err := p.client().SignIn(t.Context(), p.browser); err == nil || strings.Contains(err.Error(), planted) {
		t.Errorf("%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := p.client().SignIn(ctx, func(string) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}

func TestASecretOnlyWhenItIsDemanded(t *testing.T) {
	p := newProvider(t)
	p.secret = "s3"
	c := p.client()
	asked := 0
	c.Secret = func(context.Context) (string, error) { asked++; return "s3", nil }
	got, err := c.SignIn(t.Context(), p.browser)
	if err != nil || asked != 1 || got.Grant.ClientSecret != "s3" {
		t.Errorf("%v, asked %d times", err, asked)
	}
	// Later it uses the one that it has, and never asks.
	if _, err := c.Refresh(t.Context(), got.Grant); err != nil || asked != 1 {
		t.Errorf("%v, asked %d times", err, asked)
	}
	if _, err := c.Refresh(t.Context(), identity.Grant{Refresh: "r"}); err == nil || asked != 1 {
		t.Errorf("%v, asked %d times", err, asked)
	}
	p.secret, p.refuse = "", "invalid_client"
	if _, err := c.SignIn(t.Context(), p.browser); err == nil || asked != 1 {
		t.Errorf("an unknown client: %v, asked %d times", err, asked)
	}
	p.secret, p.refuse = "s3", ""
	c.Secret = nil
	if _, err := c.SignIn(t.Context(), p.browser); err == nil {
		t.Error("it signed in without the secret")
	}
}

// Whoever set the client up has to hear of it, and nobody else has to.
func TestARefusedClientIsToldFromTheRest(t *testing.T) {
	p := newProvider(t)
	for code, want := range map[string]bool{"invalid_client": true, "unauthorized_client": true, "invalid_grant": false, "invalid_request": false, "server_error": false, planted: false} {
		p.refuse = code
		_, err := p.client().SignIn(t.Context(), p.browser)
		if err == nil || errors.Is(err, oidc.ErrClientRefused) != want || strings.Contains(err.Error(), planted) {
			t.Errorf("%s: %v", code, err)
		}
	}
	p.refuse, p.secret, p.calls = "", "s3", 0
	c := p.client()
	asked := 0
	c.Secret = func(context.Context) (string, error) { asked++; return "wrong" + planted, nil }
	if _, err := c.SignIn(t.Context(), p.browser); !errors.Is(err, oidc.ErrClientRefused) || strings.Contains(err.Error(), planted) || asked != 1 || p.calls != 2 {
		t.Errorf("a wrong secret: %v, asked %d times, %d requests", err, asked, p.calls)
	}
	p.Close()
	if _, err := c.SignIn(t.Context(), p.browser); err == nil || errors.Is(err, oidc.ErrClientRefused) {
		t.Errorf("a provider that is not there: %v", err)
	}
}

func TestRefreshAndRevoke(t *testing.T) {
	p := newProvider(t)
	g := identity.Grant{Refresh: "r1", Nonce: "n1"}
	got, err := p.client().Refresh(t.Context(), g)
	if err != nil || got.Person.Subject != "42" || got.Grant != (identity.Grant{Refresh: "refresh-" + planted, Nonce: "n1"}) || p.asked.Get("refresh_token") != "r1" {
		t.Errorf("%+v, %v", got.Person, err)
	}
	if err := p.client().Revoke(t.Context(), g); err != nil || p.revoked != "r1" {
		t.Errorf("%q, %v", p.revoked, err)
	}
	for nonce, fine := range map[string]bool{"n1": true, "n2": false} {
		p.claims["nonce"] = nonce
		if _, err := p.client().Refresh(t.Context(), g); (err == nil) != fine {
			t.Errorf("nonce %s: %v", nonce, err)
		}
	}
	p.refuse = "invalid_grant"
	if _, err := p.client().Refresh(t.Context(), g); !errors.Is(err, identity.ErrEnded) {
		t.Errorf("%v", err)
	}
	p.refuse = "server_error"
	if _, err := p.client().Refresh(t.Context(), g); err == nil || errors.Is(err, identity.ErrEnded) {
		t.Errorf("a fault of the provider ended the sign-in: %v", err)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	p := newProvider(t)
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	here := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer here.Close()
	p.discovery["token_endpoint"] = here.URL
	if _, err := p.client().SignIn(t.Context(), p.browser); err == nil || reached {
		t.Errorf("%v, reached: %v", err, reached)
	}
}

func TestABrowserThatHangsDoesNotHoldTheWait(t *testing.T) {
	p := newProvider(t)
	ctx, cancel := context.WithCancel(t.Context())
	hang := make(chan struct{})
	defer close(hang)
	done := make(chan error, 1)
	go func() {
		_, err := p.client().SignIn(ctx, func(string) { cancel(); <-hang })
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it still waits")
	}
}

// Nobody listens any more while the tokens are fetched.
func TestThePortIsClosedAfterTheAnswer(t *testing.T) {
	p := newProvider(t)
	p.secret = "s3"
	back := ""
	c := p.client()
	c.Secret = func(context.Context) (string, error) {
		if res, err := http.Get(back); err == nil {
			res.Body.Close()
			t.Error("the port is still open")
		}
		return "s3", nil
	}
	if _, err := c.SignIn(t.Context(), func(a string) {
		u, _ := url.Parse(a)
		back = u.Query().Get("redirect_uri")
		p.browser(a)
	}); err != nil {
		t.Fatal(err)
	}
}

// A provider can end the old grant with its answer, so the new one has to come back.
func TestANewGrantIsNotLost(t *testing.T) {
	p := newProvider(t)
	ctx, cancel := context.WithCancel(t.Context())
	p.during = func() { cancel(); p.noKeys = true }
	got, err := p.client().Refresh(ctx, identity.Grant{Refresh: "r1"})
	if err != nil || got.Grant.Refresh != "refresh-"+planted || got.ID == "" {
		t.Errorf("%v", err)
	}
	// What can fail does so before the grant is used.
	if _, err := p.client().Refresh(t.Context(), identity.Grant{Refresh: "r1"}); err == nil || p.calls != 1 {
		t.Errorf("%v, %d calls", err, p.calls)
	}
}

func TestReachableSignsNobodyIn(t *testing.T) {
	p := newProvider(t)
	at := &oidc.Provider{Issuer: p.URL, ClientID: "herdsman"}
	if err := at.Reachable(t.Context()); err != nil || p.asked != nil {
		t.Errorf("%v, asked %v", err, p.asked)
	}
	p.discovery["issuer"] = "https://other.example"
	if err := at.Reachable(t.Context()); !errors.Is(err, oidc.ErrOtherIssuer) {
		t.Errorf("another issuer: %v", err)
	}
	p.Close()
	if err := at.Reachable(t.Context()); err == nil || errors.Is(err, oidc.ErrOtherIssuer) {
		t.Errorf("nobody is there: %v", err)
	}
}

// Google has sent its issuer without https:// and email_verified as a text. Only a sign-in
// that asks for that takes them.
func TestTheSpellingsOfGoogle(t *testing.T) {
	for name, c := range map[string]struct {
		change func(p *provider, host string)
		good   bool
	}{
		"as others":         {func(*provider, string) {}, true},
		"without https":     {func(p *provider, host string) { p.claims["iss"] = host }, true},
		"a verified text":   {func(p *provider, _ string) { p.claims["email_verified"] = "true" }, true},
		"another text":      {func(p *provider, _ string) { p.claims["email_verified"] = "false" }, false},
		"another host":      {func(p *provider, _ string) { p.claims["iss"] = "accounts.other.example" }, false},
		"no issuer":         {func(p *provider, _ string) { p.claims["iss"] = "" }, false},
		"verified as a one": {func(p *provider, _ string) { p.claims["email_verified"] = 1 }, false},
	} {
		for _, google := range []bool{true, false} {
			p := newProvider(t)
			server := httptest.NewTLSServer(p.Config.Handler)
			t.Cleanup(server.Close)
			for name, at := range map[string]string{"issuer": "", "authorization_endpoint": "/authorize", "token_endpoint": "/token", "jwks_uri": "/keys"} {
				p.discovery[name] = server.URL + at
			}
			p.claims["iss"] = server.URL
			c.change(p, strings.TrimPrefix(server.URL, "https://"))
			mine := p.client()
			mine.Issuer, mine.HTTP, mine.Google = server.URL, server.Client(), google
			got, err := mine.SignIn(t.Context(), p.browser)
			if good := c.good && (google || name == "as others"); good != (err == nil) || good && got.Person.Issuer != server.URL {
				t.Errorf("%s, Google %v: %+v, %v", name, google, got.Person, err)
			}
		}
	}
}

// The settings can ask for one person by email. The error of a renewal is logged and shown,
// so it has no value, neither the one that is asked for nor the one that came. The name of a
// claim is free text in the settings too, and only a well-known one is shown.
func TestARefusedAccountIsNamedNowhere(t *testing.T) {
	for claim, named := range map[string]bool{"email": true, "hd": true, "sub": true, "ada@example.org": false} {
		p := newProvider(t)
		c := p.client()
		got, err := c.SignIn(t.Context(), p.browser)
		if err != nil {
			t.Fatal(err)
		}
		c.Required = map[string]string{claim: "wanted@example.org"}
		p.claims[claim] = "came@example.org"
		_, err = c.Refresh(t.Context(), got.Grant)
		if err == nil || !strings.Contains(err.Error(), "required_claims") || strings.Contains(err.Error(), "required_claims."+claim) != named || strings.Contains(err.Error(), "@") {
			t.Errorf("%s: %v", claim, err)
		}
	}
}
