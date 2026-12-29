package oidc

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/idtoken"
)

// skew is how far apart the two clocks can be.
const skew = time.Minute

// errToken covers every ID token that is not right in its form or signature.
var errToken = errors.New("the ID token is not one of this provider for herdsman")

// check verifies an ID token (OpenID Connect Core 3.1.3.7) and returns whose it
// is and when it ends.
func (p *Provider) check(keys idtoken.KeySet, token, nonce string, refresh bool) (identity.Person, time.Time, error) {
	none := identity.Person{}
	parsed, ok := idtoken.Parse(token)
	if !ok {
		return none, time.Time{}, errToken
	}
	payload, ok := parsed.Payload(keys)
	if !ok {
		return none, time.Time{}, errToken
	}

	var c struct {
		Issuer   string           `json:"iss"`
		Subject  string           `json:"sub"`
		Audience idtoken.Audience `json:"aud"`
		Party    *string          `json:"azp"`
		Expires  float64          `json:"exp"`
		Issued   float64          `json:"iat"`
		Nonce    string           `json:"nonce"`
		Email    string           `json:"email"`
		Verified any              `json:"email_verified"`
	}
	all := map[string]any{}
	if json.Unmarshal(payload, &c) != nil || json.Unmarshal(payload, &all) != nil {
		return none, time.Time{}, errToken
	}
	if p.Google {
		if "https://"+c.Issuer == p.Issuer {
			c.Issuer = p.Issuer
		}
		if c.Verified == "true" {
			c.Verified = true
		}
	}
	now := p.Now()
	switch {
	case c.Issuer != p.Issuer, c.Subject == "", !slices.Equal(c.Audience, idtoken.Audience{p.ClientID}), // No other audience is trusted.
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
		// No value is in the error, which is logged: a claim can be an email.
		if got, ok := all[name].(string); !ok || got != p.Required[name] {
			return none, time.Time{}, fmt.Errorf("this account cannot be used here: it does not have what the settings ask for in %s", claimKey(name))
		}
	}
	return identity.Person{Issuer: c.Issuer, Subject: c.Subject, Email: c.Email}, ends, nil
}

// shownClaims are the claims whose names an error can have. Any other name is free text of
// the settings.
var shownClaims = []string{"email", "hd", "sub", "tid"}

func claimKey(name string) string {
	if slices.Contains(shownClaims, name) {
		return "required_claims." + name
	}
	return "required_claims"
}

func (p *Provider) keys(ctx context.Context, d discovery) (set idtoken.KeySet, err error) {
	if err := p.get(ctx, d.Keys, &set); err != nil {
		return set, fmt.Errorf("the provider's keys: %w", err)
	}
	return set, nil
}
