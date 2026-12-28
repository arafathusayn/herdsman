// Package googleid checks the ID tokens of Google accounts for package people. It says
// who a token is about; whether they may come in is not decided here.
package googleid

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/idtoken"
)

const (
	// Issuer is the one spelling that people are kept under. Google uses two.
	Issuer      = "https://accounts.google.com"
	otherIssuer = "accounts.google.com"

	maxToken = 16 << 10
)

// Verifier implements people.Verifier for one OAuth client.
type Verifier struct {
	client, domain string
	keys           *Keys
	now            func() time.Time
}

// New makes a Verifier for tokens that are for this client and about an account of this
// Google Workspace domain. Several can share the keys.
func New(client, domain string, keys *Keys, now func() time.Time) (*Verifier, error) {
	if client == "" || domain == "" || domain != strings.ToLower(strings.TrimSpace(domain)) || keys == nil || now == nil {
		return nil, errors.New("googleid: the client, the domain in small letters, the keys and the clock are needed")
	}
	return &Verifier{client: client, domain: domain, keys: keys, now: now}, nil
}

// Verify implements people.Verifier.
func (v *Verifier) Verify(ctx context.Context, token string) (people.Proof, error) {
	bad := people.Refusal{Reason: people.BadProof}
	if len(token) > maxToken {
		return people.Proof{}, bad
	}
	parsed, ok := idtoken.Parse(token)
	if !ok || parsed.KeyID == "" {
		return people.Proof{}, bad
	}
	keys, err := v.keys.with(ctx, parsed.KeyID)
	if err != nil {
		return people.Proof{}, err
	}
	payload, ok := parsed.Payload(keys)
	if !ok {
		return people.Proof{}, bad
	}
	var c struct {
		Issuer   string           `json:"iss"`
		Subject  string           `json:"sub"`
		Audience idtoken.Audience `json:"aud"`
		Party    *string          `json:"azp"`
		Expires  float64          `json:"exp"`
		Issued   float64          `json:"iat"`
		Nonce    string           `json:"nonce"`
		Domain   string           `json:"hd"`
		Email    string           `json:"email"`
		Verified any              `json:"email_verified"`
	}
	if json.Unmarshal(payload, &c) != nil {
		return people.Proof{}, bad
	}
	switch {
	case c.Issuer != Issuer && c.Issuer != otherIssuer, c.Subject == "",
		!slices.Equal(c.Audience, idtoken.Audience{v.client}), // No other audience is trusted.
		c.Party != nil && *c.Party != v.client,
		!instant(c.Expires), !instant(c.Issued),
		c.Email == "", c.Verified != true && c.Verified != "true": // Google has sent both.
		return people.Proof{}, bad
	case c.Domain != v.domain:
		return people.Proof{}, people.Refusal{Reason: people.OtherDomain}
	}
	now, issued, expires := v.now(), time.Unix(int64(c.Issued), 0).UTC(), time.Unix(int64(c.Expires), 0).UTC()
	if !now.Before(expires.Add(people.Tolerance)) {
		return people.Proof{}, people.Refusal{Reason: people.Expired}
	}
	if issued.After(now.Add(people.Tolerance)) {
		// Google signed it, so it is our clock that is behind.
		return people.Proof{}, people.ErrClock
	}
	return people.Proof{Identity: people.Identity{Issuer: Issuer, Subject: c.Subject}, Email: c.Email, Client: v.client,
		Nonce: c.Nonce, Issued: issued, Expires: expires}, nil
}

// instant says whether a number can be a time.
func instant(seconds float64) bool { return seconds > 0 && seconds < 1<<40 }
