package client

import (
	"net/http"
	"sync"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Cloud calls the Herdsman Cloud that the person of this installation is signed in to,
// through the daemon, which keeps the session. No program gets a token.
//
// One Cloud is for calls that belong together, such as those of one command. They are all
// for the sign-in that the first answer was for: when another one counts later, the daemon
// refuses the rest and nothing goes out. So read something before the first change, and
// dial again for what comes next.
type Cloud struct {
	// Link is the sign-in itself.
	Link daemonv1beta1.CloudLinkService
	// People and Projects are the Cloud's own services. The Cloud decides what the person
	// may do.
	People   cloudv1beta1.PeopleService
	Projects cloudv1beta1.ProjectService
}

// DialCloud prepares the calls. It opens no connection. done frees what it holds.
//
// It is a beta, as DialCloudLink is.
func DialCloud(options Options) (at Cloud, done func(), err error) {
	hc, transport, err := dial(options)
	if err != nil {
		return Cloud{}, nil, err
	}
	calls := hc.Transport.(*rpc.Transport) // dial makes no other.
	calls.Base = &oneSignIn{next: calls.Base}
	return Cloud{
		Link:     daemonv1beta1.NewCloudLinkServiceClient(hc, base),
		People:   cloudv1beta1.NewPeopleServiceClient(hc, base),
		Projects: cloudv1beta1.NewProjectServiceClient(hc, base),
	}, transport.CloseIdleConnections, nil
}

// oneSignIn names the sign-in of the first answer in every call after it.
type oneSignIn struct {
	next http.RoundTripper
	mu   sync.Mutex
	name string
}

// RoundTrip implements http.RoundTripper.
func (o *oneSignIn) RoundTrip(req *http.Request) (*http.Response, error) {
	o.mu.Lock()
	name := o.name
	o.mu.Unlock()
	if name != "" {
		req = req.Clone(req.Context())
		req.Header.Set(daemonv1beta1.HeaderCloudSignIn, name)
	}
	res, err := o.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.name == "" {
		o.name = res.Header.Get(daemonv1beta1.HeaderCloudSignIn)
	}
	return res, nil
}

// CloudRepository gives the one spelling of a repository's address that a Cloud takes, for
// what Git has as the address of a remote. No name and no password of a URL is in it, so
// call it before the address goes anywhere.
func CloudRepository(remote string) (string, error) { return cloud.CanonicalRepository(remote) }
