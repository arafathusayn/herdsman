// Package oidctest is a small sign-in provider on this machine, and a keychain in
// memory, for tests of what is built on package identity.
package oidctest

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// Provider agrees to everybody who asks.
type Provider struct {
	*httptest.Server

	mu      sync.Mutex
	key     *rsa.PrivateKey
	nonce   string
	now     func() time.Time
	secret  string
	email   string
	domain  string
	ended   bool
	revoked bool
	secrets []string
}

// Start starts a provider whose person has this email, in example.org.
func Start(t testing.TB, email string, now func() time.Time) *Provider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{key: key, now: now, email: email, domain: "example.org"}
	mux := http.NewServeMux()
	send := func(w http.ResponseWriter, status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		send(w, 200, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "revocation_endpoint": p.URL + "/revoke"})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		send(w, 200, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		given := r.PostFormValue("client_secret")
		p.secrets = append(p.secrets, given)
		switch {
		case p.secret != "" && given == "":
			send(w, 400, map[string]any{"error": "invalid_request", "error_description": "client_secret is missing."})
		case p.secret != "" && given != p.secret:
			send(w, 401, map[string]any{"error": "invalid_client", "error_description": "The provided client secret is invalid."})
		case p.ended:
			send(w, 400, map[string]any{"error": "invalid_grant"})
		default:
			send(w, 200, map[string]any{"id_token": p.token(), "refresh_token": "refresh-1"})
		}
	})
	mux.HandleFunc("POST /revoke", func(http.ResponseWriter, *http.Request) { p.mu.Lock(); p.revoked = true; p.mu.Unlock() })
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *Provider) token() string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	text := encode(map[string]any{"alg": "RS256"}) + "." + encode(map[string]any{"iss": p.URL, "sub": p.email, "aud": "herdsman", "nonce": p.nonce,
		"exp": p.now().Add(time.Hour).Unix(), "iat": p.now().Unix(), "email": p.email, "email_verified": true, "hd": p.domain})
	sum := sha256.Sum256([]byte(text))
	s, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(s)
}

// Demand makes the provider ask for a client secret.
func (p *Provider) Demand(secret string) { p.mu.Lock(); p.secret = secret; p.mu.Unlock() }

// Secrets are the client secrets of all requests for tokens so far, in order. A request
// without one has "".
func (p *Provider) Secrets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.secrets)
}

// Be makes the next person somebody else.
func (p *Provider) Be(email, domain string) {
	p.mu.Lock()
	p.email, p.domain = email, domain
	p.mu.Unlock()
}

// End makes the provider refuse every renewal.
func (p *Provider) End() { p.mu.Lock(); p.ended = true; p.mu.Unlock() }

// Revoked says whether a sign-out reached the provider.
func (p *Provider) Revoked() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.revoked }

// Agree does what a person does in the browser.
func (p *Provider) Agree(address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return err
	}
	q := u.Query()
	p.mu.Lock()
	p.nonce = q.Get("nonce")
	p.mu.Unlock()
	res, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"code": {"c"}, "state": q["state"]}.Encode())
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// Keychain keeps items in memory.
type Keychain struct {
	mu    sync.Mutex
	items map[string][]byte
	fault error
}

// Fail makes every call fail from now on, or none with nil.
func (k *Keychain) Fail(err error) { k.mu.Lock(); k.fault = err; k.mu.Unlock() }

// Load implements identity.Secrets.
func (k *Keychain) Load(_ context.Context, name string) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fault != nil {
		return nil, k.fault
	}
	if raw, ok := k.items[name]; ok {
		return raw, nil
	}
	return nil, identity.ErrNoSecret
}

// Save implements identity.Secrets.
func (k *Keychain) Save(_ context.Context, name string, secret []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fault != nil {
		return k.fault
	}
	if k.items == nil {
		k.items = map[string][]byte{}
	}
	k.items[name] = secret
	return nil
}

// Delete implements identity.Secrets.
func (k *Keychain) Delete(_ context.Context, name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.fault == nil {
		delete(k.items, name)
	}
	return k.fault
}

// Len is the number of items.
func (k *Keychain) Len() int { k.mu.Lock(); defer k.mu.Unlock(); return len(k.items) }
