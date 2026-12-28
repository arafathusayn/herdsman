package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func newAuthHarness(t *testing.T) (authRPC, *oidctest.Provider, *oidctest.Keychain, *configv1.Usage) {
	t.Helper()
	keychain := &oidctest.Keychain{}
	enabled, port, client := true, int32(freePort(t)), "herdsman"
	settings := &configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Services: []string{"claude"}, ClientId: &client, RequiredClaims: map[string]string{"hd": "example.org"}}
	h := newAccountHarnessWith(t, func(_ string, cfg *Config) {
		cfg.Secrets = keychain
		cfg.Usage = func() (*configv1.Usage, error) { return settings, nil }
	})
	p := oidctest.Start(t, "ada@example.org", h.clock.Now)
	settings.Issuer = &p.URL
	return authRPC{h.d}, p, keychain, settings
}

func logIn(t *testing.T, s authRPC, p *oidctest.Provider, secret string) (string, error) {
	t.Helper()
	began, err := s.BeginLogin(t.Context(), nil)
	if err != nil {
		return "", err
	}
	if err := p.Agree(began.GetAddress()); err != nil {
		t.Fatal(err)
	}
	req := &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}
	got, err := s.FinishLogin(t.Context(), req)
	if err == nil && got.GetNeedsClientSecret() {
		req.ClientSecret = secret
		got, err = s.FinishLogin(t.Context(), req)
	}
	return got.GetEmail(), err
}

func authState(t *testing.T, s authRPC) string {
	t.Helper()
	got, err := s.Status(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(got.GetState() + " " + got.GetEmail())
}

func receiverOpen(d *Daemon) bool {
	d.usage.mu.Lock()
	defer d.usage.mu.Unlock()
	return d.usage.server != nil
}

func TestLoginOpensTheReceiverAndLogoutClosesIt(t *testing.T) {
	s, p, keychain, _ := newAuthHarness(t)
	if got := authState(t, s); got != "signed_out" || receiverOpen(s.d) {
		t.Fatal(got)
	}
	p.Demand("s3")
	if email, err := logIn(t, s, p, "s3"); err != nil || email != "ada@example.org" {
		t.Fatal(email, err)
	}
	if got := authState(t, s); got != "signed_in ada@example.org" || !receiverOpen(s.d) || keychain.Len() != 1 {
		t.Errorf("%s, %d items", got, keychain.Len())
	}
	// Somebody else of another organisation changes nothing.
	p.Be("eve@other.example", "other.example")
	if _, err := logIn(t, s, p, "s3"); err == nil || !strings.Contains(err.Error(), "example.org") {
		t.Errorf("%v", err)
	}
	if got := authState(t, s); got != "signed_in ada@example.org" {
		t.Error(got)
	}
	if res, err := s.Logout(t.Context(), nil); err != nil || res.GetWarning() != "" || !p.Revoked() {
		t.Errorf("%v, %v", res, err)
	}
	if got := authState(t, s); got != "signed_out" || receiverOpen(s.d) || keychain.Len() != 0 {
		t.Errorf("%s, %d items", got, keychain.Len())
	}
}

func TestALoginThatNobodyWaitsForStops(t *testing.T) {
	s, p, keychain, settings := newAuthHarness(t)
	began, err := s.BeginLogin(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.FinishLogin(ctx, &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}); err == nil {
		t.Error("it finished")
	}
	<-s.d.auth.now.done
	if p.Agree(began.GetAddress()) == nil || keychain.Len() != 0 {
		t.Error("the port is still open")
	}
	// A later one takes the place of one before.
	first, err := s.BeginLogin(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if email, err := logIn(t, s, p, ""); err != nil || email == "" {
		t.Error(err)
	}
	if _, err := s.FinishLogin(t.Context(), &daemonv1.AuthServiceFinishLoginRequest{Attempt: first.GetAttempt()}); err == nil {
		t.Error("the first one finished")
	}
	// Other settings: the person of before has to sign in again.
	other := "other"
	settings.ClientId = &other
	if got := authState(t, s); got != "ended ada@example.org" {
		t.Error(got)
	}
	settings.RequiredClaims = nil
	if _, err := s.BeginLogin(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "herdsman auth setup") {
		t.Error(err)
	}
}

func TestOnlyATerminalChangesTheSignIn(t *testing.T) {
	s, p, keychain, _ := newAuthHarness(t)
	if _, err := logIn(t, s, p, ""); err != nil {
		t.Fatal(err)
	}
	browser := context.WithValue(t.Context(), browserKey{}, true)
	_, begin := s.BeginLogin(browser, nil)
	_, finish := s.FinishLogin(browser, &daemonv1.AuthServiceFinishLoginRequest{})
	_, logout := s.Logout(browser, nil)
	for _, err := range []error{begin, finish, logout} {
		if err == nil || !strings.Contains(err.Error(), "terminal") {
			t.Errorf("%v", err)
		}
	}
	if got := authState(t, s); got != "signed_in ada@example.org" {
		t.Error(got)
	}
	// An item without a person goes at the next start.
	if err := peopleStore(s).SignOut(); err != nil {
		t.Fatal(err)
	}
	if s.d.tidySignIn(); keychain.Len() != 0 {
		t.Error("the item is still there")
	}
}
