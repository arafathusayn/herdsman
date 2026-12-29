package googleid

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

const (
	// Both addresses are fixed. Nothing that a browser brings can name another one.
	signInAddress = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenAddress  = "https://oauth2.googleapis.com/token"

	maxCode       = 4 << 10
	maxAnswer     = 64 << 10
	redeemTimeout = 10 * time.Second
	// redeemAtOnce is how many codes are at Google at one time. The others wait. Anybody can
	// bring a code, so without a limit a stranger could make the Cloud open any number of
	// connections.
	redeemAtOnce = 8
)

// Site implements people.Site for the client of the installation that is for browsers.
type Site struct {
	*Verifier
	secret, redirect string
	client           http.Client
	turns            chan struct{}
}

// NewSite makes a Site. The verifier is for the same client as the secret. redirect is the
// one address that Google sends a browser back to.
func NewSite(v *Verifier, secret, redirect string, client http.Client) (*Site, error) {
	if v == nil || secret == "" || redirect == "" {
		return nil, errors.New("googleid: the verifier, the secret and the address to come back to are needed")
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Site{Verifier: v, secret: secret, redirect: redirect, client: client, turns: make(chan struct{}, redeemAtOnce)}, nil
}

// String keeps the secret out of a log.
func (*Site) String() string { return "googleid.Site" }

// GoString does the same for %#v.
func (*Site) GoString() string { return "googleid.Site" }

// Address implements people.Site. Google shows the choice of accounts each time, so that
// whoever comes to a shared computer does not come in as the one before.
func (s *Site) Address(q people.Question) string {
	sum := sha256.Sum256([]byte(q.Verifier))
	return signInAddress + "?" + url.Values{
		"client_id": {s.Verifier.client}, "redirect_uri": {s.redirect}, "response_type": {"code"}, "scope": {"openid email"},
		"state": {q.State}, "nonce": {q.Nonce}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"hd": {s.domain}, "prompt": {"select_account"},
	}.Encode()
}

// SetupError says that Google refused this client and not the person. Its text is one of a few
// words of the standard, and never a text from the answer.
type SetupError struct{ Word string }

func (e SetupError) Error() string { return "Google refused the client for browsers: " + e.Word }

// Is makes it a trouble that can pass, because the person can do nothing about it.
func (SetupError) Is(target error) bool { return target == people.ErrUnavailable }

var setupWords = []string{"invalid_client", "unauthorized_client", "redirect_uri_mismatch", "invalid_request", "unsupported_grant_type"}

// Redeem implements people.Site. The issuer is looked at first: a code of another provider
// must not go to Google. Google says that it always names itself.
func (s *Site) Redeem(ctx context.Context, back people.Back, verifier string) (string, error) {
	if back.Issuer != Issuer || back.Code == "" || len(back.Code) > maxCode {
		return "", people.Refusal{Reason: people.BadProof}
	}
	ctx, cancel := context.WithTimeout(ctx, redeemTimeout)
	defer cancel()
	select {
	case s.turns <- struct{}{}:
		defer func() { <-s.turns }()
	case <-ctx.Done():
		return "", people.ErrUnavailable
	}
	if ctx.Err() != nil { // Both can have been there at once.
		return "", people.ErrUnavailable
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {back.Code}, "code_verifier": {verifier}, "redirect_uri": {s.redirect},
		"client_id": {s.Verifier.client}, "client_secret": {s.secret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenAddress, strings.NewReader(form.Encode()))
	if err != nil {
		return "", people.ErrUnavailable
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return "", people.ErrUnavailable
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil || len(raw) > maxAnswer {
		return "", people.ErrUnavailable
	}
	return tokenOf(res.StatusCode, raw)
}

// tokenOf takes the ID token out of an answer. The access token of Google is not kept: the
// Cloud asks Google for nothing else.
func tokenOf(status int, raw []byte) (string, error) {
	var answer struct {
		Token string `json:"id_token"`
		Error string `json:"error"`
	}
	readable := json.Unmarshal(raw, &answer) == nil
	switch {
	case status == http.StatusOK && readable && answer.Token != "":
		return answer.Token, nil
	case status == http.StatusBadRequest && readable && answer.Error == "invalid_grant":
		return "", people.Refusal{Reason: people.BadProof}
	case status/100 == 4 && readable && slices.Contains(setupWords, answer.Error):
		return "", SetupError{answer.Error}
	}
	return "", people.ErrUnavailable
}
