package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// reportWaits is the clock of the senders. A wait ends when a test says so.
type reportWaits struct{ begun chan reportWait }

type reportWait struct {
	long time.Duration
	over chan time.Time
}

func (reportWaits) Now() time.Time { return time.Unix(1_800_000_000, 0) }

func (w reportWaits) After(d time.Duration) <-chan time.Time {
	wait := reportWait{long: d, over: make(chan time.Time, 1)}
	w.begun <- wait
	return wait.over
}

// next returns the next wait that a sender begins, so that its work is done.
func (w reportWaits) next(t *testing.T) reportWait {
	t.Helper()
	select {
	case wait := <-w.begun:
		return wait
	case <-time.After(20 * time.Second):
		t.Fatal("no sender waits")
		return reportWait{}
	}
}

// look lets this many senders look at their queues once, and waits for them.
func (h *authHarness) look(senders int) {
	h.t.Helper()
	var waits []reportWait
	for range senders {
		waits = append(waits, h.waits.next(h.t))
	}
	for _, w := range waits {
		w.over <- time.Time{}
	}
	for i := range waits { // They wait again.
		waits[i] = h.waits.next(h.t)
	}
	for _, w := range waits { // For the next look.
		h.waits.begun <- w
	}
}

// reportSink is an address that takes reports.
type reportSink struct {
	*httptest.Server
	mu      sync.Mutex
	reports []string // "<who the token is for> <event.id>"
}

func startReportSink(t *testing.T, before func(w http.ResponseWriter) bool) *reportSink {
	t.Helper()
	s := &reportSink{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if before != nil && !before(w) {
			return
		}
		var claims struct {
			Email string `json:"email"`
		}
		if parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "."); len(parts) == 3 {
			middle, _ := base64.RawURLEncoding.DecodeString(parts[1])
			_ = json.Unmarshal(middle, &claims)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, piece := range strings.Split(string(raw), `{"key":"event.id","value":{"stringValue":"`) {
			if i > 0 {
				id, _, _ := strings.Cut(piece, `"`)
				s.reports = append(s.reports, claims.Email+" "+id)
			}
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *reportSink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.reports)
	slices.Sort(out)
	return out
}

// report queues reports as the tools' numbers do.
func (h *authHarness) report(org string, events ...usage.Event) {
	h.t.Helper()
	rules := usage.Rules{Endpoints: h.settings.Load().GetOrgs()[org].GetEndpoints()}
	for i := range events {
		if events[i].Name == "" {
			events[i].Name = usage.EventActive
		}
		events[i].Time = h.d.now()
	}
	if err := usagetest.Queue(outbox.New(h.d.acctDB, org), rules, "claude", events...); err != nil {
		h.t.Fatal(err)
	}
}

func (h *authHarness) usage(org string) *daemonv1.UsageServiceStatusResponse {
	h.t.Helper()
	got, err := usageRPC{h.d}.Status(h.t.Context(), &daemonv1.UsageServiceStatusRequest{Org: org})
	if err != nil {
		h.t.Fatal(err)
	}
	return got
}

func (h *authHarness) waiting(org string) int64 {
	h.t.Helper()
	n := int64(0)
	for _, a := range h.usage(org).GetOrgs()[0].GetAddresses() {
		n += a.GetWaiting()
	}
	return n
}

func (h *authHarness) mustLogIn(p *oidctest.Provider, org string) {
	h.t.Helper()
	if _, err := h.logIn(p, org, ""); err != nil {
		h.t.Fatal(err)
	}
}

// reportsTo sets the addresses of acme.
func (h *authHarness) reportsTo(endpoints ...string) {
	h.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].Endpoints = endpoints })
}

func want(t *testing.T, what string, got []string, wanted ...string) {
	t.Helper()
	if !slices.Equal(got, wanted) {
		t.Errorf("%s: %q, want %q", what, got, wanted)
	}
}

// Two organisations with their own people, and one of them with two addresses, of
// which one is down.
func TestReportsReachTheirOrganisationsAlone(t *testing.T) {
	s, p := newAuthHarness(t)
	there := oidctest.Start(t, "ada@other.example", s.d.now)
	there.Be("ada@other.example", "other.example")
	a, b := startReportSink(t, nil), startReportSink(t, nil)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	other := usageOrg("claude")
	other.Issuer, other.RequiredClaims, other.Endpoints, other.CompanyAccounts = &there.URL, map[string]string{"hd": "other.example"}, []string{b.URL}, nil
	s.reportsTo(a.URL, down.URL)
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["other"] = other })
	s.mustLogIn(p, "acme")
	s.mustLogIn(there, "other")
	s.report("acme", usage.Event{ID: "1"}, usage.Event{ID: "2"})
	s.report("other", usage.Event{ID: "3"})
	s.look(3)
	want(t, "acme", a.got(), "ada@example.org 1", "ada@example.org 2")
	want(t, "other", b.got(), "ada@other.example 3")

	got := s.usage("")
	if !got.GetEnabled() || got.GetProblem() != "" || len(got.GetOrgs()) != 2 {
		t.Fatal(got)
	}
	up, broken := got.GetOrgs()[0].GetAddresses()[0], got.GetOrgs()[0].GetAddresses()[1]
	if up.GetWaiting() != 0 || up.GetLastSuccess() == 0 || up.GetProblem() != "" {
		t.Errorf("up: %v", up)
	}
	if broken.GetWaiting() != 2 || broken.GetLastSuccess() != 0 || broken.GetProblem() == "" || broken.GetAdvice() == "" || broken.GetStopped() {
		t.Errorf("down: %v", broken)
	}
}

// The end does not wait for an address that hangs, and what it had is sent after
// the next start.
func TestTheEndDoesNotWaitForARequest(t *testing.T) {
	s, p := newAuthHarness(t)
	asked, end := make(chan struct{}, 9), make(chan struct{})
	var answers atomic.Bool
	sink := startReportSink(t, func(http.ResponseWriter) bool {
		if answers.Load() {
			return true
		}
		asked <- struct{}{}
		<-end
		return false
	})
	release := sync.OnceFunc(func() { close(end) })
	t.Cleanup(release)
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	first.over <- time.Time{}
	<-asked
	began := time.Now()
	s.inner.stop()
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the end took %v", took)
	}
	answers.Store(true)
	release()
	sink.CloseClientConnections()
	s.restart()
	s.waits.next(t)
	want(t, "after the start", sink.got(), "ada@example.org 1")
	if n := s.waiting("acme"); n != 0 {
		t.Errorf("%d reports wait", n)
	}
}

// slowKeychain hangs, whatever its caller wants.
type slowKeychain struct {
	*oidctest.Keychain
	asked, end chan struct{}
}

func (k slowKeychain) Load(ctx context.Context, name string) ([]byte, error) {
	k.asked <- struct{}{}
	<-k.end
	return k.Keychain.Load(ctx, name)
}

func TestTheEndDoesNotWaitForTheKeychain(t *testing.T) {
	s, p := newAuthHarness(t)
	sink := startReportSink(t, nil)
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	hang := slowKeychain{Keychain: s.keychain, asked: make(chan struct{}, 9), end: make(chan struct{})}
	first := s.waits.next(t)
	s.d.account("acme").Secrets = hang
	s.inner.clock.Add(2 * time.Hour) // The token has to be renewed.
	s.report("acme", usage.Event{ID: "1"})
	first.over <- time.Time{}
	<-hang.asked
	began := time.Now()
	s.inner.stop()
	if took := time.Since(began); took > stopWait+10*time.Second {
		t.Errorf("the end took %v", took)
	}
	close(hang.end) // It comes back to a daemon that is gone.
	s.d.auth.renewals.Wait()
	want(t, "the address", sink.got())
	s.restart()
	s.waits.next(t)
	want(t, "after the start", sink.got(), "ada@example.org 1")
}

// Nothing goes anywhere while reporting is off, or without a person.
func TestNothingIsSentWhenItIsNotWanted(t *testing.T) {
	s, p := newAuthHarness(t)
	connected := make(chan struct{}, 9)
	sink := httptest.NewUnstartedServer(http.NotFoundHandler())
	sink.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connected <- struct{}{}
		}
	}
	sink.Start()
	defer sink.Close()
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	off := false
	s.settings.Store(&configv1.Usage{Enabled: &off, Orgs: s.settings.Load().Orgs})
	first.over <- time.Time{} // The sender looks before the daemon does.
	s.restart()
	if got := s.usage(""); got.GetEnabled() || got.GetOrgs()[0].GetAddresses()[0].GetWaiting() != 1 {
		t.Errorf("%v", got)
	}
	if states, err := s.d.usage.senders.States(); err != nil || len(states) != 0 || s.open() {
		t.Errorf("senders %v, %v, port open: %v", states, err, s.open())
	}
	on := true
	s.settings.Store(&configv1.Usage{Enabled: &on, ReceiverPort: s.settings.Load().ReceiverPort, Orgs: s.settings.Load().Orgs})
	if _, err := s.Logout(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	s.restart()
	if states, err := s.d.usage.senders.States(); err != nil || len(states) != 0 {
		t.Errorf("senders %v, %v", states, err)
	}
	if len(connected) != 0 {
		t.Error("something connected to the address")
	}
}

// A sender that looks after the settings changed, and before the daemon did, goes by
// the new ones.
func TestSendingFollowsTheSettingsAtOnce(t *testing.T) {
	s, p := newAuthHarness(t)
	before, after := startReportSink(t, nil), startReportSink(t, nil)
	s.reportsTo(before.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	s.reportsTo(after.URL)
	first.over <- time.Time{}
	second := s.waits.next(t) // the sender of the new address
	want(t, "the address of before", before.got())

	// The account goes to another organisation.
	s.report("acme", usage.Event{ID: "2", About: []string{"company:gone"}}, usage.Event{ID: "3"})
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].CompanyAccounts = nil })
	second.over <- time.Time{}
	s.waits.next(t)
	want(t, "the new address", after.got(), "ada@example.org 3")
}

// What was answered makes room, so only reports that wait fill a queue.
func TestTheStatusSaysWhenAQueueIsFull(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.reportsTo("https://a.example")
	s.mustLogIn(p, "acme")
	if _, err := s.d.acctDB.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO usage_outbox(org, endpoint, event_id, body, state) SELECT 'acme', 'https://a.example', i, X'31', iif(i = 1, 'sent', 'queued') FROM n`, store.UsageOutboxRows); err != nil {
		t.Fatal(err)
	}
	for _, full := range []bool{false, true} {
		if got := s.usage("acme").GetOrgs()[0].GetAddresses()[0]; got.GetFull() != full {
			t.Errorf("with %d that wait, full is %v", got.GetWaiting(), got.GetFull())
		}
		s.report("acme", usage.Event{ID: "new"})
	}
}

// A request that is under way ends when its organisation leaves the settings, and its
// reports are gone with it.
func TestARequestEndsWithItsOrganisation(t *testing.T) {
	s, p := newAuthHarness(t)
	asked, ended := make(chan struct{}, 9), make(chan struct{}, 9)
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
		<-r.Context().Done()
		ended <- struct{}{}
	}))
	defer sink.Close()
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	first.over <- time.Time{}
	<-asked
	s.set(func(orgs map[string]*configv1.UsageOrg) { delete(orgs, "acme") })
	s.d.checkUsage()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the request goes on")
	}
	if waiting, err := store.UsageOutboxOrgs(s.d.acctDB); err != nil || len(waiting) != 0 {
		t.Errorf("%v wait, %v", waiting, err)
	}
	if states, err := s.d.usage.senders.States(); err != nil || len(states) != 0 {
		t.Errorf("senders %v, %v", states, err)
	}
}

// A sign-in that the provider ended stops the reports and keeps what waits.
func TestAnEndedSignInKeepsTheReports(t *testing.T) {
	s, p := newAuthHarness(t)
	sink := startReportSink(t, nil)
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	s.inner.clock.Add(2 * time.Hour)
	p.End()
	first.over <- time.Time{}
	for deadline := time.Now().Add(20 * time.Second); s.open(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the port is still open")
		}
	}
	want(t, "the address", sink.got())
	if got := s.usage("acme").GetOrgs()[0]; got.GetSignIn() != "ended" || got.GetAddresses()[0].GetWaiting() != 1 {
		t.Errorf("%v", got)
	}
}

func TestTheOwnSwitch(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.reportsTo("https://a.example")
	s.d.readProc = processes("zsh", "zsh")
	r := routeClient(t, s.inner).Usage // Over the socket, as the kernel says who calls.
	req := &daemonv1.UsageServiceSetPersonalRequest{Service: "claude", On: true}
	refused := func(why string, req *daemonv1.UsageServiceSetPersonalRequest) {
		t.Helper()
		if _, err := r.SetPersonal(t.Context(), req); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%v, want %q", err, why)
		}
	}
	var caller route.Caller
	s.d.cfg.Core.Person = func(c route.Caller) error { caller = c; return errors.New("an agent") }
	refused("terminal", req)
	if caller.PID != os.Getpid() {
		t.Errorf("the caller is %+v", caller)
	}
	s.d.cfg.Core.Person = func(route.Caller) error { return nil }
	refused("herdsman auth login --org acme", req)
	s.mustLogIn(p, "acme")
	req.Revision = s.usage("acme").GetOrgs()[0].GetRevision()
	for name, ctx := range map[string]context.Context{"a browser": context.WithValue(t.Context(), browserKey{}, true), "no connection": t.Context()} {
		if _, err := (usageRPC{s.d}).SetPersonal(ctx, req); codeOf(err) != rpc.PermissionDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused("services", &daemonv1.UsageServiceSetPersonalRequest{Service: "codex", On: true})
	refused("run the command again", &daemonv1.UsageServiceSetPersonalRequest{Service: "claude", On: true})
	s.reportsTo("https://a.example", "https://b.example") // while the question is open
	refused("run the command again", req)
	s.reportsTo("https://a.example")
	s.mustLogIn(p, "acme")
	refused("run the command again", req)
	req.Revision = s.usage("acme").GetOrgs()[0].GetRevision()
	if got := s.usage("acme").GetOrgs()[0].GetPersonal(); len(got) != 0 {
		t.Fatal(got)
	}
	if _, err := r.SetPersonal(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	want(t, "on", s.usage("acme").GetOrgs()[0].GetPersonal(), "claude")
	want(t, "to ask again", s.usage("acme").GetOrgs()[0].GetPersonalUnconfirmed())
	s.reportsTo("https://a.example", "https://b.example")
	want(t, "on with another address", s.usage("acme").GetOrgs()[0].GetPersonal(), "claude")
	want(t, "to ask again for it", s.usage("acme").GetOrgs()[0].GetPersonalUnconfirmed(), "claude")
	services := func(names ...string) {
		s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].Services = names })
	}
	services("codex")
	want(t, "a service that left the settings", append(s.usage("acme").GetOrgs()[0].GetPersonal(), s.usage("acme").GetOrgs()[0].GetPersonalUnconfirmed()...))
	services("claude")
	s.reportsTo("https://a.example")
	refused("nothing was changed", &daemonv1.UsageServiceSetPersonalRequest{Service: "cluade"})

	// Off for all of them, with what waits about it. It needs no terminal.
	s.d.cfg.Core.Person = func(route.Caller) error { return errors.New("a script") }
	s.report("acme", usage.Event{ID: "1", Name: usage.EventTokens, Service: "claude", Personal: true}, usage.Event{ID: "2", Name: usage.EventActive},
		usage.Event{ID: "3", Name: usage.EventLimit, Service: "claude"})
	if res, err := r.SetPersonal(t.Context(), &daemonv1.UsageServiceSetPersonalRequest{Service: "claude"}); err != nil || !slices.Equal(res.GetOrgs(), []string{"acme"}) {
		t.Fatal(res, err)
	}
	if got := s.usage("acme").GetOrgs()[0]; len(got.GetPersonal()) != 0 || got.GetAddresses()[0].GetWaiting() != 2 {
		t.Errorf("%v", got)
	}
}

// No agent of a route changes the switch, in either direction.
func TestAnAgentHasNoOwnSwitch(t *testing.T) {
	enabled, port := true, int32(freePort(t))
	settings := &configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Orgs: map[string]*configv1.UsageOrg{"acme": usageOrg("claude")}}
	h, w, e := startOnCore(t, settings, true, nil)
	h.d.cfg.Core.Person = func(route.Caller) error { return nil }
	h.d.readProc = processes("zsh", "zsh")
	r := routeClient(t, h).Usage
	now, err := usageRPC{h.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	off := &daemonv1.UsageServiceSetPersonalRequest{Service: "claude"}
	on := &daemonv1.UsageServiceSetPersonalRequest{Service: "claude", On: true, Revision: now.GetOrgs()[0].GetRevision()}
	as(w, int(e.PID))
	for _, req := range []*daemonv1.UsageServiceSetPersonalRequest{on, off} {
		if _, err := r.SetPersonal(t.Context(), req); codeOf(err) != rpc.PermissionDenied || !strings.Contains(err.Error(), "an agent") {
			t.Errorf("on %v: %v", req.GetOn(), err)
		}
	}
	as(w, 1)
	for _, req := range []*daemonv1.UsageServiceSetPersonalRequest{on, off} {
		if _, err := r.SetPersonal(t.Context(), req); err != nil {
			t.Errorf("a person, on %v: %v", req.GetOn(), err)
		}
	}
}

// processes is a process table in which the caller and those above it run these
// programs. An empty name cannot be read.
func processes(names ...string) func(int) (procFacts, error) {
	return func(pid int) (procFacts, error) {
		i := 0
		if pid != os.Getpid() {
			i = pid - 1_000_000
		}
		if i >= len(names) {
			return procFacts{ppid: 0, tty: "??", Process: herdr.Process{Name: "login", Command: "login"}}, nil
		}
		if names[i] == "" {
			return procFacts{}, errors.New("it cannot be read")
		}
		return procFacts{ppid: 1_000_000 + i + 1, tty: "??", Process: herdr.Process{Name: names[i], Command: names[i]}}, nil
	}
}

// Off needs no terminal, but an agent has no say in it, wherever it runs.
func TestAnAgentOutsideOfARouteCannotSwitchItOff(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.reportsTo("https://a.example")
	s.mustLogIn(p, "acme")
	agreeFor(t, s.d, "acme", "claude", "https://a.example")
	r := routeClient(t, s.inner).Usage
	off := &daemonv1.UsageServiceSetPersonalRequest{Service: "claude"}
	for name, above := range map[string][]string{"an agent": {"zsh", "claude", "zsh"}, "unknown": {"zsh", ""}} {
		s.d.readProc = processes(above...)
		if _, err := r.SetPersonal(t.Context(), off); codeOf(err) != rpc.PermissionDenied {
			t.Errorf("%s: %v", name, err)
		}
		want(t, name, s.usage("acme").GetOrgs()[0].GetPersonal(), "claude")
	}
	s.d.readProc = processes("bash", "cron")
	if _, err := r.SetPersonal(t.Context(), off); err != nil {
		t.Errorf("a script of the person: %v", err)
	}
	want(t, "a script", s.usage("acme").GetOrgs()[0].GetPersonal())
}

// Switching it off ends a request that carries it.
func TestOffEndsTheRequest(t *testing.T) {
	s, p := newAuthHarness(t)
	asked, ended := make(chan struct{}, 9), make(chan struct{}, 9)
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
		<-r.Context().Done()
		ended <- struct{}{}
	}))
	defer sink.Close()
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	agreeFor(t, s.d, "acme", "claude", sink.URL)
	s.d.readProc = processes("zsh", "zsh")
	s.report("acme", usage.Event{ID: "1", Name: usage.EventTokens, Service: "claude", Personal: true})
	first.over <- time.Time{}
	<-asked
	if _, err := routeClient(t, s.inner).Usage.SetPersonal(t.Context(), &daemonv1.UsageServiceSetPersonalRequest{Service: "claude"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the request goes on")
	}
	s.waits.next(t) // It looked again, and nothing is left.
	if n := s.waiting("acme"); n != 0 || len(asked) != 0 {
		t.Errorf("%d wait, %d more requests", n, len(asked))
	}
}

func TestShowHasEverythingThatWaits(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.mustLogIn(p, "acme")
	events := make([]usage.Event, reportsPerPage)
	for i := range events {
		events[i] = usage.Event{ID: strings.Repeat("x", i+1), Attributes: map[string]any{"limit.used_percent": 42.5}, About: []string{"company:PLANTED"}}
	}
	s.report("acme", events...)
	pages, reports, page := 0, 0, ""
	for {
		got, err := usageRPC{s.d}.Show(t.Context(), &daemonv1.UsageServiceShowRequest{Page: page})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range got.GetReports() {
			if r.GetOrg() != "acme" || r.GetName() != usage.EventActive || r.GetAttributesJson() != `{"limit.used_percent":42.5}` || strings.Contains(r.String(), "PLANTED") {
				t.Fatalf("%v", r)
			}
		}
		pages, reports = pages+1, reports+len(got.GetReports())
		if page = got.GetNextPage(); page == "" {
			break
		}
	}
	if reports != 2*reportsPerPage || pages != 2 {
		t.Errorf("%d reports on %d pages", reports, pages)
	}
	if _, err := (usageRPC{s.d}).Show(t.Context(), &daemonv1.UsageServiceShowRequest{Page: "x"}); err == nil {
		t.Error("a page that nobody gave")
	}
	if _, err := (usageRPC{s.d}).Show(t.Context(), &daemonv1.UsageServiceShowRequest{Org: "nobody"}); err == nil {
		t.Error("an organisation that is not set up")
	}
}

func TestStatusHasTheLastPercentages(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.mustLogIn(p, "acme")
	limit := func(id, name string, percent float64, reset time.Duration) usage.Event {
		return usage.Event{ID: id, Name: usage.EventLimit, Service: "claude", Attributes: map[string]any{"service": "claude", "plan": "team", "limit.name": name, "limit.window_seconds": 18000,
			"limit.used_percent": percent, "limit.resets_at": s.d.now().Add(reset).Format(time.RFC3339Nano)}}
	}
	s.report("acme", limit("1", "five_hour", 40, time.Hour), limit("2", "five_hour", 41.5, time.Hour), limit("3", "seven_day", 90, -time.Hour))
	got := s.usage("acme").GetOrgs()[0].GetLimits()
	if len(got) != 1 || got[0].GetLimit() != "five_hour" || got[0].GetUsedPercent() != 41.5 || got[0].GetPlan() != "team" || got[0].GetWindowSeconds() != 18000 || got[0].GetResetsAt() == 0 {
		t.Errorf("%v", got)
	}
}

// A changed address is applied before the status says how it does, and only a sign-in
// that waits for the keychain blames it.
func TestStatusBlamesTheKeychainOnlyWhenItIsTheReason(t *testing.T) {
	s, p := newAuthHarness(t)
	s.reportsTo("https://a.example")
	s.mustLogIn(p, "acme")
	s.reportsTo("https://b.example")
	if a := s.usage("acme").GetOrgs()[0].GetAddresses()[0]; a.GetAddress() != "https://b.example" || a.GetProblem() != "" {
		t.Errorf("%v", a)
	}

	// The settings of a daemon change only while it has no sender that reads them.
	s, p = newAuthHarness(t)
	s.d.cfg.HoldUsage = true // There is no sender, for another reason.
	s.mustLogIn(p, "acme")
	s.d.cfg.Inspect = true
	s.reportsTo("https://c.example")
	if a := s.usage("acme").GetOrgs()[0].GetAddresses()[0]; a.GetAddress() != "https://c.example" || a.GetProblem() != "" {
		t.Errorf("a daemon that only reads: %v", a)
	}
	s.d.cfg.Inspect = false
	s.d.checkUsage()
	if a := s.usage("acme").GetOrgs()[0].GetAddresses()[0]; a.GetProblem() != "" {
		t.Errorf("without a sender: %v", a)
	}
	s.d.auth.mu.Lock()
	s.d.auth.unchecked = map[string]bool{"acme": true}
	s.d.auth.mu.Unlock()
	if a := s.usage("acme").GetOrgs()[0].GetAddresses()[0]; !strings.Contains(a.GetProblem(), "keychain") || a.GetAdvice() == "" {
		t.Errorf("%v", a)
	}
}

func TestStatusKeepsTheLastSuccessOfThePerson(t *testing.T) {
	s, p := newAuthHarness(t)
	sink := startReportSink(t, nil)
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	s.report("acme", usage.Event{ID: "1"})
	s.look(1)
	last := func() int64 { return s.usage("acme").GetOrgs()[0].GetAddresses()[0].GetLastSuccess() }
	on, off := s.settings.Load(), false
	s.settings.Store(&configv1.Usage{Enabled: &off, Orgs: on.Orgs, ReceiverPort: on.ReceiverPort})
	s.d.checkUsage()
	if last() == 0 {
		t.Error("it is not shown while reporting is off")
	}
	s.settings.Store(on)
	if last() == 0 {
		t.Error("it is forgotten when reporting is off for a moment")
	}
	// A sign-out that the database refuses is none.
	database := func(query string) {
		if err := s.d.ops.Read(func(c store.Conn) error { _, err := c.Exec(query); return err }); err != nil {
			t.Fatal(err)
		}
	}
	database("CREATE TRIGGER refuse BEFORE DELETE ON usage_outbox BEGIN SELECT RAISE(ABORT, 'no'); END")
	if _, err := s.Logout(t.Context(), nil); err == nil || last() == 0 {
		t.Errorf("%v, last success %d", err, last())
	}
	database("DROP TRIGGER refuse")
	// One that only the keychain cannot finish is one.
	s.keychain.Fail(errors.New("locked"))
	if _, err := s.Logout(t.Context(), nil); err == nil {
		t.Error("the keychain did it")
	}
	s.keychain.Fail(nil)
	s.mustLogIn(p, "acme")
	if last() != 0 {
		t.Error("it outlived the sign-out")
	}
}
