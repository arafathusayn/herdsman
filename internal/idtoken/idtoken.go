// Package idtoken checks that a token was signed by one of a provider's keys, with
// RS256 and nothing else. What the token says is for its caller to judge.
package idtoken

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"slices"
	"strings"
)

// Unverified is a token whose signature nobody has checked. It tells only which key
// it wants, and that is a hint from whoever sent it.
type Unverified struct {
	// KeyID is empty when the token names none.
	KeyID string

	signed, payload string
	signature       []byte
}

// Parse reads the form of a token in the compact way. It takes only RS256, and no
// token with a header that has to be understood.
func Parse(token string) (Unverified, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Unverified{}, false
	}
	var head struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		Crit []string `json:"crit"`
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if err != nil || json.Unmarshal(raw, &head) != nil || head.Alg != "RS256" || head.Crit != nil {
		return Unverified{}, false
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil {
		return Unverified{}, false
	}
	return Unverified{KeyID: head.Kid, signed: parts[0] + "." + parts[1], payload: parts[1], signature: signature}, true
}

// Payload is the JSON of the token, if one of the keys signed it.
func (u Unverified) Payload(keys KeySet) ([]byte, bool) {
	sum := sha256.Sum256([]byte(u.signed))
	if !slices.ContainsFunc(keys.of(u.KeyID), func(k *rsa.PublicKey) bool {
		return rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], u.signature) == nil
	}) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(u.payload)
	return raw, err == nil
}

// Audience is one name or a list of them.
type Audience []string

// UnmarshalJSON implements json.Unmarshaler.
func (a *Audience) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*a = Audience{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(a))
}

// KeySet is the keys of a provider, as it publishes them.
type KeySet struct {
	Keys []struct {
		Type string `json:"kty"`
		Use  string `json:"use"`
		Alg  string `json:"alg"`
		ID   string `json:"kid"`
		N    string `json:"n"`
		E    string `json:"e"`
	} `json:"keys"`
}

// Has says whether the set has a usable key with this id.
func (set KeySet) Has(kid string) bool { return kid != "" && len(set.of(kid)) > 0 }

// Empty says whether no key of the set can be used.
func (set KeySet) Empty() bool { return len(set.of("")) == 0 }

// of returns the keys for RS256 that a token can mean.
func (set KeySet) of(kid string) []*rsa.PublicKey {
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
	return out
}
