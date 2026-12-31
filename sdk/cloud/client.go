// Package cloud calls a Herdsman Cloud. It checks the address, keeps the person signed
// in, and tries again when a trouble can pass. It is a beta, as the contract is.
package cloud

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// worksOnce has the calls that use up what is in them. SignOut is not one: it succeeds
// when there is no session.
var worksOnce = map[string]bool{
	rpc.Path(cloudv1beta1.SessionServiceName, "Exchange"): true,
	rpc.Path(cloudv1beta1.SessionServiceName, "Renew"):    true,
	rpc.Path(cloudv1beta1.SessionServiceName, "Extend"):   true,
}

var (
	// ErrCredentials says that a client has nowhere to keep the session.
	ErrCredentials = errors.New("a client of a Cloud needs credentials")
	// ErrOtherAddress says that the Cloud calls itself by another address than the one
	// that was asked. A sign-in for one does not count at the other.
	ErrOtherAddress = errors.New("the Cloud says that it has another address")
)

// Options says which Cloud to call. Both the address and the credentials are needed.
type Options struct {
	Address     string
	Credentials Credentials
	// Base carries the requests. Nil is a transport of its own with the usual settings.
	Base http.RoundTripper
}

// Client calls one Cloud for one person. It is safe for several goroutines.
type Client struct {
	Discovery cloudv1beta1.DiscoveryService
	People    cloudv1beta1.PeopleService
	Projects  cloudv1beta1.ProjectService
	Usage     cloudv1beta1.UsageService
	// McpClients are the AI tools that an admin registers.
	McpClients cloudv1beta1.McpClientService

	address string
	open    cloudv1beta1.SessionService // without an access token
	me      cloudv1beta1.SessionService // with one, for WhoAmI
	signed  *http.Client                // carries every call that needs a person
	keeper  *keeper
}

// New prepares a client. It opens no connection.
func New(options Options) (*Client, error) {
	address, err := CanonicalAddress(options.Address)
	if err != nil {
		return nil, err
	}
	if options.Credentials == nil {
		return nil, ErrCredentials
	}
	base := options.Base
	if base == nil {
		own := http.DefaultTransport.(*http.Transport).Clone()
		own.ResponseHeaderTimeout = time.Minute
		base = own
	}
	// rpc.Transport makes an error of a redirect, so nothing is ever sent to where one
	// points. stay says the same to the http.Client, should that change.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	wire := &rpc.Transport{Base: base}
	open := &http.Client{Transport: &retrier{next: wire}, CheckRedirect: stay}
	session := cloudv1beta1.NewSessionServiceClient(open, address)
	keep := &keeper{address: address, credentials: options.Credentials, service: session, turn: make(chan struct{}, 1)}
	keep.turnOver()
	signed := &http.Client{Transport: &signer{keeper: keep, next: &retrier{next: &sender{next: wire}, changes: true}}, CheckRedirect: stay}
	// The generated clients encode a request before the signer sees it, so what the exported
	// services do first is to note whose call it is.
	return &Client{
		Discovery:  cloudv1beta1.NewDiscoveryServiceClient(open, address),
		People:     &people{cloudv1beta1.NewPeopleServiceClient(signed, address), keep},
		Projects:   &projects{cloudv1beta1.NewProjectServiceClient(signed, address), keep},
		Usage:      &usage{cloudv1beta1.NewUsageServiceClient(signed, address), keep},
		McpClients: &mcpClients{cloudv1beta1.NewMcpClientServiceClient(signed, address), keep},
		address:    address,
		open:       session,
		me:         cloudv1beta1.NewSessionServiceClient(signed, address),
		signed:     signed,
		keeper:     keep,
	}, nil
}

// Address is the Cloud's address in its one spelling.
func (c *Client) Address() string { return c.address }

// BeginSignIn says how to get a token of the identity provider, and gives the challenge
// that it has to be made for. See Nonce. It fails with ErrOtherAddress when the Cloud goes
// by another address, because it would refuse that token.
func (c *Client) BeginSignIn(ctx context.Context) (settings *cloudv1beta1.SignInSettings, challenge string, err error) {
	settings, begun, err := c.beginSignIn(ctx, false)
	return settings, begun.GetChallenge(), err
}

// BeginSignInWithSecret is BeginSignIn for a program that signs in at the identity provider
// itself. It also asks the Cloud for the client's secret, which is empty when the server was
// not given it. Send that secret to the provider alone, and only when the provider demands
// one. The answer keeps it out of what fmt, slog and encoding/json write.
func (c *Client) BeginSignInWithSecret(ctx context.Context) (*cloudv1beta1.SignInSettings, *cloudv1beta1.BeginSignInResponse, error) {
	return c.beginSignIn(ctx, true)
}

func (c *Client) beginSignIn(ctx context.Context, withSecret bool) (*cloudv1beta1.SignInSettings, *cloudv1beta1.BeginSignInResponse, error) {
	about, err := c.Discovery.Describe(ctx, &cloudv1beta1.DescribeRequest{})
	if err != nil {
		return nil, nil, err
	}
	if about.GetSignIn().GetIssuer() == "" || about.GetSignIn().GetClientId() == "" {
		return nil, nil, errAnswer
	}
	if about.GetAddress() != c.address {
		return nil, nil, ErrOtherAddress
	}
	req := &cloudv1beta1.BeginSignInRequest{}
	if withSecret {
		req.DesktopClientId = about.GetSignIn().GetClientId()
	}
	res, err := c.open.BeginSignIn(ctx, req)
	if err == nil && res.GetChallenge() == "" {
		err = errAnswer
	}
	return about.GetSignIn(), res, err
}

// Nonce is what the token of the identity provider has to have in it, so that it counts
// for this challenge at this Cloud alone. address is as CanonicalAddress gives it.
func Nonce(address, challenge string) string {
	sum := sha256.Sum256([]byte("herdsman cloud sign-in 1\n" + address + "\n" + challenge))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// SignIn takes the provider's token for a session and keeps it. computer is the random id
// that this computer made for itself, of 22 to 64 letters, digits, hyphens and underscores. A
// call that began before does not go on, neither as this person nor as the one before.
//
// Whoever was signed in before is signed out by this. Their session is ended at the Cloud
// after the new one is kept. That is tried now and not later, and its failure is no error:
// nobody has the tokens any more, and the session ends by itself 24 hours after its last
// proof at the latest.
//
// A sign-out that is not finished is finished first, or this fails. It also fails when the
// credentials cannot be read, because somebody can be in there. When the session cannot
// be kept, whoever was signed in before still is, and the new session is ended at the Cloud
// if that can be reached.
func (c *Client) SignIn(ctx context.Context, challenge, idToken, computer string) (*cloudv1beta1.Person, error) {
	k := c.keeper
	if err := k.lock(ctx); err != nil {
		return nil, err
	}
	defer k.unlock()
	if err := k.finish(ctx); err != nil {
		return nil, fmt.Errorf("an earlier sign-out is not finished: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewalLimit)
	defer cancel()
	before, err := k.read(ctx)
	if err != nil {
		return nil, err
	}
	var person *cloudv1beta1.Person
	s, err := k.fresh(ctx, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := c.open.Exchange(ctx, &cloudv1beta1.ExchangeRequest{Challenge: challenge, IdToken: idToken, ComputerId: computer})
		person = res.GetPerson()
		if err == nil && !IsID(person.GetId()) {
			err = errAnswer
		}
		return res.GetTokens(), person.GetId(), err
	})
	if err != nil {
		return nil, err
	}
	if err := k.credentials.Save(ctx, s); err != nil {
		// A keychain that hangs has used up the time, and nobody else will know this one.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewalLimit)
		defer cancel()
		_, ended := c.open.SignOut(ctx, &cloudv1beta1.SignOutRequest{RenewalToken: s.RenewalToken})
		return nil, errors.Join(&storeError{"the session could not be kept", err}, ended)
	}
	k.session, k.unsaved, k.notAgain = &s, false, time.Time{}
	k.turnOver()
	if before.RenewalToken != "" {
		_, _ = c.open.SignOut(ctx, &cloudv1beta1.SignOutRequest{RenewalToken: before.RenewalToken})
	}
	return person, nil
}

// Extend gives the session another 24 hours for a new token of the provider. When the
// Cloud refuses it, the session goes on to its old end.
func (c *Client) Extend(ctx context.Context, idToken string) error {
	ctx = c.keeper.enter(ctx)
	if err := c.keeper.lock(ctx); err != nil {
		return err
	}
	defer c.keeper.unlock()
	old, err := c.keeper.load(ctx)
	if err != nil {
		return err
	}
	_, err = c.keeper.rotate(ctx, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := c.open.Extend(ctx, &cloudv1beta1.ExtendRequest{RenewalToken: old.RenewalToken, IdToken: idToken})
		return res.GetTokens(), old.PersonID, err
	})
	return err
}

// WhoAmI says who is signed in, as the Cloud sees it.
func (c *Client) WhoAmI(ctx context.Context) (*cloudv1beta1.WhoAmIResponse, error) {
	res, err := c.me.WhoAmI(c.keeper.enter(ctx), &cloudv1beta1.WhoAmIRequest{})
	if err != nil {
		return nil, err
	}
	if now := res.GetServerTimeMs(); !IsID(res.GetPerson().GetId()) || now <= 0 || res.GetSessionEndsAtMs() <= now {
		return nil, errAnswer
	}
	return res, nil
}

// SignOut deletes the session here and tells the Cloud, the one also when the other fails.
//
// It is about whoever is signed in when it is called. When it has to wait and somebody
// signs in meanwhile, it fails with NotSignedIn and leaves them alone. When ctx ends while it
// waits, nothing is changed. Otherwise this client sends nothing for that person any more,
// also no repeat of a call that began before, whatever the error is. What is being handed to
// the network at that moment cannot be called back.
//
// With an error, either part can be missing. Later calls and SignIn try again what can still
// go well, as long as the program runs. A permanent refusal of the Cloud is reported only
// once. A later SignOut can still report that the deletion here failed, and its success does
// not say that the Cloud ended the session. What the keychain still has is good for a new program
// until the Cloud was told. What the Cloud did not end ends there by itself, 24 hours after
// the last proof at the latest.
func (c *Client) SignOut(ctx context.Context) error {
	k := c.keeper
	mine := k.now.Load()
	if err := k.lock(ctx); err != nil {
		return err
	}
	defer k.unlock()
	if !mine.over() {
		k.turnOver()
		k.leaving = true
	} else if k.session != nil && *k.session != (Session{}) {
		return Failure(NotSignedIn, "somebody has signed in since, and still is", nil)
	}
	return k.finish(ctx)
}

// NewOperation makes the operation_id of one change. The client sends it again by itself
// when it repeats a call. It does not repeat one whose answer broke off in the middle. A
// program that asks once more, also after a restart, uses the same id with the same
// request. ErrMayBeDone says when that is needed.
func NewOperation() string { return "op_" + strings.ToLower(rand.Text()) }
