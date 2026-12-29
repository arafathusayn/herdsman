// Package oidc signs a person in with OpenID Connect: the authorization code flow
// with PKCE and a listener on this machine (RFC 8252, RFC 7636, OpenID Connect
// Core 3.1). It knows no provider by name.
package oidc

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

const maxAnswer = 1 << 20

// Provider is one provider and one client of it.
type Provider struct {
	Issuer   string
	ClientID string
	// Required are claims that a person must have with exactly these values.
	Required map[string]string
	// Nonce is for a sign-in that has to be bound to something. Empty is a random one.
	Nonce string
	// Google takes an ID token in the two spellings that Google has sent: the issuer also
	// without https://, and email_verified also as a text.
	Google bool
	Now    func() time.Time
	HTTP   *http.Client // nil for one of its own
}

type discovery struct {
	Issuer        string   `json:"issuer"`
	Authorization string   `json:"authorization_endpoint"`
	Token         string   `json:"token_endpoint"`
	Keys          string   `json:"jwks_uri"`
	Revocation    string   `json:"revocation_endpoint"`
	Scopes        []string `json:"scopes_supported"`
}

// Client implements identity.Provider.
func (p *Provider) Client() string {
	name := fmt.Sprintf("%q %q", p.Issuer, p.ClientID)
	for _, claim := range slices.Sorted(maps.Keys(p.Required)) {
		name += fmt.Sprintf(" %q=%q", claim, p.Required[claim])
	}
	return name
}

// SignIn implements identity.Provider.
func (p *Provider) SignIn(ctx context.Context, with identity.Dialog) (identity.Tokens, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return identity.Tokens{}, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return identity.Tokens{}, errors.New("no port could be opened on this machine for the browser's answer")
	}
	state, nonce, verifier := random(), cmp.Or(p.Nonce, random()), random()
	back := answers{host: ln.Addr().String(), state: state, issuer: d.Issuer, got: make(chan answer, 1)}
	server := &http.Server{Handler: &back, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 32 << 10}
	broken := make(chan struct{})
	go func() { _ = server.Serve(ln); close(broken) }()
	defer server.Close()
	redirect := "http://" + back.host + "/callback"
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type": {"code"}, "client_id": {p.ClientID}, "redirect_uri": {redirect}, "scope": {"openid email"},
		"state": {state}, "nonce": {nonce}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"prompt": {"consent"},
	}
	// The standard has a scope for a refresh token. Some have a parameter instead,
	// and do not list that scope.
	if slices.Contains(d.Scopes, "offline_access") {
		q.Set("scope", "openid email offline_access")
	} else {
		q.Set("access_type", "offline")
	}
	go with.Show(withQuery(d.Authorization, q)) // A browser that hangs does not hold the wait.

	var a answer
	select {
	case a = <-back.got:
	case <-broken:
		return identity.Tokens{}, errors.New("the port for the browser's answer was closed")
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return identity.Tokens{}, errors.New("nobody finished the sign-in in the browser in time")
		}
		return identity.Tokens{}, ctx.Err()
	}
	// The browser gets its page, and then nobody listens any more.
	end, stop := context.WithTimeout(ctx, time.Second)
	_ = server.Shutdown(end)
	stop()
	if a.err != nil {
		return identity.Tokens{}, a.err
	}
	return p.ask(ctx, d, with, identity.Grant{Nonce: nonce}, url.Values{"grant_type": {"authorization_code"}, "code": {a.code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
}

// Refresh implements identity.Provider.
func (p *Provider) Refresh(ctx context.Context, g identity.Grant) (identity.Tokens, error) {
	d, err := p.discover(ctx)
	if err != nil {
		return identity.Tokens{}, err
	}
	return p.ask(ctx, d, nil, g, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.Refresh}})
}

// Revoke implements identity.Provider.
func (p *Provider) Revoke(ctx context.Context, g identity.Grant) error {
	d, err := p.discover(ctx)
	if err != nil || d.Revocation == "" {
		return err
	}
	form := url.Values{"token": {g.Refresh}, "token_type_hint": {"refresh_token"}, "client_id": {p.ClientID}}
	if g.ClientSecret != "" {
		form.Set("client_secret", g.ClientSecret)
	}
	status, _, err := p.post(ctx, d.Revocation, form)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("the provider answered %d to the sign-out", status)
	}
	return err
}

// ErrOtherIssuer says that a provider has another name than the settings give it.
var ErrOtherIssuer = errors.New("the provider calls itself by another address than the settings do")

// Reachable says whether the provider answers as the settings name it. It signs
// nobody in and sends nothing about anybody.
func (p *Provider) Reachable(ctx context.Context) error {
	_, err := p.discover(ctx)
	return err
}

func (p *Provider) discover(ctx context.Context) (discovery, error) {
	var d discovery
	if err := safeAddress(p.Issuer); err != nil {
		return d, fmt.Errorf("the provider's address: %w", err)
	}
	if err := p.get(ctx, strings.TrimSuffix(p.Issuer, "/")+"/.well-known/openid-configuration", &d); err != nil {
		return d, fmt.Errorf("the provider's description: %w", err)
	}
	if d.Issuer != p.Issuer {
		return d, ErrOtherIssuer
	}
	addresses := []string{d.Authorization, d.Token, d.Keys}
	if d.Revocation != "" {
		addresses = append(addresses, d.Revocation)
	}
	for _, a := range addresses {
		if err := safeAddress(a); err != nil {
			return d, fmt.Errorf("an address in the provider's description: %w", err)
		}
	}
	return d, nil
}

// refusal is an error answer of the token endpoint.
type refusal struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

// missingSecret is how a provider says that it wants a secret and got none. An
// unknown client gets the same code, so the text decides.
var missingSecret = regexp.MustCompile(`(?i)client[_ ]secret\b.*\b(missing|required)|\b(missing|requires?)\b.*client[_ ]secret`)

func (r refusal) wantsSecret() bool {
	return (r.Code == "invalid_client" || r.Code == "invalid_request") && missingSecret.MatchString(r.Description)
}

// ErrClientRefused says that the provider refused the client, by its id or its secret, and
// not the person or their code.
var ErrClientRefused = errors.New("the provider refused the client")

// failure is the refusal for the caller, with none of the provider's own words.
func (r refusal) failure(status int) error {
	if r.Code == "invalid_client" || r.Code == "unauthorized_client" {
		return fmt.Errorf("%w with %d %s", ErrClientRefused, status, r.Code)
	}
	return fmt.Errorf("the provider refused with %d %s", status, codeWord(r.Code))
}

// ask gets tokens for a sign-in or for a grant, and checks them. Only a sign-in
// has somebody to ask for a secret.
func (p *Provider) ask(ctx context.Context, d discovery, with identity.Dialog, g identity.Grant, form url.Values) (identity.Tokens, error) {
	refresh := g.Refresh != ""
	if g.ClientSecret != "" {
		form.Set("client_secret", g.ClientSecret)
	}
	form.Set("client_id", p.ClientID)
	// The keys come first. A provider can end the old grant when it gives a new
	// one, so from that request on nothing waits for anybody.
	keys, err := p.keys(ctx, d)
	if err != nil {
		return identity.Tokens{}, err
	}
	if refresh {
		ctx = context.WithoutCancel(ctx) // The HTTP client has a limit of its own.
	}
	status, raw, err := p.post(ctx, d.Token, form)
	if err != nil {
		return identity.Tokens{}, err
	}
	var no refusal
	if status != http.StatusOK && json.Unmarshal(raw, &no) == nil && no.wantsSecret() && with != nil {
		secret, err := with.Secret(ctx)
		if err != nil {
			return identity.Tokens{}, err
		}
		g.ClientSecret = secret
		form.Set("client_secret", secret)
		if status, raw, err = p.post(ctx, d.Token, form); err != nil {
			return identity.Tokens{}, err
		}
	}
	if status != http.StatusOK {
		no = refusal{}
		_ = json.Unmarshal(raw, &no)
		if no.Code == "invalid_grant" && refresh {
			return identity.Tokens{}, identity.ErrEnded
		}
		return identity.Tokens{}, no.failure(status)
	}
	var got struct {
		ID      string `json:"id_token"`
		Refresh string `json:"refresh_token"`
	}
	if json.Unmarshal(raw, &got) != nil || got.ID == "" {
		return identity.Tokens{}, errors.New("the provider gave no ID token")
	}
	person, ends, err := p.check(keys, got.ID, g.Nonce, refresh)
	if err != nil {
		return identity.Tokens{}, err
	}
	if got.Refresh != "" { // Otherwise the one of before stays.
		g.Refresh = got.Refresh
	}
	return identity.Tokens{Person: person, ID: got.ID, Expires: ends, Grant: g}, nil
}

// An answer of the browser.
type answer struct {
	code string
	err  error
}

// answers is the page that the browser comes back to.
type answers struct {
	host, state, issuer string
	got                 chan answer
}

func (a *answers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "close")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.EscapedPath() != "/callback" || r.Method != http.MethodGet || r.Host != a.host {
		http.Error(w, "There is nothing here.", http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	// Another program or page can call this address too. Only an answer to our own
	// question ends the wait.
	if len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(a.state)) != 1 {
		http.Error(w, "This is not the answer to a sign-in of herdsman.", http.StatusBadRequest)
		return
	}
	var got answer
	switch iss, has := q["iss"]; {
	case has && (len(iss) != 1 || iss[0] != a.issuer):
		got.err = errors.New("another provider answered the browser")
	case q.Has("error"):
		got.err = fmt.Errorf("the provider did not sign you in: %s", codeWord(q.Get("error")))
	case len(q["code"]) != 1 || q.Get("code") == "":
		got.err = errors.New("the browser's answer has no code")
	default:
		got.code = q.Get("code")
	}
	if got.err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "The sign-in did not work. The terminal says why.\n")
	} else {
		_, _ = io.WriteString(w, "Go back to the terminal. You can close this page.\n")
	}
	select {
	case a.got <- got:
	default: // The first answer counts.
	}
}

func (p *Provider) client() *http.Client {
	c := http.Client{Timeout: 30 * time.Second}
	if p.HTTP != nil {
		c = *p.HTTP
	}
	// A redirect would take a code or a token to an address that nobody checked.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

func (p *Provider) get(ctx context.Context, address string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return errors.New("it is not an address")
	}
	status, raw, err := p.do(req)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("the provider answered %d", status)
	}
	if json.Unmarshal(raw, into) != nil {
		return errors.New("the provider's answer cannot be read")
	}
	return nil
}

func (p *Provider) post(ctx context.Context, address string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, errors.New("it is not an address")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return p.do(req)
}

func (p *Provider) do(req *http.Request) (int, []byte, error) {
	req.Header.Set("Accept", "application/json")
	res, err := p.client().Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return 0, nil, req.Context().Err()
		}
		return 0, nil, errors.New("the provider cannot be reached: " + why(err))
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil || len(raw) > maxAnswer {
		return 0, nil, errors.New("the provider's answer cannot be read")
	}
	return res.StatusCode, raw, nil
}

// why names the kind of a failure. The error's own text can have the address and
// what the other side sent.
func why(err error) string {
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "its name was not found"
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "its certificate is not trusted"
	}
	if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() {
		return "it did not answer in time"
	}
	return "the connection failed"
}

// safeAddress takes https, and http on this machine alone.
func safeAddress(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("it is not a plain address")
	}
	if u.Scheme == "https" {
		return nil
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if u.Scheme == "http" && (u.Hostname() == "localhost" || err == nil && ip.IsLoopback()) {
		return nil
	}
	return errors.New("it has to begin with https")
}

func withQuery(address string, q url.Values) string {
	u, err := url.Parse(address)
	if err != nil {
		return address
	}
	all := u.Query()
	for k, v := range q {
		all[k] = v
	}
	u.RawQuery = all.Encode()
	return u.String()
}

// errorCodes are those of RFC 6749 and OpenID Connect Core that a person can meet.
var errorCodes = []string{
	"access_denied", "invalid_client", "invalid_grant", "invalid_request", "invalid_scope", "server_error", "temporarily_unavailable",
	"unauthorized_client", "unsupported_grant_type", "unsupported_response_type", "interaction_required", "login_required", "consent_required",
	"account_selection_required",
}

// codeWord shows an error code that is known, and nothing else.
func codeWord(s string) string {
	if slices.Contains(errorCodes, s) {
		return s
	}
	return "an error without a name"
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // It does not fail.
	return base64.RawURLEncoding.EncodeToString(b)
}
