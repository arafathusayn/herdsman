package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

type usageRPC struct{ d *Daemon }

// chosen are the sign-ins of one organisation, or of all without a name.
func (s usageRPC) chosen(org string) ([]*daemonv1.AuthSignIn, map[string]*configv1.UsageOrg, error) {
	list, set, err := s.d.listSignIns()
	if err != nil {
		return nil, nil, authFailure(err)
	}
	if org == "" {
		return list, set, nil
	}
	list = slices.DeleteFunc(list, func(one *daemonv1.AuthSignIn) bool { return one.GetOrg() != org })
	if len(list) == 0 {
		return nil, nil, rpc.Errorf(rpc.NotFound, "no organisation of that name is set up; look with herdsman usage status")
	}
	return list, set, nil
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// Status implements UsageService.
func (s usageRPC) Status(_ context.Context, req *daemonv1.UsageServiceStatusRequest) (*daemonv1.UsageServiceStatusResponse, error) {
	d, res := s.d, &daemonv1.UsageServiceStatusResponse{}
	if d.cfg.Usage == nil {
		return res, nil
	}
	read := usageRead{}
	if d.cfg.Inspect {
		read = d.readUsage()
	} else {
		read = d.followChanges() // Or the addresses would be others than the senders have.
	}
	if read.err != nil {
		return nil, authFailure(fmt.Errorf("the settings cannot be read: %w", read.err))
	}
	res.Enabled = read.settings.GetEnabled()
	list, set, err := s.chosen(req.GetOrg())
	if err != nil {
		return nil, err
	}
	states, err := d.usage.senders.States()
	if err != nil {
		return nil, authFailure(err)
	}
	going := map[send.Name]send.State{}
	for _, state := range states {
		going[state.Name] = state
	}
	d.usage.mu.Lock()
	if res.Enabled {
		res.Problem = d.usage.problem
	}
	d.usage.mu.Unlock()
	for _, one := range list {
		name := one.GetOrg()
		org := &daemonv1.UsageOrgStatus{Org: name, SignIn: one.GetState(), Email: one.GetEmail(), Services: set[name].GetServices()}
		if err := d.ops.Read(func(c store.Conn) error {
			box := outbox.New(c, name)
			readings, err := box.Readings(d.now())
			if err != nil {
				return err
			}
			for _, r := range readings {
				org.Limits = append(org.Limits, &daemonv1.UsageLimitReading{Service: r.Service, Plan: r.Plan, Limit: r.Limit, WindowSeconds: int64(r.Window / time.Second),
					UsedPercent: r.Percent, ResetsAt: unixOrZero(r.ResetsAt), ObservedAt: unixOrZero(r.Hour)})
			}
			agreed, signIn, err := box.Consents()
			if err != nil {
				return err
			}
			endpoints := set[name].GetEndpoints()
			for _, yes := range agreed {
				reached := len(yes.Reaches(signIn, endpoints))
				if reached > 0 {
					org.Personal = append(org.Personal, yes.Service)
				}
				if reached < len(endpoints) && slices.Contains(org.Services, yes.Service) {
					org.PersonalUnconfirmed = append(org.PersonalUnconfirmed, yes.Service)
				}
			}
			if signIn != "" {
				org.Revision = usage.Revision(signIn, endpoints)
			}
			for _, endpoint := range set[name].GetEndpoints() {
				at := send.Name{Org: name, Endpoint: endpoint}
				waiting, err := store.CountUsageEvents(c, store.UsageQueue(at))
				if err != nil {
					return err
				}
				unchecked := !d.cfg.Inspect && res.Enabled && one.GetState() == "signed_in" && !d.signInChecked(name)
				address := addressStatus(at, going, unchecked)
				address.Waiting = int64(waiting)
				org.Addresses = append(org.Addresses, address)
			}
			return nil
		}); err != nil {
			return nil, authFailure(err)
		}
		res.Orgs = append(res.Orgs, org)
	}
	return res, nil
}

// addressStatus says how the reports to an address go. unchecked is whether they wait
// for the keychain.
func addressStatus(at send.Name, going map[send.Name]send.State, unchecked bool) *daemonv1.UsageAddressStatus {
	state, sent := going[at]
	out := &daemonv1.UsageAddressStatus{Address: at.Endpoint, LastSuccess: unixOrZero(state.LastSuccess), Problem: state.Problem, Stopped: state.Stopped,
		Refused: int64(state.Refused), LastRefusal: state.LastRefusal}
	switch {
	case !sent && unchecked:
		out.Problem = "the sign-in was not compared with the keychain yet"
		out.Advice = "unlock the keychain if it is locked; herdsman tries again by itself"
	case state.Problem == "":
	case state.Fix == send.FixSignIn:
		out.Advice = "sign in again with: herdsman auth login --org " + at.Org
	case state.Fix == send.FixAccess:
		out.Advice = "ask who runs the address to let you report; if it worked before, sign in again with: herdsman auth login --org " + at.Org
	case state.Fix == send.FixAddress:
		out.Advice = "look whether usage.orgs." + at.Org + ".endpoints has the right address"
	default:
		out.Advice = "nothing to do; herdsman tries again by itself"
	}
	return out
}

// reportsPerPage keeps an answer far below the largest one that is allowed.
const reportsPerPage = 500

// Show implements UsageService. A page names the organisation and the event that it
// comes after.
func (s usageRPC) Show(_ context.Context, req *daemonv1.UsageServiceShowRequest) (*daemonv1.UsageServiceShowResponse, error) {
	res := &daemonv1.UsageServiceShowResponse{}
	if s.d.cfg.Usage == nil {
		return res, nil
	}
	list, _, err := s.chosen(req.GetOrg())
	if err != nil {
		return nil, err
	}
	var from struct {
		Org   string `json:"org"`
		After int64  `json:"after"`
	}
	if page := req.GetPage(); page != "" && json.Unmarshal([]byte(page), &from) != nil {
		return nil, rpc.Errorf(rpc.InvalidArgument, "the page is not one that this service gave")
	}
	for _, one := range list { // They are in the order of their names.
		org, after := one.GetOrg(), int64(0)
		if org < from.Org {
			continue
		}
		if org == from.Org {
			after = from.After
		}
		var events []store.StoredUsageEvent
		if err := s.d.ops.Read(func(c store.Conn) (err error) {
			events, err = store.WaitingUsageEvents(c, org, after, reportsPerPage-len(res.Reports)+1)
			return err
		}); err != nil {
			return nil, authFailure(err)
		}
		for _, e := range events {
			if len(res.Reports) == reportsPerPage {
				next, _ := json.Marshal(from) // It holds a text and a number.
				res.NextPage = string(next)
				return res, nil
			}
			from.Org, from.After = org, e.Seq
			var body struct {
				Name       string          `json:"name"`
				Time       string          `json:"time"`
				Attributes json.RawMessage `json:"attributes"`
			}
			if err := json.Unmarshal(e.Body, &body); err != nil {
				return nil, authFailure(errors.New("the report " + strconv.FormatInt(e.Seq, 10) + " cannot be read"))
			}
			res.Reports = append(res.Reports, &daemonv1.UsageReport{Org: org, Address: e.Queue.Endpoint, Name: body.Name, Time: body.Time, AttributesJson: string(body.Attributes)})
		}
	}
	return res, nil
}

// ownSwitch refuses a caller that may not switch the reports about the person's own
// account. No agent may, and nobody of whom that is not known. Only a person's
// terminal switches them on, because that sends more; a script of theirs without one
// can switch them off. The kernel and the process table say who calls.
func (d *Daemon) ownSwitch(ctx context.Context, on bool) error {
	pid, err := peerPID(ctx)
	if err != nil {
		return err
	}
	caller, err := (&routeService{d: d}).verifiedCaller(ctx, &daemonv1.UpCaller{Pid: int64(pid)})
	if err != nil {
		return err
	}
	from := ""
	switch {
	case caller.Execution != "":
		from = "execution " + caller.Execution + ", an agent"
	case caller.HarnessAncestor != "":
		from = caller.HarnessAncestor + ", an agent"
	case caller.CoreCommand != "":
		from = "a herdr-core terminal that was started with the command " + caller.CoreCommand
	case caller.Unread != 0:
		from = "below process " + strconv.Itoa(caller.Unread) + ", which cannot be read, so an agent there would go unseen"
	}
	// On asks for all of it and more, where a test can stand in for the person.
	if from != "" && (!on || caller.Execution != "") {
		return rpc.Errorf(rpc.PermissionDenied, "only a person changes it, and this request comes from %s", from)
	}
	if !on {
		return nil
	}
	person := d.cfg.Core.Person
	if person == nil {
		person = route.VerifyPerson
	}
	if err := person(caller); err != nil {
		return rpc.Errorf(rpc.PermissionDenied, "only a person at a terminal of this machine switches it on, outside of every agent: herdsman usage personal on")
	}
	return nil
}

// reported says whether a service is in the settings of these organisations, or
// still switched on from settings of before.
func (s usageRPC) reported(list []*daemonv1.AuthSignIn, set map[string]*configv1.UsageOrg, service string) (known bool, err error) {
	for _, one := range list {
		if slices.Contains(set[one.GetOrg()].GetServices(), service) {
			return true, nil
		}
		if err := s.d.ops.Read(func(c store.Conn) error {
			agreed, _, err := outbox.New(c, one.GetOrg()).Consents()
			known = known || slices.ContainsFunc(agreed, func(yes usage.Consent) bool { return yes.Service == service })
			return err
		}); err != nil {
			return false, err
		}
	}
	return known, nil
}

// SetPersonal implements UsageService.
func (s usageRPC) SetPersonal(ctx context.Context, req *daemonv1.UsageServiceSetPersonalRequest) (*daemonv1.UsageServiceSetPersonalResponse, error) {
	d := s.d
	switch {
	case d.cfg.Inspect:
		return nil, authFailure(errors.New("this daemon only reads"))
	case fromBrowser(ctx):
		return nil, rpc.Errorf(rpc.PermissionDenied, "only a person at a terminal of this machine changes it: herdsman usage personal")
	}
	if err := d.ownSwitch(ctx, req.GetOn()); err != nil {
		return nil, err
	}
	list, set, err := s.chosen(req.GetOrg())
	if err != nil {
		return nil, err
	}
	var orgs []string
	for _, one := range list {
		orgs = append(orgs, one.GetOrg())
	}
	if req.GetOn() {
		org, err := chooseOrg(req.GetOrg(), slices.Sorted(maps.Keys(set)))
		if err != nil {
			return nil, authFailure(err)
		}
		if !slices.Contains(set[org].GetServices(), req.GetService()) {
			return nil, authFailure(fmt.Errorf("the settings of %s do not have %q in usage.orgs.%s.services, so nothing about it is reported", org, req.GetService(), org))
		}
		if len(set[org].GetEndpoints()) == 0 {
			return nil, authFailure(fmt.Errorf("the settings of %s have no address, so nothing would be sent", org))
		}
		orgs = []string{org}
	} else if known, err := s.reported(list, set, req.GetService()); err != nil {
		return nil, authFailure(err)
	} else if !known { // A name with a mistake in it must not look like a success.
		return nil, rpc.Errorf(rpc.InvalidArgument, "no organisation has a service of that name in its settings, so nothing was changed; look with herdsman usage status")
	}
	for _, org := range orgs {
		err := d.ops.Read(func(c store.Conn) error {
			if !req.GetOn() {
				return outbox.New(c, org).Withdraw(req.GetService())
			}
			return outbox.New(c, org).Agree(req.GetService(), set[org].GetEndpoints(), req.GetRevision())
		})
		switch {
		case errors.Is(err, usage.ErrNoSignIn):
			err = fmt.Errorf("nobody is signed in for %s; sign in first with: herdsman auth login --org %s", org, org)
		case errors.Is(err, usage.ErrOtherQuestion):
			err = errors.New("the sign-in or the addresses are others than the ones that you said yes to; run the command again")
		}
		if err != nil {
			return nil, authFailure(err)
		}
		if !req.GetOn() {
			d.usage.senders.Interrupt(org) // It may be sending what is deleted now.
		}
	}
	return &daemonv1.UsageServiceSetPersonalResponse{Orgs: orgs}, nil
}
