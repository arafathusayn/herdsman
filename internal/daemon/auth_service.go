package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/keyring"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// signIns are the accounts of this installation, one for each organisation. An
// account stays the same when the settings change, so that nobody else ever
// writes its person or its item in the keychain.
type signIns struct {
	mu       sync.Mutex
	stopped  bool
	accounts map[string]*identity.Account

	// unchecked are the sign-ins of the daemon's start whose items in the keychain
	// were not compared yet. It is nil until the start has listed them.
	unchecked map[string]bool
	tidying   sync.WaitGroup
	renewals  sync.WaitGroup     // the tokens that are being fetched for reports
	cancel    context.CancelFunc // of the round that runs now, or nil
	wait      time.Duration      // after a round that failed
	next      time.Time          // no round before it
}

// A keychain that does not answer is asked again after a while, because it can
// show the person a question each time.
const (
	firstWait   = time.Minute
	longestWait = 15 * time.Minute
)

// peopleStore is the person of an organisation in the account database.
type peopleStore struct {
	d   *Daemon
	org string
}

func (p peopleStore) Read() (r identity.Record, found bool, err error) {
	err = p.d.ops.Read(func(c store.Conn) error {
		var held store.UsagePerson
		held, found, err = store.ReadUsagePerson(c, p.org)
		r = recordOf(held)
		return err
	})
	return r, found, err
}

func recordOf(held store.UsagePerson) identity.Record {
	return identity.Record{ID: held.SignIn, Person: identity.Person{Issuer: held.Issuer, Subject: held.Subject, Email: held.Email}, Client: held.Client, Ended: held.Ended}
}

// change writes a sign-in or a sign-out. When it is written, and before anybody
// waits for the keychain, tell says so to the senders: a request that is under way
// holds what was read before.
func (p peopleStore) change(write func(c store.Conn) error, tell func(org string)) error {
	if !p.d.usage.gate.enter() {
		return errStopping
	}
	defer p.d.usage.gate.leave()
	err := p.d.ops.Read(write)
	if err == nil {
		tell(p.org)
	}
	return err
}

func (p peopleStore) SignIn(ctx context.Context, r identity.Record) (deleted identity.Deleted, err error) {
	another := false
	held := store.UsagePerson{Issuer: r.Person.Issuer, Subject: r.Person.Subject, Email: r.Person.Email, Client: r.Client, SignIn: r.ID, SignedIn: p.d.now()}
	err = p.change(func(c store.Conn) error {
		return c.Tx(func(tx store.Conn) error {
			if err := ctx.Err(); err != nil { // The turn to write can have taken a while.
				return err
			}
			before, found, err := store.ReadUsagePerson(tx, p.org)
			if err != nil {
				return err
			}
			another = !found || before.Issuer != held.Issuer || before.Subject != held.Subject
			gone, err := store.SignInUsageIn(tx, p.org, held)
			deleted = identity.Deleted(gone)
			return err
		})
	}, func(org string) {
		p.d.usage.senders.Resume(org) // It ends a request at once, and forget can wait for a message.
		if another {
			p.forget(org)
		}
	})
	return deleted, err
}

// End interrupts also when the end cannot be written, because the provider has ended
// the sign-in already.
func (p peopleStore) End() error {
	defer p.d.usage.senders.Interrupt(p.org)
	if !p.d.usage.gate.enter() {
		return errStopping
	}
	defer p.d.usage.gate.leave()
	return p.d.ops.Read(func(c store.Conn) error { return store.EndUsage(c, p.org) })
}

func (p peopleStore) SignOut() error {
	return p.change(func(c store.Conn) error { return store.SignOutUsage(c, p.org) }, func(org string) {
		p.d.usage.senders.Forget(org) // As in SignIn. What it reads again is empty by now.
		p.forget(org)
	})
}

// forget deletes what the sessions of a person left in the memory. It does not wait for the
// next look at the settings: the same person can be back before that.
func (p peopleStore) forget(org string) {
	if err := p.d.usage.group.Purge(org); err != nil {
		p.d.logf("usage: what waits for %s is not deleted yet, and does not go out: %v", org, err)
	}
}

func (p peopleStore) Cleaned() error {
	return p.d.ops.Read(func(c store.Conn) error { return store.UsageCleaned(c, p.org) })
}

// errNoProvider says that the settings name no provider to sign in at.
var errNoProvider = errors.New("no sign-in is set up; run herdsman auth setup")

// providerOf is the provider that the settings of an organisation name.
func (d *Daemon) providerOf(org *configv1.UsageOrg) (*oidc.Provider, error) {
	if org.GetIssuer() == "" || org.GetClientId() == "" || len(org.GetRequiredClaims()) == 0 {
		return nil, errNoProvider
	}
	return &oidc.Provider{Issuer: org.GetIssuer(), ClientID: org.GetClientId(), Required: maps.Clone(org.GetRequiredClaims()), Now: d.now}, nil
}

// secrets is the keychain for everything that a person signs in with.
func (d *Daemon) secrets() identity.Secrets {
	if d.cfg.Secrets != nil {
		return d.cfg.Secrets
	}
	return keyring.System(d.cfg.PrivateHome)
}

// account returns the account of an organisation.
func (d *Daemon) account(org string) *identity.Account {
	s := &d.auth
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accounts[org]; a != nil {
		return a
	}
	a := &identity.Account{Item: "sign-in/" + org, Secrets: d.secrets(), People: peopleStore{d, org}, Now: d.now,
		Provider: func() (identity.Provider, error) {
			orgs, err := d.usageOrgs()
			if err != nil {
				return nil, err
			}
			p, err := d.providerOf(orgs[org])
			if err != nil {
				return nil, err
			}
			return p, nil
		}}
	if s.stopped {
		a.Close()
	}
	if s.accounts == nil {
		s.accounts = map[string]*identity.Account{}
	}
	s.accounts[org] = a
	return a
}

// knownOrgs lists the organisations of the settings, and those that somebody is
// still signed in for.
func (d *Daemon) knownOrgs() (names []string, set map[string]*configv1.UsageOrg, err error) {
	if set, err = d.usageOrgs(); err != nil {
		return nil, nil, err
	}
	names, err = d.orgsWith(set)
	return names, set, err
}

// orgsWith is knownOrgs for settings that were read.
func (d *Daemon) orgsWith(set map[string]*configv1.UsageOrg) (names []string, err error) {
	err = d.ops.Read(func(c store.Conn) error { names, err = store.UsageOrgs(c); return err })
	for name := range set {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, err
}

// chooseOrg takes the name of an organisation, or no name when there is one only.
func chooseOrg(name string, names []string) (string, error) {
	switch {
	case name == "" && len(names) == 0:
		return "", errNoProvider
	case name == "" && len(names) == 1:
		return names[0], nil
	case name == "":
		return "", fmt.Errorf("say which organisation, with --org: %s", strings.Join(names, ", "))
	case !slices.Contains(names, name):
		return "", errors.New("no organisation of that name is set up; look with herdsman auth status")
	}
	return name, nil
}

// tidySignIns compares the sign-ins of the daemon's start with the keychain, and
// removes the items that a sign-out left there. It never waits for the keychain:
// that is done beside it, and checkUsage runs after each answer. It has to be called at the
// start, before anything is collected, and then from time to time, because a
// keychain that did not answer is asked again. The organisations are asked beside each other,
// and each begins as soon as its own answer is there.
//
// It opens the keychain only for an organisation that somebody signed in for.
func (d *Daemon) tidySignIns() {
	if d.cfg.Usage == nil || d.cfg.Inspect {
		return
	}
	read := d.readUsage()
	var held, orgs []string
	err := d.ops.Read(func(c store.Conn) (err error) {
		if held, err = store.UsageOrgs(c); err == nil {
			orgs, err = store.UsageCleanups(c)
		}
		return err
	})
	s := &d.auth
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.cancel != nil {
		return
	}
	if err != nil {
		d.logf("usage: the sign-ins cannot be read: %v", err)
		return
	}
	if s.unchecked == nil {
		s.unchecked = map[string]bool{}
		for _, org := range held {
			s.unchecked[org] = true
		}
	}
	if read.err == nil && read.settings.GetEnabled() {
		for org := range read.settings.GetOrgs() {
			if s.unchecked[org] {
				orgs = append(orgs, org)
			}
		}
	}
	if len(orgs) == 0 || d.now().Before(s.next) {
		return
	}
	slices.Sort(orgs)
	orgs = slices.Compact(orgs) // One can have an item to remove and a sign-in to compare.
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.tidying.Go(func() {
		defer cancel()
		var failed atomic.Bool
		var checks sync.WaitGroup
		for _, org := range orgs {
			checks.Go(func() {
				if err := d.account(org).Reconcile(ctx); err == nil {
					d.signInIsChecked(org)
					d.checkUsage()
				} else if ctx.Err() == nil {
					failed.Store(true)
					d.usage.group.Proceed(org) // The others do not wait for this one.
					d.logf("usage: the keychain could not be compared with the sign-in for %s: %v", org, err)
				}
			})
		}
		if checks.Wait(); ctx.Err() != nil {
			return // The daemon stops; the next start does the rest.
		}
		s.mu.Lock()
		s.cancel = nil
		if failed.Load() {
			s.wait = min(max(2*s.wait, firstWait), longestWait)
			s.next = d.now().Add(s.wait)
		} else {
			s.wait, s.next = 0, time.Time{}
		}
		s.mu.Unlock()
	})
}

// signInChecked says whether the person of an organisation is certainly the one
// that the keychain has the item of. Nothing is collected for them before.
func (d *Daemon) signInChecked(org string) bool {
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	return d.auth.unchecked != nil && !d.auth.unchecked[org]
}

func (d *Daemon) signInIsChecked(org string) {
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	delete(d.auth.unchecked, org)
}

// stopAuth ends the sign-ins that are under way, before the database closes. A
// keychain that hangs holds the end up for stopWait at most. A step that comes back
// after that finds the database closed, and changes nothing there.
func (d *Daemon) stopAuth() {
	d.auth.mu.Lock()
	d.auth.stopped = true
	accounts := slices.Collect(maps.Values(d.auth.accounts))
	if d.auth.cancel != nil {
		d.auth.cancel()
	}
	d.auth.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for _, a := range accounts {
			a.Close()
		}
		d.auth.tidying.Wait()
		d.auth.renewals.Wait()
	}()
	select {
	case <-ended:
	case <-time.After(stopWait):
		d.logf("usage: the keychain does not answer, so the daemon ends without it")
	}
}

// stopUsageAndAuth waits for both at the same time. A sign-in that ends lets the usage end.
func (d *Daemon) stopUsageAndAuth() {
	ended := make(chan struct{})
	go func() { defer close(ended); d.stopAuth() }()
	d.stopUsage()
	<-ended
}

type authRPC struct{ d *Daemon }

func authFailure(err error) error {
	code := rpc.FailedPrecondition
	if errors.Is(err, context.Canceled) || errors.Is(err, identity.ErrOvertaken) {
		code = rpc.Aborted
	}
	return rpc.Errorf(code, "%v", err)
}

// refused says why a caller may not change a sign-in.
func (s authRPC) refused(ctx context.Context) error {
	switch {
	case s.d.cfg.Inspect:
		return authFailure(errors.New("this daemon only reads"))
	case fromBrowser(ctx):
		return rpc.Errorf(rpc.PermissionDenied, "a sign-in starts and ends at a terminal of this machine: herdsman auth")
	}
	return nil
}

// BeginLogin implements AuthService.
func (s authRPC) BeginLogin(ctx context.Context, req *daemonv1.AuthServiceBeginLoginRequest) (*daemonv1.AuthServiceBeginLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	d := s.d
	set, err := d.usageOrgs()
	if err != nil {
		return nil, authFailure(err)
	}
	org, err := chooseOrg(req.GetOrg(), slices.Sorted(maps.Keys(set)))
	if err != nil {
		return nil, authFailure(err)
	}
	p, err := d.providerOf(set[org])
	if err != nil {
		return nil, authFailure(err)
	}
	if want := req.GetClientId(); want != "" && want != p.ClientID || req.GetIssuer() != "" && req.GetIssuer() != p.Issuer {
		return nil, authFailure(errors.New("the daemon has another client or provider in its settings than this command; look at usage.orgs." + org))
	}
	attempt, err := d.account(org).Begin()
	if err != nil {
		return nil, authFailure(err)
	}
	if attempt.Client() != p.Client() {
		attempt.Cancel()
		return nil, authFailure(identity.ErrOvertaken)
	}
	address, err := attempt.Address(ctx)
	if err != nil {
		return nil, authFailure(err)
	}
	res := &daemonv1.AuthServiceBeginLoginResponse{Attempt: attempt.ID, Address: address, Org: org}
	if err := d.ops.Read(func(c store.Conn) error { return c.Tx(func(tx store.Conn) error { return tellReports(tx, res) }) }); err != nil {
		res.Waiting, res.PersonalOn = nil, nil // Not known. The sign-in itself does not need it.
		d.logf("usage: the reports that wait for %s cannot be counted: %v", org, err)
	}
	return res, nil
}

// tellReports adds what a new sign-in has an effect on: the reports that wait, and whether
// the person said yes to those about their own account. The yes of a sign-in that has ended
// counts too, because its reports still wait.
func tellReports(c store.Conn, res *daemonv1.AuthServiceBeginLoginResponse) error {
	waiting, err := store.CountUsageWaiting(c, res.GetOrg())
	if err != nil {
		return err
	}
	held, _, err := store.ReadUsagePerson(c, res.GetOrg())
	if err != nil {
		return err
	}
	agreed, _, err := outbox.New(c, res.GetOrg()).Consents()
	if err != nil {
		return err
	}
	res.Waiting = authReports(waiting.Personal, waiting.Other)
	res.PersonalOn = new(slices.ContainsFunc(agreed, func(yes usage.Consent) bool { return yes.GivenIn(held.SignIn) }))
	return nil
}

func authReports(personal, other int64) *daemonv1.AuthReports {
	return &daemonv1.AuthReports{Personal: personal, Other: other}
}

// login finds the sign-in between BeginLogin and FinishLogin, and nil for one that
// is over.
func (s authRPC) login(id string) (org string, attempt *identity.Attempt) {
	s.d.auth.mu.Lock()
	defer s.d.auth.mu.Unlock()
	for org, a := range s.d.auth.accounts {
		if attempt := a.Attempt(id); attempt != nil {
			return org, attempt
		}
	}
	return "", nil
}

// FinishLogin implements AuthService.
func (s authRPC) FinishLogin(ctx context.Context, req *daemonv1.AuthServiceFinishLoginRequest) (*daemonv1.AuthServiceFinishLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	org, attempt := s.login(req.GetAttempt())
	if attempt == nil {
		return nil, authFailure(identity.ErrOvertaken)
	}
	who, wantsSecret, err := attempt.Finish(ctx, req.GetClientSecret())
	if err != nil {
		return nil, authFailure(err)
	}
	if wantsSecret {
		return &daemonv1.AuthServiceFinishLoginResponse{NeedsClientSecret: true}, nil
	}
	s.d.signInIsChecked(org)
	s.d.checkUsage()
	gone := attempt.Deleted()
	return &daemonv1.AuthServiceFinishLoginResponse{Email: who.Email, Deleted: authReports(gone.Personal, gone.Other)}, nil
}

// CancelLogin implements AuthService.
func (s authRPC) CancelLogin(ctx context.Context, req *daemonv1.AuthServiceCancelLoginRequest) (*daemonv1.AuthServiceCancelLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	if _, attempt := s.login(req.GetAttempt()); attempt != nil {
		attempt.Cancel()
	}
	return &daemonv1.AuthServiceCancelLoginResponse{}, nil
}

// Status implements AuthService.
func (s authRPC) Status(context.Context, *daemonv1.AuthServiceStatusRequest) (*daemonv1.AuthServiceStatusResponse, error) {
	d := s.d
	names, set, err := d.knownOrgs()
	if err != nil {
		return nil, authFailure(err)
	}
	res := &daemonv1.AuthServiceStatusResponse{}
	for _, name := range names {
		if err := d.ops.Read(func(c store.Conn) error {
			held, found, err := store.ReadUsagePerson(c, name)
			res.SignIns = append(res.SignIns, d.signInOf(name, set[name], held, found))
			return err
		}); err != nil {
			return nil, authFailure(err)
		}
	}
	return res, nil
}

// signInOf says how the sign-in of an organisation is under its settings, which are
// nil for one that they do not have.
func (d *Daemon) signInOf(name string, org *configv1.UsageOrg, held store.UsagePerson, found bool) *daemonv1.AuthSignIn {
	one := &daemonv1.AuthSignIn{Org: name, State: "signed_in", Email: held.Email, Issuer: held.Issuer}
	p, err := d.providerOf(org)
	switch {
	case org == nil:
		one.State = "not_set_up"
	case !found:
		one.State, one.Email, one.Issuer = "signed_out", "", org.GetIssuer()
	case err != nil || !recordOf(held).Holds(p.Client()):
		one.State = "ended"
	}
	return one
}

// Logout implements AuthService.
func (s authRPC) Logout(ctx context.Context, req *daemonv1.AuthServiceLogoutRequest) (*daemonv1.AuthServiceLogoutResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	names, _, err := s.d.knownOrgs()
	if err != nil {
		return nil, authFailure(err)
	}
	org, err := chooseOrg(req.GetOrg(), names)
	if err != nil {
		return nil, authFailure(err)
	}
	told, err := s.d.account(org).SignOut(ctx)
	if _, found, failed := (peopleStore{s.d, org}).Read(); failed == nil && !found {
		s.d.signInIsChecked(org) // Nobody is left to compare with the keychain.
	}
	s.d.checkUsage()
	if err != nil {
		return nil, authFailure(err)
	}
	res := &daemonv1.AuthServiceLogoutResponse{Org: org}
	if told != nil {
		res.Warning = told.Error()
	}
	return res, nil
}
