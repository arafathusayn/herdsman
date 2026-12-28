// Package cloud calls a Herdsman Cloud. It checks the address, keeps the person signed
// in, and tries again when a trouble can pass. It is a beta, as the contract is.
package cloud

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// worksOnce has the calls with a challenge or a renewal token in them. They go out
// without an access token.
var worksOnce = map[string]bool{
	rpc.Path(cloudv1beta1.SessionServiceName, "Exchange"): true,
	rpc.Path(cloudv1beta1.SessionServiceName, "Renew"):    true,
	rpc.Path(cloudv1beta1.SessionServiceName, "Extend"):   true,
	rpc.Path(cloudv1beta1.SessionServiceName, "SignOut"):  true,
}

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

	address string
	open    cloudv1beta1.SessionService // without an access token
	signed  cloudv1beta1.SessionService
	keeper  *keeper
}

// New prepares a client. It opens no connection.
func New(options Options) (*Client, error) {
	address, err := CanonicalAddress(options.Address)
	if err != nil {
		return nil, err
	}
	base := options.Base
	if base == nil {
		own := http.DefaultTransport.(*http.Transport).Clone()
		own.ResponseHeaderTimeout = time.Minute
		base = own
	}
	// rpc.Transport makes an error of a redirect, so nothing is ever sent to where one
	// points.
	again := &retrier{next: &rpc.Transport{Base: base}}
	open := &http.Client{Transport: again}
	session := cloudv1beta1.NewSessionServiceClient(open, address)
	keep := &keeper{credentials: options.Credentials, service: session, turn: make(chan struct{}, 1)}
	signed := &http.Client{Transport: &signer{keeper: keep, next: again}}
	return &Client{
		Discovery: cloudv1beta1.NewDiscoveryServiceClient(open, address),
		People:    cloudv1beta1.NewPeopleServiceClient(signed, address),
		Projects:  cloudv1beta1.NewProjectServiceClient(signed, address),
		Usage:     cloudv1beta1.NewUsageServiceClient(signed, address),
		address:   address,
		open:      session,
		signed:    cloudv1beta1.NewSessionServiceClient(signed, address),
		keeper:    keep,
	}, nil
}

// Address is the Cloud's address in its one spelling.
func (c *Client) Address() string { return c.address }

// BeginSignIn gives the challenge that the identity provider's token has to be made for.
func (c *Client) BeginSignIn(ctx context.Context) (challenge string, err error) {
	res, err := c.open.BeginSignIn(ctx, &cloudv1beta1.BeginSignInRequest{})
	return res.GetChallenge(), err
}

// SignIn takes the provider's token for a session and keeps it. computer is the random id
// that this computer made for itself.
func (c *Client) SignIn(ctx context.Context, challenge, idToken, computer string) (*cloudv1beta1.Person, error) {
	if err := c.keeper.lock(ctx); err != nil {
		return nil, err
	}
	defer c.keeper.unlock()
	var person *cloudv1beta1.Person
	_, err := c.keeper.replace(ctx, Session{}, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := c.open.Exchange(ctx, &cloudv1beta1.ExchangeRequest{Challenge: challenge, IdToken: idToken, ComputerId: computer})
		person = res.GetPerson()
		return res.GetTokens(), person.GetId(), err
	})
	return person, err
}

// Extend gives the session another 24 hours for a new token of the provider. When the
// Cloud refuses it, the session goes on to its old end.
func (c *Client) Extend(ctx context.Context, idToken string) error {
	if err := c.keeper.lock(ctx); err != nil {
		return err
	}
	defer c.keeper.unlock()
	old, err := c.keeper.load(ctx)
	if err != nil {
		return err
	}
	if old.RenewalToken == "" {
		return Failure(NotSignedIn, "sign in to the Cloud first", nil)
	}
	_, err = c.keeper.replace(ctx, old, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := c.open.Extend(ctx, &cloudv1beta1.ExtendRequest{RenewalToken: old.RenewalToken, IdToken: idToken})
		return res.GetTokens(), old.PersonID, err
	})
	return err
}

// WhoAmI says who is signed in, as the Cloud sees it.
func (c *Client) WhoAmI(ctx context.Context) (*cloudv1beta1.WhoAmIResponse, error) {
	return c.signed.WhoAmI(ctx, &cloudv1beta1.WhoAmIRequest{})
}

// SignOut forgets the session here, and then tells the Cloud. When that fails, the person
// is signed out on this computer all the same.
func (c *Client) SignOut(ctx context.Context) error {
	if err := c.keeper.lock(ctx); err != nil {
		return err
	}
	defer c.keeper.unlock()
	old, err := c.keeper.load(ctx)
	if err != nil {
		return err
	}
	if err := c.keeper.save(ctx, Session{}); err != nil || old.RenewalToken == "" {
		return err
	}
	_, err = c.open.SignOut(ctx, &cloudv1beta1.SignOutRequest{RenewalToken: old.RenewalToken})
	return err
}

// NewOperation makes the operation_id of one change. The client sends it again by itself
// when it repeats a call. A program that asks once more later, also after a restart, uses
// the same id with the same request.
func NewOperation() string { return "op_" + strings.ToLower(rand.Text()) }
