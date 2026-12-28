package oidc

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// skew is how far apart the two clocks can be.
const skew = time.Minute

// errToken covers every ID token that is not right in its form or signature.
var errToken = errors.New("the ID token is not one of this provider for herdsman")

// check verifies an ID token (OpenID Connect Core 3.1.3.7) and returns whose it
// is and when it ends.
func (p *Provider) check(ctx context.Context, d discovery, token, nonce string, refresh bool) (identity.Person, time.Time, error) {
	none := identity.Person{}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return none, time.Time{}, errToken
	}
	var head struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		Crit []string `json:"crit"`
	}
	if !part(parts[0], &head) || head.Alg != "RS256" || head.Crit != nil {
		return none, time.Time{}, errToken
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil {
		return none, time.Time{}, errToken
	}
	keys, err := p.keys(ctx, d, head.Kid)
	if err != nil {
		return none, time.Time{}, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !slices.ContainsFunc(keys, func(k *rsa.PublicKey) bool {
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], signature) == nil
	}) {
		return none, time.Time{}, errToken
	}

	var c struct {
		Issuer   string   `json:"iss"`
		Subject  string   `json:"sub"`
		Audience audience `json:"aud"`
		Party    *string  `json:"azp"`
		Expires  float64  `json:"exp"`
		Issued   float64  `json:"iat"`
		Nonce    string   `json:"nonce"`
		Email    string   `json:"email"`
		Verified any      `json:"email_verified"`
	}
	all := map[string]any{}
	if !part(parts[1], &c) || !part(parts[1], &all) {
		return none, time.Time{}, errToken
	}
	now := p.Now()
	switch {
	case c.Issuer != p.Issuer, c.Subject == "", !slices.Equal(c.Audience, audience{p.ClientID}), // No other audience is trusted.
		c.Party != nil && *c.Party != p.ClientID,
		// A refreshed token can leave it out.
		(c.Nonce != "" || !refresh) && (nonce == "" || subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1):
		return none, time.Time{}, errToken
	case !(c.Expires > 0 && c.Expires < 1<<40) || !(c.Issued > 0 && c.Issued < 1<<40):
		return none, time.Time{}, errToken
	}
	ends := time.Unix(int64(c.Expires), 0)
	if !now.Add(-skew).Before(ends) || time.Unix(int64(c.Issued), 0).After(now.Add(skew)) {
		return none, time.Time{}, errors.New("the ID token is not of this time; look at the clock of this machine")
	}
	if c.Email == "" || c.Verified != true {
		return none, time.Time{}, errors.New("the provider has no verified email for this account")
	}
	for _, name := range slices.Sorted(maps.Keys(p.Required)) {
		if got, ok := all[name].(string); !ok || got != p.Required[name] {
			return none, time.Time{}, fmt.Errorf("this account cannot be used here: the settings ask for one with %s = %q", name, p.Required[name])
		}
	}
	return identity.Person{Issuer: c.Issuer, Subject: c.Subject, Email: c.Email}, ends, nil
}

// audience is one name or a list of them.
type audience []string

func (a *audience) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(a))
}

func part(text string, into any) bool {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(text)
	return err == nil && json.Unmarshal(raw, into) == nil
}

// keys returns the provider's keys for RS256 that a token can mean.
func (p *Provider) keys(ctx context.Context, d discovery, kid string) ([]*rsa.PublicKey, error) {
	var set struct {
		Keys []struct {
			Type string `json:"kty"`
			Use  string `json:"use"`
			Alg  string `json:"alg"`
			ID   string `json:"kid"`
			N    string `json:"n"`
			E    string `json:"e"`
		} `json:"keys"`
	}
	if err := p.get(ctx, d.Keys, &set); err != nil {
		return nil, fmt.Errorf("the provider's keys: %w", err)
	}
	var out []*rsa.PublicKey
	for _, k := range set.Keys {
		if k.Type != "RSA" || k.Use != "" && k.Use != "sig" || k.Alg != "" && k.Alg != "RS256" || kid != "" && k.ID != kid {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 {
			continue
		}
		key := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if key.N.BitLen() < 2048 || key.N.BitLen() > 8192 || key.E < 3 {
			continue
		}
		out = append(out, key)
	}
	return out, nil
}
