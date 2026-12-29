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
// dial again for what comes next. Of Link this is true for WhoAmI alone, which also counts
// as reading something.
//
// The error of a change says that nothing was done when the Cloud has given it a code, or
// when it is a *rpc.NotRunningError or has the code rpc.FailedPrecondition,
// rpc.PermissionDenied or rpc.Unimplemented. After any other error nobody knows, and the
// same request with the same operation_id can go out again. That is also so after an
// earlier try of the caller with such an error, whatever the later one says.
type Cloud struct {
	// Link is the sign-in itself.
	Link daemonv1beta1.CloudLinkService
	// The others are the Cloud's own services. The Cloud decides what the person
	// may do.
	People   cloudv1beta1.PeopleService
	Projects cloudv1beta1.ProjectService
	// McpClients are the AI tools that an admin registers.
	McpClients cloudv1beta1.McpClientService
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
		Link:       daemonv1beta1.NewCloudLinkServiceClient(hc, base),
		People:     cloudv1beta1.NewPeopleServiceClient(hc, base),
		Projects:   cloudv1beta1.NewProjectServiceClient(hc, base),
		McpClients: cloudv1beta1.NewMcpClientServiceClient(hc, base),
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
	got := res.Header.Get(daemonv1beta1.HeaderCloudSignIn)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.name == "" {
		o.name = got
	}
	if got != "" && got != o.name { // Two first calls at once can be for two sign-ins.
		_ = res.Body.Close()
		return nil, rpc.Errorf(rpc.FailedPrecondition, "another sign-in has taken the place of this one meanwhile, so its answer is not given")
	}
	return res, nil
}

// IsCloudID says whether a text has the form of the ids that a Cloud gives to people,
// projects and repositories. No email address has it.
func IsCloudID(text string) bool { return cloud.IsID(text) }

// CloudRepository gives the one spelling of a repository's address that a Cloud takes, for
// what Git has as the address of a remote. No name and no password of a URL is in it, so
// call it before the address goes anywhere.
func CloudRepository(remote string) (string, error) { return cloud.CanonicalRepository(remote) }
