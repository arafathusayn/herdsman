package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/keyring"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
	"github.com/arafathusayn/herdsman/internal/runtime"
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
	logins   map[string]login // the last one of each organisation
	tidying  sync.WaitGroup
}

// login is a sign-in between BeginLogin and FinishLogin.
type login struct {
	id      string
	attempt *identity.Attempt
}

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
	return identity.Record{Person: identity.Person{Issuer: held.Issuer, Subject: held.Subject, Email: held.Email}, Client: held.Client, Ended: held.Ended}
}

func (p peopleStore) SignIn(who identity.Person, client string) error {
	return p.d.ops.Read(func(c store.Conn) error {
		return store.SignInUsage(c, p.org, store.UsagePerson{Issuer: who.Issuer, Subject: who.Subject, Email: who.Email, Client: client, SignedIn: p.d.now()})
	})
}

func (p peopleStore) End() error {
	return p.d.ops.Read(func(c store.Conn) error { return store.EndUsage(c, p.org) })
}

func (p peopleStore) SignOut() error {
	return p.d.ops.Read(func(c store.Conn) error { return store.SignOutUsage(c, p.org) })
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

func (d *Daemon) usageOrgs() (map[string]*configv1.UsageOrg, error) {
	if d.cfg.Usage == nil {
		return nil, nil
	}
	settings, err := d.cfg.Usage()
	if err != nil {
		return nil, fmt.Errorf("the settings cannot be read: %w", err)
	}
	return settings.GetOrgs(), nil
}

// account returns the account of an organisation.
func (d *Daemon) account(org string) *identity.Account {
	s := &d.auth
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.accounts[org]; a != nil {
		return a
	}
	secrets := d.cfg.Secrets
	if secrets == nil {
		secrets = keyring.System(d.cfg.PrivateHome)
	}
	a := &identity.Account{Item: "sign-in/" + org, Secrets: secrets, People: peopleStore{d, org}, Now: d.now,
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
		s.accounts, s.logins = map[string]*identity.Account{}, map[string]login{}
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
	err = d.ops.Read(func(c store.Conn) error { names, err = store.UsageOrgs(c); return err })
	for name := range set {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, set, err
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

// tidySignIns removes what an interrupted sign-out left in the keychain. Nobody
// who does not report usage has the keychain opened for it.
func (d *Daemon) tidySignIns() {
	if d.cfg.Usage == nil || d.cfg.Inspect {
		return
	}
	settings, err := d.cfg.Usage()
	if err != nil || !settings.GetEnabled() {
		return
	}
	for org := range settings.GetOrgs() {
		if err := d.account(org).Tidy(context.Background()); err != nil {
			d.logf("usage: the keychain could not be cleaned for %s: %v", org, err)
		}
	}
}

// stopAuth ends the sign-ins that are under way, before the database closes.
func (d *Daemon) stopAuth() {
	d.auth.mu.Lock()
	d.auth.stopped = true
	accounts := slices.Collect(maps.Values(d.auth.accounts))
	d.auth.mu.Unlock()
	for _, a := range accounts {
		a.Close()
	}
	d.auth.tidying.Wait()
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
	l := login{id: runtime.NewExecutionID(), attempt: attempt}
	d.auth.mu.Lock()
	d.auth.logins[org] = l
	d.auth.mu.Unlock()
	return &daemonv1.AuthServiceBeginLoginResponse{Attempt: l.id, Address: address, Org: org}, nil
}

func (s authRPC) login(id string) *identity.Attempt {
	s.d.auth.mu.Lock()
	defer s.d.auth.mu.Unlock()
	for _, l := range s.d.auth.logins {
		if l.id == id {
			return l.attempt
		}
	}
	return nil
}

// FinishLogin implements AuthService.
func (s authRPC) FinishLogin(ctx context.Context, req *daemonv1.AuthServiceFinishLoginRequest) (*daemonv1.AuthServiceFinishLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	attempt := s.login(req.GetAttempt())
	if attempt == nil {
		return nil, authFailure(identity.ErrOvertaken)
	}
	who, wantsSecret, err := attempt.Finish(ctx, req.GetClientSecret())
	if err != nil {
		return nil, authFailure(err)
	}
	if !wantsSecret {
		s.d.checkUsage()
	}
	return &daemonv1.AuthServiceFinishLoginResponse{Email: who.Email, NeedsClientSecret: wantsSecret}, nil
}

// CancelLogin implements AuthService.
func (s authRPC) CancelLogin(ctx context.Context, req *daemonv1.AuthServiceCancelLoginRequest) (*daemonv1.AuthServiceCancelLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	if attempt := s.login(req.GetAttempt()); attempt != nil {
		attempt.Cancel()
	}
	return &daemonv1.AuthServiceCancelLoginResponse{}, nil
}

// Status implements AuthService.
func (s authRPC) Status(context.Context, *daemonv1.AuthServiceStatusRequest) (*daemonv1.AuthServiceStatusResponse, error) {
	names, set, err := s.d.knownOrgs()
	if err != nil {
		return nil, authFailure(err)
	}
	res := &daemonv1.AuthServiceStatusResponse{}
	for _, name := range names {
		person, err := s.d.account(name).Status()
		one := &daemonv1.AuthSignIn{Org: name, State: "signed_in", Email: person.Email, Issuer: person.Issuer}
		switch {
		case set[name] == nil:
			one.State = "not_set_up"
		case errors.Is(err, identity.ErrSignedOut):
			one.State, one.Issuer = "signed_out", set[name].GetIssuer()
		case errors.Is(err, identity.ErrEnded), errors.Is(err, errNoProvider):
			one.State = "ended"
		case err != nil:
			return nil, authFailure(err)
		}
		res.SignIns = append(res.SignIns, one)
	}
	return res, nil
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
