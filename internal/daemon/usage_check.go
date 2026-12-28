package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// addressWait is how long an address has for a test, with the time for the token.
const addressWait = 15 * time.Second

// notAgreedError is an address that the person's yes does not name.
type notAgreedError struct{ service string }

func (e notAgreedError) Error() string {
	return "the person said yes to other addresses than this one, so it gets no token for a test"
}

// Check implements UsageService. Every address is tested beside the others, so one
// that does not answer holds up none.
func (s usageRPC) Check(ctx context.Context, req *daemonv1.UsageServiceCheckRequest) (*daemonv1.UsageServiceCheckResponse, error) {
	d := s.d
	if req.GetTestAddresses() && fromBrowser(ctx) {
		return nil, rpc.Errorf(rpc.PermissionDenied, "the addresses are tested from a terminal of this machine: herdsman usage doctor")
	}
	// Status applies the settings as they are now, and knows most of it.
	now, err := s.Status(ctx, &daemonv1.UsageServiceStatusRequest{})
	if err != nil {
		return nil, err
	}
	res := &daemonv1.UsageServiceCheckResponse{Enabled: now.GetEnabled(), Problem: now.GetProblem()}
	d.usage.mu.Lock()
	if d.usage.server != nil {
		res.ReceiverPort = int32(d.usage.server.Port())
	}
	res.PortTaken = d.usage.taken && res.GetEnabled()
	d.usage.mu.Unlock()
	set, err := d.usageOrgs()
	if err != nil {
		return nil, authFailure(err)
	}
	var testing sync.WaitGroup
	for _, o := range now.GetOrgs() {
		org := &daemonv1.UsageOrgCheck{Org: o.GetOrg(), SignIn: o.GetSignIn()}
		org.Unchecked = !d.cfg.Inspect && now.GetEnabled() && o.GetSignIn() == "signed_in" && !d.signInChecked(o.GetOrg())
		if err := d.ops.Read(func(c store.Conn) error {
			held, found, err := store.ReadUsagePerson(c, o.GetOrg())
			if err != nil {
				return err
			}
			p, broken := d.providerOf(set[o.GetOrg()])
			org.OtherSettings = found && !held.Ended && broken == nil && held.Client != p.Client()
			for _, a := range o.GetAddresses() {
				since, err := outbox.New(c, o.GetOrg()).WaitingSince(a.GetAddress())
				if err != nil {
					return err
				}
				org.Addresses = append(org.Addresses, &daemonv1.UsageAddressCheck{Address: a.GetAddress(), Waiting: a.GetWaiting(), WaitingSince: unixOrZero(since),
					Refused: a.GetRefused(), LastRefusal: a.GetLastRefusal()})
			}
			return nil
		}); err != nil {
			return nil, authFailure(err)
		}
		res.Orgs = append(res.Orgs, org)
		if !req.GetTestAddresses() {
			continue
		}
		for _, a := range org.Addresses {
			testing.Go(func() { d.testAddress(ctx, send.Name{Org: org.GetOrg(), Endpoint: a.GetAddress()}, a) })
		}
	}
	testing.Wait()
	return res, nil
}

// testAddress asks one address, and notes how that went.
func (d *Daemon) testAddress(ctx context.Context, name send.Name, out *daemonv1.UsageAddressCheck) {
	ctx, cancel := context.WithTimeout(ctx, addressWait)
	defer cancel()
	err := d.usage.senders.Test(ctx, name, func() (usage.Person, error) { return d.mayTest(name) })
	if err == nil {
		out.Result = "ok"
		return
	}
	out.Detail = err.Error()
	if not, ok := errors.AsType[notAgreedError](err); ok {
		out.Result, out.Service = "not_agreed", not.service
		return
	}
	switch send.FixOf(err) {
	case send.FixSignIn:
		out.Result = "sign_in"
	case send.FixAccess:
		out.Result = "access"
	case send.FixAddress:
		out.Result = "address"
	case send.FixCertificate:
		out.Result = "certificate"
	case send.FixConnection:
		out.Result = "connection"
	case send.FixLater:
		out.Result = "later"
	default:
		out.Result = "off"
	}
}

// mayTest says whose token may go to an address for a test. It is the rule for a
// report, looked at as late: the settings as they are now send reports of that person
// there. When the person ever said yes to addresses, it has to be one of those too.
func (d *Daemon) mayTest(name send.Name) (usage.Person, error) {
	if !d.reportsGoTo(name) {
		return usage.Person{}, send.ErrOff
	}
	d.usage.mu.Lock()
	who := d.usage.sending[name]
	d.usage.mu.Unlock()
	err := d.ops.Read(func(c store.Conn) error {
		return c.Tx(func(tx store.Conn) error {
			held, found, err := store.ReadUsagePerson(tx, name.Org)
			switch {
			case err != nil:
				return err
			case !found || held.Ended || who != usage.Person{Issuer: held.Issuer, Subject: held.Subject}:
				return send.ErrChanged
			}
			agreed, _, err := outbox.New(tx, name.Org).Consents()
			if err != nil {
				return err
			}
			if service, not := usage.NotAgreed(agreed, name.Endpoint); not {
				return notAgreedError{service}
			}
			return nil
		})
	})
	if err != nil {
		return usage.Person{}, err
	}
	return who, nil
}
