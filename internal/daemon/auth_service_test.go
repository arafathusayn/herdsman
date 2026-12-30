package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

type authHarness struct {
	authRPC
	t        *testing.T
	inner    *harness
	keychain *oidctest.Keychain
	settings atomic.Pointer[configv1.Usage]
	reading  atomic.Pointer[func()] // what happens during a read of them, if anything
	telling  atomic.Pointer[func()] // the same for the daemon's clock
	waits    *reportWaits
}

// set gives the daemon other settings, as a changed file does.
func (h *authHarness) set(change func(orgs map[string]*configv1.UsageOrg)) {
	next := proto.CloneOf(h.settings.Load())
	change(next.Orgs)
	h.settings.Store(next)
}

func newAuthHarness(t *testing.T) (*authHarness, *oidctest.Provider) {
	t.Helper()
	enabled, port := true, int32(freePort(t))
	h := &authHarness{t: t, keychain: &oidctest.Keychain{}, waits: &reportWaits{begun: make(chan reportWait, 1000)}}
	h.settings.Store(&configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Orgs: map[string]*configv1.UsageOrg{"acme": usageOrg("claude")}})
	inner := newAccountHarnessWith(t, func(_ string, cfg *Config) {
		cfg.Secrets, cfg.UsageClock = h.keychain, h.waits
		now := cfg.Now
		cfg.Now = func() time.Time {
			if telling := h.telling.Load(); telling != nil {
				(*telling)()
			}
			return now()
		}
		cfg.Usage = func() (*configv1.Usage, error) {
			if reading := h.reading.Load(); reading != nil {
				(*reading)()
			}
			return h.settings.Load(), nil
		}
	})
	h.inner, h.authRPC = inner, authRPC{inner.d}
	p := oidctest.Start(t, "ada@example.org", inner.clock.Now)
	h.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].Issuer = &p.URL })
	return h, p
}

func (h *authHarness) logIn(p *oidctest.Provider, org, secret string) (string, error) {
	h.t.Helper()
	began, err := h.BeginLogin(h.t.Context(), &daemonv1.AuthServiceBeginLoginRequest{Org: org})
	if err != nil {
		return "", err
	}
	if err := p.Agree(began.GetAddress()); err != nil {
		h.t.Fatal(err)
	}
	req := &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}
	got, err := h.FinishLogin(h.t.Context(), req)
	if err == nil && got.GetNeedsClientSecret() {
		req.ClientSecret = secret
		got, err = h.FinishLogin(h.t.Context(), req)
	}
	return got.GetEmail(), err
}

// state is each sign-in as "org state email".
func (h *authHarness) state() string {
	h.t.Helper()
	got, err := h.Status(h.t.Context(), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, s := range got.GetSignIns() {
		out = append(out, strings.TrimSpace(s.GetOrg()+" "+s.GetState()+" "+s.GetEmail()))
	}
	return strings.Join(out, ", ")
}

// restart starts the daemon again, and waits until it has looked at the keychain.
func (h *authHarness) restart() {
	h.t.Helper()
	h.inner.restart()
	h.authRPC = authRPC{h.inner.d}
	h.d.auth.tidying.Wait()
}

func (h *authHarness) open() bool {
	h.d.usage.mu.Lock()
	defer h.d.usage.mu.Unlock()
	return h.d.usage.server != nil
}

func TestLoginOpensTheReceiverAndLogoutClosesIt(t *testing.T) {
	s, p := newAuthHarness(t)
	if got := s.state(); got != "acme signed_out" || s.open() {
		t.Fatal(got)
	}
	p.Demand("s3")
	if email, err := s.logIn(p, "", "s3"); err != nil || email != "ada@example.org" {
		t.Fatal(email, err)
	}
	if got := s.state(); got != "acme signed_in ada@example.org" || !s.open() || s.keychain.Len() != 1 {
		t.Errorf("%s, %d items", got, s.keychain.Len())
	}
	// Somebody of another organisation changes nothing.
	p.Be("eve@other.example", "other.example")
	if _, err := s.logIn(p, "acme", "s3"); err == nil {
		t.Error("eve is signed in")
	}
	if got := s.state(); got != "acme signed_in ada@example.org" {
		t.Error(got)
	}
	if res, err := s.Logout(t.Context(), nil); err != nil || res.GetWarning() != "" || res.GetOrg() != "acme" || !p.Revoked() {
		t.Errorf("%v, %v", res, err)
	}
	if got := s.state(); got != "acme signed_out" || s.open() || s.keychain.Len() != 0 {
		t.Errorf("%s, %d items", got, s.keychain.Len())
	}
}

func TestEachOrganisationHasItsOwnSignIn(t *testing.T) {
	s, p := newAuthHarness(t)
	there := oidctest.Start(t, "ada@other.example", s.d.now)
	there.Be("ada@other.example", "other.example")
	other := usageOrg("claude")
	other.Issuer, other.RequiredClaims = &there.URL, map[string]string{"hd": "other.example"}
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["other"] = other })
	if _, err := s.logIn(p, "", ""); err == nil || !strings.Contains(err.Error(), "--org: acme, other") {
		t.Errorf("%v", err)
	}
	if _, err := s.logIn(p, "nobody", ""); err == nil {
		t.Error("an organisation that is not set up")
	}
	for org, provider := range map[string]*oidctest.Provider{"acme": p, "other": there} {
		if _, err := s.logIn(provider, org, ""); err != nil {
			t.Fatal(org, err)
		}
	}
	if got := s.state(); got != "acme signed_in ada@example.org, other signed_in ada@other.example" || s.keychain.Len() != 2 {
		t.Errorf("%s, %d items", got, s.keychain.Len())
	}
	if _, err := s.Logout(t.Context(), &daemonv1.AuthServiceLogoutRequest{Org: "acme"}); err != nil {
		t.Fatal(err)
	}
	if got := s.state(); got != "acme signed_out, other signed_in ada@other.example" || s.keychain.Len() != 1 || !s.open() {
		t.Errorf("%s, %d items", got, s.keychain.Len())
	}
	// One that the settings do not have any more can still be signed out of.
	s.set(func(orgs map[string]*configv1.UsageOrg) { delete(orgs, "other") })
	if got := s.state(); got != "acme signed_out, other not_set_up ada@other.example" {
		t.Error(got)
	}
	if res, err := s.Logout(t.Context(), &daemonv1.AuthServiceLogoutRequest{Org: "other"}); err != nil || res.GetWarning() == "" {
		t.Errorf("%v, %v", res, err)
	}
	if got := s.state(); got != "acme signed_out" || s.keychain.Len() != 0 {
		t.Error(got)
	}
}

func TestALoginThatNobodyWaitsForStops(t *testing.T) {
	s, p := newAuthHarness(t)
	began, err := s.BeginLogin(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.FinishLogin(ctx, &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}); err == nil {
		t.Error("it finished")
	}
	closed := func(address string) bool {
		for range 100 {
			if p.Agree(address) != nil {
				return true
			}
			time.Sleep(20 * time.Millisecond)
		}
		return false
	}
	if !closed(began.GetAddress()) || s.keychain.Len() != 0 {
		t.Error("the port is still open")
	}
	// One that is cancelled, one that a sign-out ends, and one that a later one
	// ends.
	for name, end := range map[string]func(id string) error{
		"a cancellation": func(id string) error {
			_, err := s.CancelLogin(t.Context(), &daemonv1.AuthServiceCancelLoginRequest{Attempt: id})
			return err
		},
		"a sign-out":    func(string) error { _, err := s.Logout(t.Context(), nil); return err },
		"another login": func(string) error { _, err := s.logIn(p, "", ""); return err },
	} {
		first, err := s.BeginLogin(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := end(first.GetAttempt()); err != nil {
			t.Fatal(name, err)
		}
		if _, err := s.FinishLogin(t.Context(), &daemonv1.AuthServiceFinishLoginRequest{Attempt: first.GetAttempt()}); err == nil || !closed(first.GetAddress()) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.logIn(p, "", ""); err != nil {
		t.Fatal(err)
	}
	// Other settings: the person of before has to sign in again.
	other := "other"
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].ClientId = &other })
	if got := s.state(); got != "acme ended ada@example.org" {
		t.Error(got)
	}
	wrong := &daemonv1.AuthServiceBeginLoginRequest{ClientId: "herdsman"}
	if _, err := s.BeginLogin(t.Context(), wrong); err == nil || !strings.Contains(err.Error(), "usage.orgs.acme") {
		t.Errorf("a file of another client: %v", err)
	}
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].RequiredClaims = nil })
	if _, err := s.BeginLogin(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "herdsman auth setup") {
		t.Error(err)
	}
}

func TestOnlyATerminalChangesTheSignIn(t *testing.T) {
	s, p := newAuthHarness(t)
	if _, err := s.logIn(p, "", ""); err != nil {
		t.Fatal(err)
	}
	browser := context.WithValue(t.Context(), browserKey{}, true)
	_, begin := s.BeginLogin(browser, nil)
	_, finish := s.FinishLogin(browser, nil)
	_, cancel := s.CancelLogin(browser, nil)
	_, logout := s.Logout(browser, nil)
	for _, err := range []error{begin, finish, cancel, logout} {
		if err == nil || !strings.Contains(err.Error(), "terminal") {
			t.Errorf("%v", err)
		}
	}
	if got := s.state(); got != "acme signed_in ada@example.org" {
		t.Error(got)
	}
	// An item without a person goes at the next start.
	if err := (peopleStore{s.d, "acme"}).SignOut(); err != nil {
		t.Fatal(err)
	}
	s.d.tidySignIns()
	if s.d.auth.tidying.Wait(); s.keychain.Len() != 0 {
		t.Error("the item is still there")
	}
}

func TestTheDaemonsEndIsTheEndOfALogin(t *testing.T) {
	s, p := newAuthHarness(t)
	began, err := s.BeginLogin(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.d.Stop("stop")
	if p.Agree(began.GetAddress()) == nil {
		t.Error("the port is still open")
	}
	if _, err := s.FinishLogin(t.Context(), &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}); err == nil {
		t.Error("it finished after the end")
	}
}

// Of two sign-ins at once one is under way in the end, and it can be finished.
func TestTwoLoginsAtOnce(t *testing.T) {
	s, p := newAuthHarness(t)
	var began [4]*daemonv1.AuthServiceBeginLoginResponse
	var all sync.WaitGroup
	for i := range began {
		all.Go(func() { began[i], _ = s.BeginLogin(t.Context(), nil) })
	}
	all.Wait()
	finished := 0
	for _, b := range began {
		if _, attempt := s.login(b.GetAttempt()); attempt == nil {
			continue
		}
		if err := p.Agree(b.GetAddress()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishLogin(t.Context(), &daemonv1.AuthServiceFinishLoginRequest{Attempt: b.GetAttempt()}); err != nil {
			t.Error(err)
		}
		finished++
	}
	if got := s.state(); finished != 1 || got != "acme signed_in ada@example.org" {
		t.Errorf("%d finished: %s", finished, got)
	}
}

func TestTheStartComparesTheSignInWithTheKeychain(t *testing.T) {
	s, p := newAuthHarness(t)
	if _, err := s.logIn(p, "", ""); err != nil {
		t.Fatal(err)
	}
	// A keychain that does not answer ends nothing, and is asked again later.
	s.keychain.Fail(errors.New("locked"))
	s.restart()
	if got := s.state(); got != "acme signed_in ada@example.org" || s.d.signInChecked("acme") {
		t.Errorf("%s, checked: %v", got, s.d.signInChecked("acme"))
	}
	s.keychain.Fail(nil)
	again := func() bool { s.d.tidySignIns(); s.d.auth.tidying.Wait(); return s.d.signInChecked("acme") }
	if again() {
		t.Error("it was asked again at once")
	}
	s.inner.clock.Add(firstWait)
	if !again() || s.state() != "acme signed_in ada@example.org" || !s.open() {
		t.Error(s.state())
	}
	// The item of somebody whose sign-in a crash interrupted.
	if err := s.keychain.Save(t.Context(), "sign-in/acme", []byte(`{"client":"x","subject":"eve","grant":{"refresh":"r"}}`)); err != nil {
		t.Fatal(err)
	}
	s.restart()
	if got := s.state(); got != "acme ended ada@example.org" || !s.d.signInChecked("acme") || s.open() || s.keychain.Len() != 0 {
		t.Errorf("%s, %d items, open: %v", got, s.keychain.Len(), s.open())
	}
}

func TestAnItemThatASignOutLeftGoesLater(t *testing.T) {
	s, p := newAuthHarness(t)
	if _, err := s.logIn(p, "", ""); err != nil {
		t.Fatal(err)
	}
	s.set(func(orgs map[string]*configv1.UsageOrg) { delete(orgs, "acme") })
	s.keychain.Fail(errors.New("locked"))
	if _, err := s.Logout(t.Context(), &daemonv1.AuthServiceLogoutRequest{Org: "acme"}); err == nil || !strings.Contains(err.Error(), "tries again later") {
		t.Errorf("%v", err)
	}
	if got := s.state(); got != "" || s.keychain.Len() != 1 {
		t.Errorf("%q, %d items", got, s.keychain.Len())
	}
	s.keychain.Fail(nil)
	if s.restart(); s.keychain.Len() != 0 {
		t.Error("the item is still there")
	}
}

// After a start nothing is collected for a person whom the keychain has not
// confirmed.
func TestNothingIsCollectedBeforeTheComparison(t *testing.T) {
	s, p := newAuthHarness(t)
	if _, err := s.logIn(p, "", ""); err != nil {
		t.Fatal(err)
	}
	s.d.auth.mu.Lock()
	s.d.auth.unchecked = map[string]bool{"acme": true} // as at a start
	s.d.auth.mu.Unlock()
	if s.d.checkUsage(); s.open() {
		t.Error("it collects already")
	}
	s.d.tidySignIns()
	s.d.auth.tidying.Wait()
	if !s.open() || s.state() != "acme signed_in ada@example.org" {
		t.Errorf("it does not collect after the comparison: %s", s.state())
	}
}

// A sign-in whose caller went away while it waited for its turn to write changes
// nothing.
func TestASignInThatWaitsForTheDatabase(t *testing.T) {
	s, p := newAuthHarness(t)
	if _, err := s.logIn(p, "", ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	if err := s.d.acctDB.Tx(func(store.Conn) error {
		go func() {
			_, err := (peopleStore{s.d, "acme"}).SignIn(ctx, identity.Record{ID: "2", Person: identity.Person{Issuer: "i", Subject: "bob"}, Client: "c"})
			done <- err
		}()
		time.Sleep(20 * time.Millisecond) // It waits now, or it comes later and sees the end too.
		cancel()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) || s.state() != "acme signed_in ada@example.org" {
		t.Errorf("%v, %s", err, s.state())
	}
}
