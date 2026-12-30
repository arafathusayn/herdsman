package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// nothingLeft checks that a start that does not count left nothing. secret is that of
// its session, when it had one. A session ends when the daemon is done with the start,
// which can be a moment after the tool runs.
func nothingLeft(t *testing.T, d *Daemon, secret string) {
	t.Helper()
	sessions := len(secretsOf(d))
	for end := time.Now().Add(10 * time.Second); sessions != 0 && time.Now().Before(end); sessions = len(secretsOf(d)) {
		time.Sleep(time.Millisecond)
	}
	if sessions != 0 || secret != "" && d.usage.group.Known(usage.KeyOf(secret)) {
		t.Errorf("%d sessions are left, or the secret is good", sessions)
	}
	if left, _ := filepath.Glob(filepath.Join(d.usageApp.root(), "*", "secret*")); len(left) != 0 {
		t.Errorf("a secret is left: %v", left)
	}
}

func eventsOf(t *testing.T, d *Daemon) (out []string) {
	t.Helper()
	events, err := store.NextUsageEvents(d.acctDB, store.UsageQueue{Org: "acme", Endpoint: "https://a.example"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		out = append(out, string(e.Body))
	}
	return out
}

// secretsOf are those of the sessions that there are now, one for each. It is empty for
// a tool on core that runs, because nobody but the tool has it then.
func secretsOf(d *Daemon) (out []string) {
	d.usage.mu.Lock()
	defer d.usage.mu.Unlock()
	for id, one := range d.usage.sessions {
		file, _ := os.ReadFile(d.usageApp.secret(id))
		out = append(out, cmp.Or(one.secret, strings.TrimSpace(string(file))))
	}
	return out
}

// terminalOf is a core that has one terminal.
type terminalOf func() hc.Terminal

func (f terminalOf) Get(context.Context, string) (hc.Terminal, error) { return f(), nil }

// coreStart is one launch on the daemon's own launch socket. The test is its wrapper.
type coreStart struct {
	*harness
	settings   *configv1.Usage
	conn       net.Conn
	pid        uint32
	registered func() error
	outcomes   <-chan core.Outcome
}

func newCoreStart(t *testing.T) *coreStart {
	t.Helper()
	settings, _ := usageSettings(t)
	s := &coreStart{settings: settings, registered: func() error { return nil }}
	var w *coretest.World
	s.harness, w = newCoreHarnessWith(t, func(cfg *Config) {
		cfg.Usage = func() (*configv1.Usage, error) { return settings, nil }
		cfg.HoldUsage = true
		cfg.Core.Peer = func(net.Conn) (int, error) { return int(s.pid), nil }
	})
	signInFor(t, s.d, "acme", usageOrg(), "ada")
	s.pid = uint32(w.Procs.Add(w.Holder, "herdsman", "launch"))
	pid := s.pid
	reg, err := s.d.coreRT().launchRegistrar()
	if err != nil {
		t.Fatal(err)
	}
	id := runtime.NewExecutionID()
	l := core.Launch{Intent: "intent", Execution: id, AgentName: "harbor", Kind: "claude", Descriptor: launch.CoreDescriptor{Intent: "intent", Execution: id, Kind: "claude", Harness: []string{"/opt/claude"}}}
	s.outcomes = reg.Arm(core.Arm{Launch: l, Address: "t1", Registered: func(context.Context, runtime.ProcessEvidence) error { return s.registered() },
		Core: terminalOf(func() hc.Terminal {
			return hc.Terminal{Address: "t1", State: "live", PID: &pid, Labels: map[string]string{herdrapp.LabelExecution: id}}
		})})
	if s.conn, err = net.DialTimeout("unix", s.d.launchSocket(), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.conn.Close() })
	_ = s.conn.SetDeadline(time.Now().Add(10 * time.Second))
	if hello := s.call(launch.WrapRequest{Op: launch.WrapAuthenticate, Protocol: launch.WrapProtocol}); !hello.OK || hello.Reporting == nil {
		t.Fatalf("%+v", hello)
	}
	return s
}

func (s *coreStart) send(req launch.WrapRequest) {
	s.t.Helper()
	req.Intent = "intent"
	if err := json.NewEncoder(s.conn).Encode(req); err != nil {
		s.t.Fatal(err)
	}
}

func (s *coreStart) call(req launch.WrapRequest) (rep launch.WrapReply) {
	s.t.Helper()
	s.send(req)
	if err := json.NewDecoder(s.conn).Decode(&rep); err != nil {
		s.t.Fatal(err)
	}
	return rep
}

// Whatever becomes of a launch on core, the session that was made for it ends.
func TestEveryWayOutOfAStartOnCore(t *testing.T) {
	register := launch.WrapRequest{Op: launch.WrapRegister, Reports: true}
	for name, way := range map[string]func(*coreStart){
		"the wrapper goes away":   func(s *coreStart) { _ = s.conn.Close() },
		"the prelude fails":       func(s *coreStart) { s.call(launch.WrapRequest{Op: launch.WrapFailed, Reason: "x"}) },
		"it asks something else":  func(s *coreStart) { s.call(launch.WrapRequest{Op: "x"}) },
		"it says no more":         func(s *coreStart) { _, _ = s.conn.Write([]byte("{\n")) },
		"it says why it does not": func(s *coreStart) { s.call(launch.WrapRequest{Op: launch.WrapRegister, Unreported: "x"}) },
		"it does not say why":     func(s *coreStart) { s.call(launch.WrapRequest{Op: launch.WrapRegister}) },
		"it is not recorded": func(s *coreStart) {
			s.registered = func() error { return errors.New("full") }
			s.call(register)
		},
		"another sign-in": func(s *coreStart) { signInFor(s.t, s.d, "acme", usageOrg(), "bob"); s.call(register) },
		"nobody signed in": func(s *coreStart) {
			if err := store.SignOutUsage(s.d.acctDB, "acme"); err != nil {
				s.t.Error(err)
			}
			s.call(register)
		},
		"another port": func(s *coreStart) {
			port := int32(freePort(s.t.(*testing.T)))
			s.settings.ReceiverPort = &port
			s.d.checkUsage()
			s.call(register)
		},
		"it is switched off": func(s *coreStart) {
			off := false
			s.settings.Enabled = &off
			s.d.checkUsage()
			s.call(register)
		},
		"the daemon stops": func(s *coreStart) { _ = s.conn.Close(); s.stop() },
	} {
		t.Run(name, func(t *testing.T) {
			s := newCoreStart(t)
			secrets := secretsOf(s.d)
			if len(secrets) != 1 {
				t.Fatalf("%d sessions", len(secrets))
			}
			way(s)
			for end := time.Now().Add(3 * time.Second); len(secretsOf(s.d)) != 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			}
			nothingLeft(t, s.d, secrets[0])
			if name != "the daemon stops" {
				if events := eventsOf(t, s.d); len(events) != 0 {
					t.Errorf("%v", events)
				}
			}
		})
	}
	// The person was active then, so only the session has to end.
	t.Run("the answer does not arrive", func(t *testing.T) {
		s := newCoreStart(t)
		gone := make(chan struct{})
		s.registered = func() error { <-gone; return nil }
		secret := secretsOf(s.d)[0]
		s.send(register)
		_ = s.conn.Close()
		close(gone)
		for end := time.Now().Add(3 * time.Second); (len(secretsOf(s.d)) != 0 || len(eventsOf(t, s.d)) == 0) && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		}
		nothingLeft(t, s.d, secret)
	})
	t.Run("it reports", func(t *testing.T) {
		s := newCoreStart(t)
		if rep := s.call(register); rep.Secret == "" {
			t.Fatalf("%+v", rep)
		}
		_ = s.conn.Close()
		time.Sleep(100 * time.Millisecond)
		if len(secretsOf(s.d)) != 1 || len(eventsOf(t, s.d)) != 1 {
			t.Error("it lost its session")
		}
	})
}

// The daemon needs the secret of a session only until it gave it to the tool.
func TestTheDaemonKeepsNoSecretOfATool(t *testing.T) {
	kept := func(d *Daemon) (one counted) {
		d.usage.mu.Lock()
		defer d.usage.mu.Unlock()
		for _, one = range d.usage.sessions {
		}
		return one
	}
	s := newCoreStart(t)
	before := kept(s.d)
	rep := s.call(launch.WrapRequest{Op: launch.WrapRegister, Reports: true})
	if rep.Secret == "" || rep.Secret != before.secret {
		t.Error("the tool did not get the secret of its session")
	}
	if after := kept(s.d); after.secret != "" || after.key != usage.KeyOf(rep.Secret) {
		t.Error("the daemon still has the secret of a tool on core, or it lost the session")
	}

	a := newAppHarness(t)
	a.signIn("ada")
	a.before = func() {
		if one := kept(a.d); one.secret != "" || one.agent == "" {
			t.Error("the daemon has the secret of a start in the app, or no session")
		}
	}
	_, secret := a.reporting()
	if one := kept(a.d); one.secret != "" || one.key != usage.KeyOf(secret) {
		t.Error("the daemon has the secret of a tool in the app, or it lost the session")
	}
}

// A tool on core begins with its registration, and one in the app when the app is
// asked for it.
func TestTheDayOfAStartAtMidnight(t *testing.T) {
	const night = 15*time.Hour + 59*time.Minute + 58*time.Second // from the 08:00 of the test clock
	want := func(d *Daemon, day string) {
		t.Helper()
		if events := eventsOf(t, d); len(events) != 1 || !strings.Contains(events[0], `"time":"`+day) {
			t.Errorf("%v, want %s", events, day)
		}
	}
	s := newCoreStart(t)
	s.clock.Add(night)
	s.call(launch.WrapRequest{Op: launch.WrapRegister, Reports: true})
	want(s.d, "2027-01-15T")
	s = newCoreStart(t)
	s.clock.Add(night + 5*time.Second)
	s.call(launch.WrapRequest{Op: launch.WrapRegister, Reports: true})
	want(s.d, "2027-01-16T")

	a := newAppHarness(t)
	a.signIn("ada")
	a.clock.Add(night)
	a.before = func() { a.clock.Add(5 * time.Second) }
	a.reporting()
	want(a.d, "2027-01-15T")
	a = newAppHarness(t)
	a.signIn("ada")
	a.clock.Add(night)
	a.d.usageApp.find = func(string, string, []string) (attach.Found, error) {
		a.clock.Add(5 * time.Second)
		return attach.Found{}, nil
	}
	a.reporting()
	want(a.d, "2027-01-16T")
}

// The same for a start in the app. Its line has sent numbers already.
func TestEveryWayOutOfAStartInTheApp(t *testing.T) {
	early := func(a *appHarness, over bool) {
		for _, secret := range secretsOf(a.d) {
			a.post(secret, "line", usagetest.Antigravity("x", 0, 0, 0))
			if got := a.post(secret, "line", usagetest.Antigravity("x", 8, 100, 8)); got != http.StatusOK && !(over && got == http.StatusNotFound) {
				a.t.Errorf("its line: %d", got)
			}
		}
	}
	found := func(a *appHarness, f func()) {
		a.d.usageApp.find = func(string, string, []string) (attach.Found, error) { f(); return attach.Found{}, nil }
	}
	off := func(a *appHarness) {
		no := false
		a.mu.Lock()
		a.settings = &configv1.Usage{Enabled: &no}
		a.mu.Unlock()
		a.d.checkUsage()
	}
	for name, c := range map[string]struct {
		prepare func(*appHarness)
		before  func(*appHarness)
		as      bool // it starts as it was
		either  bool // or not, as the one or the other is first
		fails   bool
	}{
		"its settings cannot be read": {as: true, prepare: func(a *appHarness) {
			a.d.usageApp.find = func(string, string, []string) (attach.Found, error) {
				return attach.Found{}, attach.ErrUnreadable
			}
		}},
		"its settings are late": {as: true, prepare: func(a *appHarness) {
			found(a, func() { time.Sleep(appPrepare + 200*time.Millisecond) })
		}},
		"switched off while it prepares": {as: true, prepare: func(a *appHarness) { found(a, func() { off(a) }) }},
		"closed while it prepares": {as: true, prepare: func(a *appHarness) {
			found(a, func() { a.d.usageApp.Stopped(a.srv.Socket, a.pane) })
		}},
		// The lock of the settings holds up what comes after the find.
		"closed while it writes": {either: true, prepare: func(a *appHarness) {
			found(a, func() {
				a.d.usage.mu.Lock()
				go func() {
					time.Sleep(50 * time.Millisecond)
					go a.d.usageApp.Stopped(a.srv.Socket, a.pane)
					time.Sleep(50 * time.Millisecond)
					a.d.usage.mu.Unlock()
				}()
			})
		}},
		"closed before the app answers":  {before: func(a *appHarness) { a.d.usageApp.Stopped(a.srv.Socket, a.pane) }},
		"another sign-in":                {before: func(a *appHarness) { a.signIn("bob") }},
		"switched off before the answer": {before: off},
		"its process is not known":       {prepare: func(a *appHarness) { a.runs = func([]string) {} }},
		"its process is gone":            {before: func(a *appHarness) { a.procs.Kill(a.pid) }},
		"the app says no": {fails: true, prepare: func(a *appHarness) {
			a.srv.Handle("agent.start", func(map[string]any) (any, string) { early(a, false); return nil, "timeout" })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			agreeFor(t, a.d, "acme", "antigravity", "https://a.example", "https://b.example")
			if c.prepare != nil {
				c.prepare(a)
			}
			var secrets []string
			a.before = func() {
				secrets = secretsOf(a.d)
				early(a, c.either) // The pane can close before its line comes.
				if c.before != nil {
					c.before(a)
				}
			}
			_, err := a.provider().EnsureExecution(t.Context(), runtime.Intent{Name: "harbor-orchestrator", Kind: "agy", Cwd: a.home, Timeout: time.Second, Pane: a.pane, Args: []string{"-c"}})
			if (err != nil) != c.fails {
				t.Fatal(err)
			}
			if !c.fails && !c.either && slices.Equal(a.args, []string{"-c"}) != c.as {
				t.Errorf("it starts with %q", a.args)
			}
			a.eventually("the end of its session", func() bool { return len(secretsOf(a.d)) == 0 && a.settled() >= 0 })
			time.Sleep(200 * time.Millisecond) // what is late, and some looks of the scheduler
			nothingLeft(t, a.d, strings.Join(secrets, ""))
			if events := eventsOf(t, a.d); len(events) != 0 {
				t.Errorf("%v", events)
			}
		})
	}
	for name, hold := range map[string]func(a *appHarness, stop func()){
		"the daemon stops while it prepares": func(a *appHarness, stop func()) { found(a, stop) },
		"the daemon stops before the answer": func(a *appHarness, stop func()) { a.before = stop },
		"the daemon stops during the look": func(a *appHarness, stop func()) {
			a.before = func() { a.procs.looking.Store(&stop) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			stopped, once := make(chan struct{}), make(chan struct{}, 1)
			once <- struct{}{}
			hold(a, func() {
				select {
				case <-once:
					go func() { a.harness.stop(); close(stopped) }()
					time.Sleep(200 * time.Millisecond)
				default:
				}
			})
			_, _ = a.provider().EnsureExecution(t.Context(), runtime.Intent{Name: "x", Kind: "agy", Cwd: a.home, Timeout: time.Second, Pane: a.pane})
			<-stopped
			time.Sleep(100 * time.Millisecond)
			nothingLeft(t, a.d, "")
		})
	}
}

// An organisation that came later has nothing to do with a session of before.
func TestTheStatusOfAnOrganisationHasOnlyItsSessions(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	_, secret := a.reporting()
	other := usageOrg("antigravity")
	other.Endpoints = []string{"https://other.example"}
	a.mu.Lock()
	a.settings = &configv1.Usage{Enabled: a.settings.Enabled, ReceiverPort: a.settings.ReceiverPort, Orgs: map[string]*configv1.UsageOrg{"acme": a.settings.Orgs["acme"], "other": other}}
	a.mu.Unlock()
	signInFor(t, a.d, "other", other, "ada-there")
	for org, want := range map[string]int{"acme": 1, "other": 0, "": 1} {
		got, err := usageRPC{a.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{Org: org})
		if err != nil || len(got.GetNoNumbersYet()) != want {
			t.Errorf("%q: %v, %v", org, got.GetNoNumbersYet(), err)
		}
	}
	if a.line(secret) != http.StatusOK || a.sessions() != 1 {
		t.Error("it does not report any more")
	}
}

func TestASessionOfAServiceThatWasTakenOutIsNotListed(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	a.reporting()
	listed := func() int {
		got, err := usageRPC{a.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return len(got.GetNoNumbersYet())
	}
	if listed() != 1 {
		t.Fatal("the session is not listed while its service is reported")
	}
	acme := usageOrg("claude")
	acme.Endpoints = a.settings.Orgs["acme"].Endpoints
	a.mu.Lock()
	a.settings = &configv1.Usage{Enabled: a.settings.Enabled, ReceiverPort: a.settings.ReceiverPort, Orgs: map[string]*configv1.UsageOrg{"acme": acme}}
	a.mu.Unlock()
	for end := time.Now().Add(5 * time.Second); listed() != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the session is still listed as counted")
		}
	}
}
