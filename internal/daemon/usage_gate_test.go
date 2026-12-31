package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// queues is all that a stop may not change any more: what waits, who is signed in and what
// they said yes to.
func (u *usageHarness) queues() (out []string) {
	u.t.Helper()
	for _, query := range []string{"SELECT endpoint || event_id || body FROM usage_outbox", "SELECT org || sign_in || ended || signed_out FROM usage_person", "SELECT org || service FROM usage_personal"} {
		if err := u.d.acctDB.Query(query, nil, func(r store.Row) error { out = append(out, r.Text(0)); return nil }); err != nil {
			u.t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

// From the first sign of a stop on, nothing begins that changes a queue or a session.
func TestNothingChangesTheQueuesAfterTheSignOfAStop(t *testing.T) {
	people := func(u *usageHarness) peopleStore { return peopleStore{u.d, "acme"} }
	for name, late := range map[string]func(u *usageHarness, secret string) error{
		"the person's own switch": func(u *usageHarness, _ string) error {
			_, err := routeClient(t, u.harness).Usage.SetPersonal(t.Context(), &daemonv1.UsageServiceSetPersonalRequest{Org: "acme", Service: "claude"})
			return err
		},
		"a sign-in": func(u *usageHarness, _ string) error {
			_, err := people(u).SignIn(context.Background(), identity.Record{ID: "late", Person: identity.Person{Issuer: "i", Subject: "bob"}})
			return err
		},
		"a sign-out":                      func(u *usageHarness, _ string) error { return people(u).SignOut() },
		"the end of a sign-in":            func(u *usageHarness, _ string) error { return people(u).End() },
		"other settings":                  func(u *usageHarness, _ string) error { u.setOrgs(nil); u.d.checkUsage(); return errStopping },
		"a heartbeat":                     func(u *usageHarness, _ string) error { u.d.retryUsage(); return errStopping },
		"a start":                         func(u *usageHarness, _ string) error { _, err := u.d.usage.reserve("late", "claude", "a"); return err },
		"a start in the place of another": func(u *usageHarness, _ string) error { _, err := u.d.usage.reserve("begun", "claude", "a"); return err },
		"the confirmation of one": func(u *usageHarness, _ string) error {
			return u.d.usage.confirm("begun", u.d.usage.url(), u.clock.Now())
		},
		"a message of an agent": func(u *usageHarness, secret string) error { return u.answer(secret) },
	} {
		t.Run(name, func(t *testing.T) {
			u := newUsageHarness(t)
			u.signIn("ada")
			agreeFor(t, u.d, "acme", "claude", "https://a.example", "https://b.example")
			secret := u.begin("claude")
			if _, err := u.d.usage.reserve("begun", "claude", "a"); err != nil {
				t.Fatal(err)
			}
			allow := u.refuse("INSERT")
			if u.limit(secret, "org") == nil { // A heartbeat would hand it over.
				t.Fatal("no error")
			}
			allow()
			u.d.readProc = processes("zsh", "zsh")
			before := u.queues()
			u.d.beginStop()
			if err := late(u, secret); err == nil || !errors.Is(err, usage.ErrOff) && !strings.Contains(err.Error(), errStopping.Error()) {
				t.Errorf("it was let in: %v", err)
			}
			if after := u.queues(); !slices.Equal(after, before) {
				t.Errorf("the queues changed from\n%q to\n%q", before, after)
			}
			if _, there := u.d.usage.sessions["begun"]; !there || !u.d.usage.group.Known(usage.KeyOf(secret)) {
				t.Error("the session is gone before the daemon has ended")
			}
		})
	}
}

// The checks of the switch are done outside the gate. A stop that begins meanwhile wins.
func TestAStopBeginsJustBeforeTheSwitchWrites(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	agreeFor(t, u.d, "acme", "claude", "https://a.example", "https://b.example")
	before := u.queues()
	read := processes("zsh", "zsh")
	u.d.readProc = func(pid int) (procFacts, error) {
		u.d.beginStop()
		return read(pid)
	}
	_, err := routeClient(t, u.harness).Usage.SetPersonal(t.Context(), &daemonv1.UsageServiceSetPersonalRequest{Org: "acme", Service: "claude"})
	if err == nil || !strings.Contains(err.Error(), errStopping.Error()) {
		t.Errorf("%v", err)
	}
	if after := u.queues(); !slices.Equal(after, before) {
		t.Errorf("the queues changed from\n%q to\n%q", before, after)
	}
}

// The settings can say no to an address when they are not applied any more.
func TestNothingIsSentByOlderSettingsDuringAStop(t *testing.T) {
	s, p := newAuthHarness(t)
	s.reportsTo("https://a.example")
	s.mustLogIn(p, "acme")
	at := send.Name{Org: "acme", Endpoint: "https://a.example"}
	s.d.beginStop()
	if !s.d.reportsGoTo(at) {
		t.Error("nothing goes out by the settings of before")
	}
	off := false
	s.settings.Store(&configv1.Usage{Enabled: &off, Orgs: s.settings.Load().Orgs})
	if s.d.reportsGoTo(at) {
		t.Error("reports go out though reporting is off")
	}
	if states, err := s.d.usage.senders.States(); err != nil || len(states) != 0 {
		t.Errorf("senders %v, %v", states, err)
	}
}

// answer asks for a message that the tool has to send again, and not for one that is unknown.
func (u *usageHarness) answer(secret string) error {
	if code := u.post(secret, "line", []byte("{}")); code != http.StatusServiceUnavailable {
		return nil
	}
	return errStopping
}

// What is inside when the stop begins is waited for, but only for a while. When it comes
// back after that, it changes nothing.
func TestAStopWaitsForWhatIsInside(t *testing.T) {
	for name, hangs := range map[string]bool{"it ends": false, "it hangs": true} {
		t.Run(name, func(t *testing.T) {
			u := newUsageHarness(t)
			u.signIn("ada")
			agreeFor(t, u.d, "acme", "claude", "https://a.example", "https://b.example")
			u.d.usage.gate.limit = 5 * time.Second
			if hangs {
				u.d.usage.gate.limit = 100 * time.Millisecond
			}
			d, inside, release := u.d, make(chan error, 1), make(chan struct{})
			if !d.usage.gate.enter() {
				t.Fatal("not let in")
			}
			go func() {
				defer d.usage.gate.leave()
				<-release
				inside <- d.ops.Read(func(c store.Conn) error { return store.SignOutUsage(c, "acme") })
			}()
			stopped := make(chan struct{})
			begun := time.Now()
			go func() { u.stop(); close(stopped) }()
			if hangs {
				<-stopped
				if took := time.Since(begun); took > 4*time.Second {
					t.Errorf("the stop took %v", took)
				}
				if !strings.Contains(u.logged(), "something does not end") {
					t.Error("nobody says so")
				}
				close(release)
			} else {
				select {
				case <-stopped:
					t.Error("the stop did not wait")
				case <-time.After(300 * time.Millisecond):
				}
				close(release)
				<-stopped
			}
			if err := <-inside; (err != nil) != hangs {
				t.Errorf("what was inside: %v", err)
			}
			u.start()
			if _, there, err := store.ReadUsagePerson(u.d.acctDB, "acme"); err != nil || there != hangs {
				t.Errorf("signed in: %v, %v", there, err)
			}
		})
	}
}

// The time of the usage begins with the first sign of a stop, and not where its part comes.
func TestTheTimeOfAStopBeginsWithItsSign(t *testing.T) {
	g := gate{limit: time.Hour}
	g.close()
	g.until = g.until.Add(-50 * time.Minute)
	g.close()
	if left := g.left(); left > 10*time.Minute {
		t.Errorf("%v is left after a second sign", left)
	}
}

// The port and the senders get their time also when the rest of the stop took all of it.
func TestTimeIsKeptForWhatCloses(t *testing.T) {
	u := newUsageHarness(t)
	u.d.usage.gate.close()
	u.d.usage.gate.until = time.Now().Add(-time.Minute)
	u.d.usage.mu.Lock()
	time.AfterFunc(100*time.Millisecond, u.d.usage.mu.Unlock)
	if !u.d.stopUsage() {
		t.Error("it did not wait")
	}
}

// Whatever holds the locks inside the gate, the port, the senders and their requests end.
func TestWhatHangsInsideHoldsUpNothingElse(t *testing.T) {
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
	u := &s.d.usage
	port := u.server.Port()
	u.gate.limit = 500 * time.Millisecond
	if !u.gate.enter() {
		t.Fatal("not let in")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	s.d.usageApp.mu.Lock()
	defer s.d.usageApp.mu.Unlock()
	defer u.gate.leave()
	s.inner.stop()
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Error("the request goes on")
	}
	other, err := net.Listen("tcp4", net.JoinHostPort(receiver.Host, strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("the port is not free: %v", err)
	}
	defer other.Close()
	if _, err := u.opening.open(func() (*receiver.Server, error) { t.Error("it opens again"); return nil, nil }); !errors.Is(err, errStopping) {
		t.Error(err)
	}
}

// stuckSecrets does not answer for some items.
type stuckSecrets struct {
	identity.Secrets
	mu    sync.Mutex
	stuck []string
}

func (s *stuckSecrets) Load(ctx context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	stuck := slices.Contains(s.stuck, name)
	s.mu.Unlock()
	if stuck {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.Secrets.Load(ctx, name)
}

// An organisation does not wait for the keychain's answer about another one.
func TestTheSignInsAreCheckedBesideEachOther(t *testing.T) {
	s, p := newAuthHarness(t)
	one := proto.CloneOf(s.settings.Load().Orgs["acme"])
	s.set(func(orgs map[string]*configv1.UsageOrg) {
		for _, name := range []string{"a-stuck", "b-stuck"} {
			orgs[name] = proto.CloneOf(one)
			orgs[name].CompanyAccounts = nil
		}
	})
	for _, org := range []string{"a-stuck", "acme", "b-stuck"} {
		if _, err := s.logIn(p, org, ""); err != nil {
			t.Fatal(err)
		}
	}
	s.inner.cfg.Secrets = &stuckSecrets{Secrets: s.keychain, stuck: []string{"sign-in/a-stuck", "sign-in/b-stuck"}}
	s.inner.restart()
	s.authRPC = authRPC{s.inner.d}
	// The port is open before that too, for what the last daemon left.
	for deadline := time.Now().Add(5 * time.Second); !s.open() || !s.d.signInChecked("acme"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it waits for the others")
		}
	}
	if s.d.signInChecked("a-stuck") || s.d.signInChecked("b-stuck") {
		t.Error("another one is checked")
	}
}
