package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/keyring"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
	"github.com/arafathusayn/herdsman/internal/runtime"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// signIn is the account of this installation and the sign-in that is under way.
type signIn struct {
	mu      sync.Mutex
	of      string // the settings that account is for
	account *identity.Account
	now     *loginAttempt
}

// loginAttempt is one sign-in between BeginLogin and its end.
type loginAttempt struct {
	id      string
	cancel  context.CancelFunc
	address chan string   // the address for the browser
	wants   chan struct{} // it waits for the client's secret
	secret  chan string
	done    chan struct{} // closed when person and err are set
	person  identity.Person
	err     error
}

type attemptKey struct{}

// askSecret waits for FinishLogin to bring the client's secret.
func askSecret(ctx context.Context) (string, error) {
	a, ok := ctx.Value(attemptKey{}).(*loginAttempt)
	if !ok {
		return "", errors.New("the provider demands the client's secret")
	}
	select {
	case a.wants <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	select {
	case s := <-a.secret:
		return s, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// peopleStore is the person in the account database.
type peopleStore struct{ d *Daemon }

func (p peopleStore) Read() (person identity.Person, found bool, err error) {
	err = p.d.ops.Read(func(c store.Conn) error {
		var held store.UsagePerson
		held, found, err = store.ReadUsagePerson(c)
		person = identity.Person{Issuer: held.Issuer, Subject: held.Subject, Email: held.Email}
		return err
	})
	return person, found, err
}

func (p peopleStore) SignIn(who identity.Person) error {
	return p.d.ops.Read(func(c store.Conn) error {
		return store.SignInUsage(c, store.UsagePerson{Issuer: who.Issuer, Subject: who.Subject, Email: who.Email, SignedIn: p.d.now()})
	})
}

func (p peopleStore) SignOut() error { return p.d.ops.Read(store.SignOutUsage) }

// errNoProvider says that the settings name no provider to sign in at.
var errNoProvider = errors.New("no sign-in is set up; run herdsman auth setup")

// account returns the account for the settings as they are now. Other settings
// end a sign-in that is under way, which would be at another provider.
func (d *Daemon) account() (*identity.Account, error) {
	if d.cfg.Usage == nil {
		return nil, errNoProvider
	}
	settings, err := d.cfg.Usage()
	if err != nil {
		return nil, fmt.Errorf("the settings cannot be read: %w", err)
	}
	claims := settings.GetRequiredClaims()
	of := fmt.Sprintf("%q %q", settings.GetIssuer(), settings.GetClientId())
	for _, name := range slices.Sorted(maps.Keys(claims)) {
		of += fmt.Sprintf(" %q=%q", name, claims[name])
	}
	s := &d.auth
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.account != nil && s.of == of {
		return s.account, nil
	}
	if s.now != nil {
		s.now.cancel()
		s.now = nil
	}
	secrets := d.cfg.Secrets
	if secrets == nil {
		secrets = keyring.System(d.cfg.PrivateHome)
	}
	provider := &oidc.Provider{Issuer: settings.GetIssuer(), ClientID: settings.GetClientId(), Required: claims, Secret: askSecret, Now: d.now}
	s.of, s.account = of, &identity.Account{Provider: provider, Secrets: secrets, People: peopleStore{d}, Now: d.now}
	return s.account, nil
}

// tidySignIn removes what an interrupted sign-out left in the keychain. Nobody
// who does not report usage has the keychain opened for it.
func (d *Daemon) tidySignIn() {
	if d.cfg.Usage == nil || d.cfg.Inspect {
		return
	}
	if settings, err := d.cfg.Usage(); err != nil || !settings.GetEnabled() {
		return
	}
	account, err := d.account()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := account.Tidy(ctx); err != nil {
		d.logf("usage: the keychain could not be cleaned: %v", err)
	}
}

type authRPC struct{ d *Daemon }

// refused says why a caller may not change the sign-in.
func (s authRPC) refused(ctx context.Context) error {
	switch {
	case s.d.cfg.Inspect:
		return authFailure(errors.New("this daemon only reads"))
	case fromBrowser(ctx):
		return rpc.Errorf(rpc.PermissionDenied, "a sign-in starts and ends at a terminal of this machine: herdsman auth")
	}
	return nil
}

func authFailure(err error) error {
	code := rpc.FailedPrecondition
	if errors.Is(err, context.Canceled) || errors.Is(err, identity.ErrOvertaken) {
		code = rpc.Aborted
	}
	return rpc.Errorf(code, "%v", err)
}

// BeginLogin implements AuthService.
func (s authRPC) BeginLogin(ctx context.Context, _ *daemonv1.AuthServiceBeginLoginRequest) (*daemonv1.AuthServiceBeginLoginResponse, error) {
	d := s.d
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	account, err := d.account()
	if err != nil {
		return nil, authFailure(err)
	}
	settings, err := d.cfg.Usage()
	if err != nil {
		return nil, authFailure(err)
	}
	if settings.GetIssuer() == "" || settings.GetClientId() == "" || len(settings.GetRequiredClaims()) == 0 {
		return nil, authFailure(errNoProvider)
	}
	long, cancel := context.WithCancel(context.Background())
	a := &loginAttempt{id: runtime.NewExecutionID(), cancel: cancel, address: make(chan string, 1), wants: make(chan struct{}), secret: make(chan string), done: make(chan struct{})}
	d.auth.mu.Lock()
	if d.auth.now != nil {
		d.auth.now.cancel()
	}
	d.auth.now = a
	d.auth.mu.Unlock()
	go func() {
		defer cancel()
		defer close(a.done)
		a.person, a.err = account.SignIn(context.WithValue(long, attemptKey{}, a), func(address string) { a.address <- address })
		if a.err == nil {
			d.checkUsage()
		}
	}()
	go func() {
		select {
		case <-d.done:
			cancel()
		case <-a.done:
		}
	}()
	select {
	case address := <-a.address:
		return &daemonv1.AuthServiceBeginLoginResponse{Attempt: a.id, Address: address}, nil
	case <-a.done:
		return nil, authFailure(a.err)
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	}
}

// FinishLogin implements AuthService.
func (s authRPC) FinishLogin(ctx context.Context, req *daemonv1.AuthServiceFinishLoginRequest) (*daemonv1.AuthServiceFinishLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	s.d.auth.mu.Lock()
	a := s.d.auth.now
	s.d.auth.mu.Unlock()
	if a == nil || a.id != req.GetAttempt() {
		return nil, authFailure(identity.ErrOvertaken)
	}
	if req.GetClientSecret() != "" {
		select {
		case a.secret <- req.GetClientSecret():
		case <-a.done:
		case <-ctx.Done():
			a.cancel()
			return nil, ctx.Err()
		}
	}
	select {
	case <-a.wants:
		return &daemonv1.AuthServiceFinishLoginResponse{NeedsClientSecret: true}, nil
	case <-a.done:
		if a.err != nil {
			return nil, authFailure(a.err)
		}
		return &daemonv1.AuthServiceFinishLoginResponse{Email: a.person.Email}, nil
	case <-ctx.Done():
		a.cancel()
		return nil, ctx.Err()
	}
}

// Status implements AuthService.
func (s authRPC) Status(ctx context.Context, _ *daemonv1.AuthServiceStatusRequest) (*daemonv1.AuthServiceStatusResponse, error) {
	account, err := s.d.account()
	if err != nil {
		return nil, authFailure(err)
	}
	person, err := account.Status(ctx)
	state := "signed_in"
	switch {
	case errors.Is(err, identity.ErrSignedOut):
		return &daemonv1.AuthServiceStatusResponse{State: "signed_out"}, nil
	case errors.Is(err, identity.ErrEnded):
		state = "ended"
	case err != nil:
		return nil, authFailure(err)
	}
	return &daemonv1.AuthServiceStatusResponse{State: state, Email: person.Email, Issuer: person.Issuer}, nil
}

// Logout implements AuthService.
func (s authRPC) Logout(ctx context.Context, _ *daemonv1.AuthServiceLogoutRequest) (*daemonv1.AuthServiceLogoutResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	account, err := s.d.account()
	if err != nil {
		return nil, authFailure(err)
	}
	told, err := account.SignOut(ctx)
	s.d.checkUsage()
	if err != nil {
		return nil, authFailure(err)
	}
	res := &daemonv1.AuthServiceLogoutResponse{}
	if told != nil {
		res.Warning = told.Error()
	}
	return res, nil
}
