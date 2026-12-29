// Package cloudlinktest is a small Herdsman Cloud in the process of a test. It speaks the
// contract and keeps its rules for sessions, and it checks no signature.
package cloudlinktest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Cloud serves as a handler, or as the transport of a client.
type Cloud struct {
	Address string
	SignInSettings
	// ClientSecret is what whoever names ClientID gets at the beginning of a sign-in. With ""
	// it is a Cloud that was not given one, or that is older than this.
	ClientSecret string
	Now          func() time.Time
	// Challenged hears of each challenge, with the context of the call. It can be nil.
	Challenged func(ctx context.Context, challenge string)

	mu         sync.Mutex
	made       int
	challenges map[string]bool
	sessions   []*session
	calls      []string
	named      []string
	down       bool
	refused    string
	forgets    string
	code       cloud.Code
	words      string
	stall      string
	stalls     string
}

// SignInSettings are what the Cloud says about its provider.
type SignInSettings struct{ Issuer, ClientID, Domain string }

type session struct {
	subject, email, nonce string
	computer              string
	access, renewal       string
	used                  []string // renewal tokens of before
	accessEnds, ends      time.Time
	issued                time.Time
	over                  bool
}

// Down makes the Cloud unreachable, or reachable again.
func (c *Cloud) Down(down bool) { c.mu.Lock(); c.down = down; c.mu.Unlock() }

// Refuse makes the Cloud take no proof of this person.
func (c *Cloud) Refuse(subject string) { c.mu.Lock(); c.refused = subject; c.mu.Unlock() }

// The ways in which a Cloud does not answer.
const (
	Silent = "it takes the request and says nothing"
	Half   = "it begins an answer and does not end it"
	Lost   = "the packets are lost"
	// Late answers after 20 seconds, whether the client waits or not.
	Late = "the answer is late"
)

// Stall makes the Cloud not answer this method, or none with method "", for a client that has
// it as its transport. With how "" it answers again.
func (c *Cloud) Stall(how, method string) {
	c.mu.Lock()
	c.stall, c.stalls = how, method
	c.mu.Unlock()
}

// endless is the rest of an answer that does not come.
type endless struct{ ctx context.Context }

func (e endless) Read([]byte) (int, error) { <-e.ctx.Done(); return 0, e.ctx.Err() }
func (endless) Close() error               { return nil }

// Forget makes the Cloud unable to do this method, or with "" able to do all again.
func (c *Cloud) Forget(method string) { c.mu.Lock(); c.forgets = method; c.mu.Unlock() }

// Say makes the Cloud refuse each call with a code and these words, or none with "".
func (c *Cloud) Say(code cloud.Code, words string) {
	c.mu.Lock()
	c.code, c.words = code, words
	c.mu.Unlock()
}

// Calls are the methods that were called, in order.
func (c *Cloud) Calls() []string { c.mu.Lock(); defer c.mu.Unlock(); return slices.Clone(c.calls) }

// Named are the clients whose secret each sign-in asked for, in order, with "" for none.
func (c *Cloud) Named() []string { c.mu.Lock(); defer c.mu.Unlock(); return slices.Clone(c.named) }

// Open lists who has a session that has not ended, in the order of their sign-ins.
func (c *Cloud) Open() (emails []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.sessions {
		if !s.over && c.Now().Before(s.ends) {
			emails = append(emails, s.email)
		}
	}
	return emails
}

// Secrets are all tokens and challenges that the Cloud ever made.
func (c *Cloud) Secrets() (all []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.made {
		all = append(all, secret(i+1))
	}
	return all
}

// PersonID is the id of whoever signs in with a subject. An id never looks like an email.
func PersonID(subject string) string { return "person-" + strings.ReplaceAll(subject, "@", "-at-") }

func secret(n int) string { return fmt.Sprintf("cloud-secret-%d-end", n) }

func (c *Cloud) secret() string { c.made++; return secret(c.made) }

// RoundTrip implements http.RoundTripper.
func (c *Cloud) RoundTrip(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	down, stall := c.down, c.stall
	if c.stalls != "" && c.stalls != method(req) {
		stall = ""
	}
	c.mu.Unlock()
	switch stall {
	case Silent:
		<-req.Context().Done()
		return nil, req.Context().Err()
	case Half:
		return &http.Response{StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{"Content-Type": {"application/proto"}},
			ContentLength: 100, Body: endless{req.Context()}, Request: req}, nil
	case Lost:
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(30 * time.Second):
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		}
	}
	if down {
		return nil, fmt.Errorf("the Cloud is down")
	}
	if at := req.URL.Scheme + "://" + req.URL.Host; at != c.Address {
		return nil, fmt.Errorf("%s is not this Cloud", at)
	}
	w := httptest.NewRecorder()
	c.ServeHTTP(w, req)
	if stall == Late {
		select {
		case <-req.Context().Done():
		case <-time.After(20 * time.Second):
		}
	}
	return w.Result(), req.Context().Err()
}

func method(req *http.Request) string {
	return req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:]
}

type bearer struct{}

// ServeHTTP implements http.Handler.
func (c *Cloud) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		rpc.WriteError(w, cloud.Failure(cloud.Unavailable, "down", nil))
		return
	}
	method := method(req)
	c.calls = append(c.calls, method)
	if c.code != "" {
		rpc.WriteError(w, cloud.Failure(c.code, c.words, nil))
		return
	}
	if c.forgets == method {
		rpc.WriteError(w, cloud.Failure(cloud.Unavailable, "not now", nil))
		return
	}
	req = req.WithContext(context.WithValue(req.Context(), bearer{}, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")))
	mux := http.NewServeMux()
	mux.Handle(rpc.BasePath+cloudv1beta1.DiscoveryServiceName+"/", cloudv1beta1.NewDiscoveryServiceHandler(c))
	mux.Handle(rpc.BasePath+cloudv1beta1.SessionServiceName+"/", cloudv1beta1.NewSessionServiceHandler(c))
	mux.ServeHTTP(w, req)
}

// Describe implements DiscoveryService.
func (c *Cloud) Describe(context.Context, *cloudv1beta1.DescribeRequest) (*cloudv1beta1.DescribeResponse, error) {
	return &cloudv1beta1.DescribeResponse{Address: c.Address, SignIn: &cloudv1beta1.SignInSettings{Issuer: c.Issuer, ClientId: c.ClientID, Domain: c.Domain}}, nil
}

// BeginSignIn implements SessionService.
func (c *Cloud) BeginSignIn(ctx context.Context, req *cloudv1beta1.BeginSignInRequest) (*cloudv1beta1.BeginSignInResponse, error) {
	challenge := c.secret()
	if c.challenges == nil {
		c.challenges = map[string]bool{}
	}
	c.challenges[challenge] = true
	if c.Challenged != nil {
		c.Challenged(ctx, challenge)
	}
	res := &cloudv1beta1.BeginSignInResponse{Challenge: challenge}
	if c.named = append(c.named, req.GetDesktopClientId()); req.GetDesktopClientId() == c.ClientID {
		res.ClientSecret = c.ClientSecret
	}
	return res, nil
}

type claims struct {
	Subject string `json:"sub"`
	Email   string `json:"email"`
	Nonce   string `json:"nonce"`
	Issued  int64  `json:"iat"`
}

// Token is an ID token without a signature, for tests that have no provider.
func Token(subject, nonce string, issued time.Time) string {
	raw, _ := json.Marshal(claims{Subject: subject, Email: subject, Nonce: nonce, Issued: issued.Unix()})
	return "e30." + base64.RawURLEncoding.EncodeToString(raw) + ".none"
}

func read(token string) (got claims) {
	parts := strings.Split(token, ".")
	if len(parts) == 3 {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		_ = json.Unmarshal(raw, &got)
	}
	return got
}

func (c *Cloud) tokens(s *session) *cloudv1beta1.Tokens {
	now := c.Now()
	s.used = append(s.used, s.renewal)
	s.access, s.renewal, s.accessEnds = c.secret(), c.secret(), now.Add(5*time.Minute)
	if s.ends.Before(s.accessEnds) {
		s.accessEnds = s.ends
	}
	return &cloudv1beta1.Tokens{AccessToken: s.access, RenewalToken: s.renewal, AccessEndsAtMs: s.accessEnds.UnixMilli(), SessionEndsAtMs: s.ends.UnixMilli(), ServerTimeMs: now.UnixMilli()}
}

// Exchange implements SessionService.
func (c *Cloud) Exchange(_ context.Context, req *cloudv1beta1.ExchangeRequest) (*cloudv1beta1.ExchangeResponse, error) {
	proof := read(req.GetIdToken())
	fresh := c.challenges[req.GetChallenge()]
	delete(c.challenges, req.GetChallenge())
	if n := len(req.GetComputerId()); !fresh || proof.Subject == "" || proof.Subject == c.refused || proof.Nonce != cloud.Nonce(c.Address, req.GetChallenge()) || n < 22 || n > 64 {
		return nil, cloud.Failure(cloud.ProofRefused, "the proof is refused", nil)
	}
	issued := time.Unix(proof.Issued, 0)
	s := &session{computer: req.GetComputerId(), subject: proof.Subject, email: proof.Email, nonce: proof.Nonce, issued: issued, ends: issued.Add(24 * time.Hour)}
	c.sessions = append(c.sessions, s)
	return &cloudv1beta1.ExchangeResponse{Tokens: c.tokens(s), Person: &cloudv1beta1.Person{Id: PersonID(s.subject), Email: s.email}}, nil
}

// use finds the session of a renewal token. A second use ends it.
func (c *Cloud) use(token string) (*session, error) {
	for _, s := range c.sessions {
		if slices.Contains(s.used, token) {
			s.over = true
		}
		if s.renewal == token && !s.over && c.Now().Before(s.ends) {
			return s, nil
		}
	}
	return nil, cloud.Failure(cloud.NotSignedIn, "sign in again", nil)
}

// Renew implements SessionService.
func (c *Cloud) Renew(_ context.Context, req *cloudv1beta1.RenewRequest) (*cloudv1beta1.RenewResponse, error) {
	s, err := c.use(req.GetRenewalToken())
	if err != nil {
		return nil, err
	}
	return &cloudv1beta1.RenewResponse{Tokens: c.tokens(s)}, nil
}

// Extend implements SessionService.
func (c *Cloud) Extend(_ context.Context, req *cloudv1beta1.ExtendRequest) (*cloudv1beta1.ExtendResponse, error) {
	s, err := c.use(req.GetRenewalToken())
	if err != nil {
		return nil, err
	}
	proof := read(req.GetIdToken())
	issued := time.Unix(proof.Issued, 0)
	if proof.Subject != s.subject || proof.Subject == c.refused || proof.Nonce != "" && proof.Nonce != s.nonce || !issued.After(s.issued) || c.Now().Sub(issued) > 5*time.Minute {
		return nil, cloud.Failure(cloud.ProofRefused, "the proof is refused", nil)
	}
	s.issued, s.ends = issued, issued.Add(24*time.Hour)
	return &cloudv1beta1.ExtendResponse{Tokens: c.tokens(s)}, nil
}

// SignOut implements SessionService.
func (c *Cloud) SignOut(_ context.Context, req *cloudv1beta1.SignOutRequest) (*cloudv1beta1.SignOutResponse, error) {
	if s, err := c.use(req.GetRenewalToken()); err == nil {
		s.over = true
	}
	return &cloudv1beta1.SignOutResponse{}, nil
}

// WhoAmI implements SessionService.
func (c *Cloud) WhoAmI(ctx context.Context, _ *cloudv1beta1.WhoAmIRequest) (*cloudv1beta1.WhoAmIResponse, error) {
	token, _ := ctx.Value(bearer{}).(string)
	for _, s := range c.sessions {
		if token != "" && s.access == token && !s.over && c.Now().Before(s.accessEnds) {
			return &cloudv1beta1.WhoAmIResponse{Person: &cloudv1beta1.Person{Id: PersonID(s.subject), Email: s.email}, SessionEndsAtMs: s.ends.UnixMilli(), ServerTimeMs: c.Now().UnixMilli()}, nil
		}
	}
	return nil, cloud.Failure(cloud.NotSignedIn, "sign in again", nil)
}
