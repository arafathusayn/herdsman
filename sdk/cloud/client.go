// Package cloud calls a Herdsman Cloud. It checks the address, keeps the person signed
// in, and tries again when a trouble can pass. It is a beta, as the contract is.
package cloud

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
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
	again := &retrier{next: &rpc.Transport{Base: base}}
	open := &http.Client{Transport: again, CheckRedirect: stay}
	session := cloudv1beta1.NewSessionServiceClient(open, address)
	keep := &keeper{address: address, credentials: options.Credentials, service: session, turn: make(chan struct{}, 1)}
	signed := &http.Client{Transport: &signer{keeper: keep, next: again}, CheckRedirect: stay}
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

// BeginSignIn says how to get a token of the identity provider, and gives the challenge
// that it has to be made for. See Nonce. It fails with ErrOtherAddress when the Cloud goes
// by another address, because it would refuse that token.
func (c *Client) BeginSignIn(ctx context.Context) (settings *cloudv1beta1.SignInSettings, challenge string, err error) {
	about, err := c.Discovery.Describe(ctx, &cloudv1beta1.DescribeRequest{})
	if err != nil {
		return nil, "", err
	}
	if about.GetSignIn().GetIssuer() == "" || about.GetSignIn().GetClientId() == "" {
		return nil, "", errAnswer
	}
	if about.GetAddress() != c.address {
		return nil, "", ErrOtherAddress
	}
	res, err := c.open.BeginSignIn(ctx, &cloudv1beta1.BeginSignInRequest{})
	if err == nil && res.GetChallenge() == "" {
		err = errAnswer
	}
	return about.GetSignIn(), res.GetChallenge(), err
}

// Nonce is what the token of the identity provider has to have in it, so that it counts
// for this challenge at this Cloud alone. address is as CanonicalAddress gives it.
func Nonce(address, challenge string) string {
	sum := sha256.Sum256([]byte("herdsman cloud sign-in 1\n" + address + "\n" + challenge))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// SignIn takes the provider's token for a session and keeps it. computer is the random id
// that this computer made for itself, of 22 to 64 letters, digits, hyphens and underscores. A
// call that began before does not go on as this person.
func (c *Client) SignIn(ctx context.Context, challenge, idToken, computer string) (*cloudv1beta1.Person, error) {
	if err := c.keeper.lock(ctx); err != nil {
		return nil, err
	}
	defer c.keeper.unlock()
	var person *cloudv1beta1.Person
	s, err := c.keeper.replace(ctx, Session{}, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := c.open.Exchange(ctx, &cloudv1beta1.ExchangeRequest{Challenge: challenge, IdToken: idToken, ComputerId: computer})
		person = res.GetPerson()
		return res.GetTokens(), person.GetId(), err
	})
	if s == (Session{}) {
		return nil, err
	}
	c.keeper.signIns.Add(1)
	c.keeper.leaving = false
	return person, err
}

// Extend gives the session another 24 hours for a new token of the provider. When the
// Cloud refuses it, the session goes on to its old end.
func (c *Client) Extend(ctx context.Context, idToken string) error {
	began := c.keeper.signIns.Load()
	if err := c.keeper.lock(ctx); err != nil {
		return err
	}
	defer c.keeper.unlock()
	old, err := c.keeper.load(ctx, began)
	if err != nil {
		return err
	}
	_, err = c.keeper.replace(ctx, old, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := c.open.Extend(ctx, &cloudv1beta1.ExtendRequest{RenewalToken: old.RenewalToken, IdToken: idToken})
		return res.GetTokens(), old.PersonID, err
	})
	return err
}

// WhoAmI says who is signed in, as the Cloud sees it.
func (c *Client) WhoAmI(ctx context.Context) (*cloudv1beta1.WhoAmIResponse, error) {
	res, err := c.signed.WhoAmI(ctx, &cloudv1beta1.WhoAmIRequest{})
	if err == nil && res.GetPerson().GetId() == "" {
		return nil, errAnswer
	}
	return res, err
}

// SignOut forgets the session here and tells the Cloud, the one also when the other fails.
// From then on this client is signed out, whatever the error is. What the keychain did not
// do is done with the next call. When the program ends before that, the keychain still has
// the session, and it is no use any more if the Cloud was told.
func (c *Client) SignOut(ctx context.Context) error {
	if err := c.keeper.lock(ctx); err != nil {
		return err
	}
	defer c.keeper.unlock()
	return c.keeper.leave(ctx)
}

// NewOperation makes the operation_id of one change. The client sends it again by itself
// when it repeats a call. It does not repeat one whose answer broke off in the middle. A
// program that asks once more, also after a restart, uses the same id with the same
// request.
func NewOperation() string { return "op_" + strings.ToLower(rand.Text()) }
