package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// appProcs is a process table with a hook before each list and each look.
type appProcs struct {
	*coretest.Procs
	listing, looking atomic.Pointer[func()]
}

func runHook(hook *atomic.Pointer[func()]) {
	if f := hook.Load(); f != nil {
		(*f)()
	}
}

func (p *appProcs) List(ctx context.Context) ([]core.Proc, error) {
	runHook(&p.listing)
	return p.Procs.List(ctx)
}

func (p *appProcs) Identify(pid int) (time.Time, error) {
	runHook(&p.looking)
	return p.Procs.Identify(pid)
}

// appHarness is a daemon, whose scheduler runs all the time, and a herdr app whose
// agents are processes of a fake table.
type appHarness struct {
	*usageHarness
	world *herdrtest.World
	procs *appProcs
	pane  string
	args  []string // what the last agent was started with
	pid   int
	// runs makes the processes of a start. Nil is the usual one.
	runs func(argv []string)
	// before is called when the app got a start and has not answered yet.
	before func()
}

func newAppHarness(t *testing.T) *appHarness {
	t.Helper()
	a := &appHarness{procs: &appProcs{Procs: coretest.NewProcs()}}
	a.usageHarness = newUsageHarness(t, func(cfg *Config) {
		cfg.HeartbeatEvery, cfg.Core.Procs = 40*time.Millisecond, a.procs
	})
	a.world = herdrtest.ServeWorld(a.fx)
	a.pane = a.world.AddPane("orchestrator", "")
	a.srv.Handle("agent.start", func(p map[string]any) (any, string) {
		a.args = []string{}
		for _, arg := range p["args"].([]any) {
			a.args = append(a.args, arg.(string))
		}
		argv := append([]string{"/opt/bin/" + p["kind"].(string)}, a.args...)
		a.pid = a.procs.Add(1, argv...)
		if a.runs != nil {
			a.runs(argv)
		} else {
			a.world.SetProgram(a.pane, a.pid, argv...)
		}
		if a.before != nil {
			a.before()
		}
		return map[string]any{"type": "agent_started", "agent": herdrtest.Agent(a.pane, "s")}, ""
	})
	return a
}

func (a *appHarness) provider() runtime.Provider {
	a.t.Helper()
	p, err := a.d.runtimeRegistry().Open(runtime.BackendTUI, a.srv.Socket)
	if err != nil {
		a.t.Fatal(err)
	}
	return p
}

func (a *appHarness) start(kind string, args ...string) {
	a.t.Helper()
	got, err := a.provider().EnsureExecution(a.t.Context(), runtime.Intent{Name: "harbor-orchestrator", Kind: kind, Cwd: a.home, Timeout: time.Second, Pane: a.pane, Args: args})
	if err != nil || got.Outcome != runtime.OutcomeCreated {
		a.t.Fatalf("%+v, %v", got, err)
	}
}

// reporting starts an agent and waits for its secret.
func (a *appHarness) reporting(args ...string) (id, secret string) {
	a.t.Helper()
	a.start("agy", args...)
	id = filepath.Base(filepath.Dir(a.args[1]))
	a.eventually("its secret", func() bool { secret = a.secretOf(id); return secret != "" })
	a.settle() // The session begins right after that.
	return id, secret
}

func (a *appHarness) stopPane() {
	a.t.Helper()
	if _, err := a.provider().Stop(a.t.Context(), runtime.Target{Pane: a.pane}); err != nil {
		a.t.Fatal(err)
	}
}

func (a *appHarness) sessions() int {
	a.d.usage.mu.Lock()
	defer a.d.usage.mu.Unlock()
	return len(a.d.usage.sessions)
}

func (a *appHarness) line(secret string) int {
	a.t.Helper()
	return a.post(secret, "line", usagetest.Antigravity("agy", 0, 0, 0))
}

func (a *appHarness) eventually(what string, is func() bool) {
	a.t.Helper()
	for end := time.Now().Add(10 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			a.t.Fatalf("%s: never; %s", what, a.uncounted())
		}
	}
}

func isThere(path string) bool { _, err := os.Lstat(path); return err == nil }

func (a *appHarness) folders() []os.DirEntry {
	all, _ := os.ReadDir(a.d.usageApp.root())
	return all
}

func (a *appHarness) secretOf(id string) string {
	raw, _ := os.ReadFile(a.d.usageApp.secret(id))
	return strings.TrimSpace(string(raw))
}

func (a *appHarness) uncounted() string {
	a.t.Helper()
	got, err := usageRPC{a.d}.Status(a.t.Context(), &daemonv1.UsageServiceStatusRequest{})
	if err != nil {
		a.t.Fatal(err)
	}
	var out []string
	for _, n := range got.GetNotCounted() {
		out = append(out, n.GetService()+"/"+n.GetAgent()+": "+n.GetReason())
	}
	return strings.Join(out, "\n")
}

func TestAntigravityInTheAppReportsUntilItEnds(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	agreeFor(t, a.d, "acme", "antigravity", "https://a.example", "https://b.example")
	own := filepath.Join(a.home, ".gemini", "antigravity-cli", "settings.json")
	const theirs = `{"theme":"dark","statusLine":{"type":"command","command":"echo mine; exit 4"}}`
	if err := errors.Join(os.MkdirAll(filepath.Dir(own), 0o700), os.WriteFile(own, []byte(theirs), 0o600)); err != nil {
		t.Fatal(err)
	}
	app := &a.d.usageApp
	id, secret := a.reporting("--model", "x")
	settings := app.settings(id)
	if !slices.Equal(a.args, []string{"--settings", settings, "--model", "x"}) {
		t.Errorf("%q", a.args)
	}
	for path, want := range map[string]os.FileMode{app.root(): 0o700, app.folder(id): 0o700, settings: 0o600, app.secret(id): 0o600} {
		if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v", path, info, err)
		}
	}
	raw, err := os.ReadFile(settings)
	if err != nil || strings.Contains(string(raw), secret) {
		t.Errorf("the settings: %v", err)
	}
	for _, request := range a.srv.Requests() {
		if sent, _ := json.Marshal(request); strings.Contains(string(sent), secret) {
			t.Errorf("herdr was told the secret: %s", sent)
		}
	}
	if raw, _ := os.ReadFile(own); string(raw) != theirs {
		t.Errorf("the settings of the tool changed: %s", raw)
	}
	if strings.Contains(a.uncounted(), "harbor") {
		t.Error(a.uncounted())
	}

	// The tool runs its line as Antigravity does, and the numbers arrive.
	var s struct{ StatusLine struct{ Command string } }
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	_, jq := exec.LookPath("jq")
	if _, curl := exec.LookPath("curl"); jq == nil && curl == nil {
		// What came before the first line is not counted.
		if got := a.post(secret, "line", usagetest.Antigravity("agy", 0, 0, 0)); got != http.StatusOK {
			t.Errorf("its line: %d", got)
		}
		cmd := exec.Command("sh", "-c", s.StatusLine.Command)
		cmd.Env, cmd.Stdin = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + a.home}, bytes.NewReader(usagetest.Antigravity("agy", 8, 100, 8))
		out, _ := cmd.Output()
		if string(out) != "mine\n" || cmd.ProcessState.ExitCode() != 4 {
			t.Errorf("%q, %v", out, cmd.ProcessState)
		}
		a.eventually("its tokens", func() bool {
			_, bodies := a.waiting()
			return strings.Contains(bodies, "herdsman.usage.tokens")
		})
	}

	// Its pane closes: the secret is worth nothing at once. The settings stay for as
	// long as the tool runs.
	a.stopPane()
	if got := a.line(secret); got != http.StatusNotFound || a.secretOf(id) != "" {
		t.Errorf("after the stop: %d", got)
	}
	if !isThere(settings) {
		t.Error("its settings are gone while it runs")
	}
	a.procs.Kill(a.pid)
	a.eventually("the end of its folder", func() bool { return len(a.folders()) == 0 })
}

func TestAStartInTheAppIsAsItWasWithoutReporting(t *testing.T) {
	for name, c := range map[string]struct {
		kind     string
		args     []string
		signedIn bool
		change   func(*appHarness)
		why      string
	}{
		"nobody signed in": {kind: "agy", args: []string{"-c"}},
		"off": {kind: "agy", args: []string{"-c"}, signedIn: true, change: func(a *appHarness) {
			off := false
			a.mu.Lock()
			a.settings = &configv1.Usage{Enabled: &off}
			a.mu.Unlock()
			a.d.checkUsage()
		}},
		"claude":                       {kind: "claude", args: []string{"-c"}, signedIn: true, why: "claude/: in the herdr app"},
		"codex":                        {kind: "codex", args: []string{}, signedIn: true, why: "codex/: in the herdr app"},
		"another tool":                 {kind: "gemini", args: []string{"x"}, signedIn: true},
		"it only prints":               {kind: "agy", args: []string{"-p", "hi"}, signedIn: true, why: "antigravity/harbor-orchestrator: the tool is started in a mode"},
		"its settings can be anywhere": {kind: "agy", args: []string{"--settings", "mine.json"}, signedIn: true, why: "antigravity/harbor-orchestrator: "},
		"no place to write": {kind: "agy", args: []string{"-c"}, signedIn: true, why: "antigravity/harbor-orchestrator: its settings for reporting could not be made", change: func(a *appHarness) {
			if err := os.WriteFile(a.d.usageApp.root(), nil, 0o600); err != nil {
				a.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			if c.signedIn {
				a.signIn("ada")
			}
			if c.change != nil {
				c.change(a)
			}
			a.start(c.kind, c.args...)
			if !slices.Equal(a.args, c.args) || len(a.folders()) != 0 || a.sessions() != 0 {
				t.Errorf("%q, %v", a.args, a.folders())
			}
			a.eventually(c.why, func() bool { return strings.Contains(a.uncounted(), c.why) })
			if got := a.uncounted(); c.why == "" && strings.Contains(got, "harbor") || strings.Contains(got, a.dir) {
				t.Errorf("%s", got)
			}
		})
	}
}

// Only the one process that the start became gets a secret.
func TestAnAgentInTheAppThatIsNotKnownForCertain(t *testing.T) {
	two := func(a *appHarness, first, second map[string]any) {
		a.srv.Handle("pane.process_info", func(map[string]any) (any, string) {
			return map[string]any{"process_info": map[string]any{"foreground_processes": []map[string]any{first, second}}}, ""
		})
	}
	for name, runs := range map[string]func(*appHarness, []string){
		"two of them": func(a *appHarness, argv []string) {
			two(a, map[string]any{"pid": a.pid, "argv": argv}, map[string]any{"pid": a.procs.Add(1, argv...), "argv": argv})
		},
		"no command line": func(a *appHarness, _ []string) {
			two(a, map[string]any{"pid": a.pid, "argv": nil}, map[string]any{"pid": 1, "argv": nil})
		},
		"one of before": func(a *appHarness, _ []string) { a.world.SetProgram(a.pane, a.pid, "agy", "-c") },
		"another program": func(a *appHarness, argv []string) {
			a.world.SetProgram(a.pane, a.pid, append([]string{"sh"}, argv...)...)
		},
		"it ended": func(a *appHarness, argv []string) {
			a.world.SetProgram(a.pane, a.pid, argv...)
			a.procs.Kill(a.pid)
		},
		"herdr does not say": func(a *appHarness, _ []string) {
			a.srv.Handle("pane.process_info", func(map[string]any) (any, string) { return nil, "internal" })
		},
		// The number goes to another process after herdr's first answer.
		"another one before the first look": func(a *appHarness, argv []string) {
			a.world.SetProgram(a.pane, a.pid, argv...)
			replace := func() {
				a.procs.Replace(a.pid)
				a.world.SetProgram(a.pane, a.pid, "vim")
			}
			a.procs.looking.Store(&replace)
		},
		"another one between the looks": func(a *appHarness, argv []string) {
			a.world.SetProgram(a.pane, a.pid, argv...)
			looks := 0
			replace := func() {
				if looks++; looks == 2 {
					a.procs.Replace(a.pid)
				}
			}
			a.procs.looking.Store(&replace)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			a.runs = func(argv []string) { runs(a, argv) }
			a.start("agy", "-c")
			a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "harbor-orchestrator: "+appNoProcess) })
			if a.secretOf(a.folders()[0].Name()) != "" || a.sessions() != 0 {
				t.Error("it reports")
			}
			a.stopPane()
			a.eventually("the end of the reason", func() bool { return !strings.Contains(a.uncounted(), "harbor") })
		})
	}
}

// No test here looks after the processes itself: the daemon's scheduler does.
func TestTheReportsOfAnAgentInTheAppEnd(t *testing.T) {
	for name, end := range map[string]func(*appHarness){
		"another process with its number": func(a *appHarness) { a.procs.Replace(a.pid) },
		"it is gone":                      func(a *appHarness) { a.procs.Kill(a.pid) },
		"the sign-in changes":             func(a *appHarness) { a.signIn("bob") },
		"the port changes": func(a *appHarness) {
			port := int32(freePort(a.t.(*testing.T)))
			a.mu.Lock()
			a.settings = &configv1.Usage{Enabled: a.settings.Enabled, ReceiverPort: &port, Orgs: a.settings.Orgs}
			a.port = int(port)
			a.mu.Unlock()
			a.eventually("the new port", a.open)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			id, secret := a.reporting()
			if a.line(secret) != http.StatusOK {
				t.Fatal("it does not report")
			}
			end(a)
			a.eventually("its end", func() bool { return a.secretOf(id) == "" && a.line(secret) == http.StatusNotFound })
			if strings.HasSuffix(name, "changes") {
				a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "harbor-orchestrator: "+appChanged) })
				if len(a.folders()) != 1 {
					t.Error("its settings are gone while it runs")
				}
				a.procs.Kill(a.pid)
			}
			a.eventually("the end of the folder and the reason", func() bool { return len(a.folders()) == 0 && !strings.Contains(a.uncounted(), "harbor") })
		})
	}
	t.Run("reporting is switched off", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		id, _ := a.reporting()
		off := false
		a.mu.Lock()
		a.settings = &configv1.Usage{Enabled: &off}
		a.mu.Unlock()
		a.eventually("the end of the secret", func() bool { return a.secretOf(id) == "" })
		a.procs.Kill(a.pid)
		a.eventually("the end of the folder", func() bool { return len(a.folders()) == 0 })
	})
	t.Run("the daemon stops", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		id, _ := a.reporting()
		a.harness.stop()
		if a.secretOf(id) != "" || len(a.folders()) != 1 {
			t.Error("the secret is still there, or the settings are not")
		}
	})
}

// A pane that closes while its start is under way gets no secret, and a start
// that is confirmed ends the one before in its pane.
func TestTheStartsOfOnePane(t *testing.T) {
	t.Run("closed before the app answers", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		a.before = func() { a.d.usageApp.Stopped(a.srv.Socket, a.pane) }
		a.start("agy")
		a.settle()
		if a.sessions() != 0 || a.secretOf(a.folders()[0].Name()) != "" {
			t.Error("a closed pane has a secret")
		}
		a.procs.Kill(a.pid)
		a.eventually("the end of the folder", func() bool { return len(a.folders()) == 0 })
	})
	t.Run("closed during the look for its process", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		var once sync.Once
		stop := func() { once.Do(func() { a.d.usageApp.Stopped(a.srv.Socket, a.pane) }) }
		a.procs.looking.Store(&stop)
		a.start("agy")
		a.settle()
		if a.sessions() != 0 || a.secretOf(a.folders()[0].Name()) != "" {
			t.Error("a closed pane has a secret")
		}
	})
	t.Run("another start that works", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		first, old := a.reporting()
		second, secret := a.reporting() // The first process still runs.
		if a.line(old) != http.StatusNotFound || a.secretOf(first) != "" || !isThere(a.d.usageApp.settings(first)) {
			t.Error("the first one still reports, or lost its settings")
		}
		if a.line(secret) != http.StatusOK || first == second {
			t.Error("the second one does not report")
		}
	})
	t.Run("another start that fails", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		_, secret := a.reporting()
		a.srv.Handle("agent.start", func(map[string]any) (any, string) { return nil, "timeout" })
		if _, err := a.provider().EnsureExecution(t.Context(), runtime.Intent{Name: "x", Kind: "agy", Pane: a.pane, Timeout: time.Second}); err == nil {
			t.Fatal("it did not fail")
		}
		a.eventually("the end of the failed one", func() bool { return a.settled() == 1 })
		if a.line(secret) != http.StatusOK {
			t.Error("the first one does not report any more")
		}
		// The tool of a start that failed can still come, so its settings stay a while.
		if len(a.folders()) != 2 {
			t.Errorf("%v", a.folders())
		}
	})
}

// settled is the number of starts, or -1 while one is not done.
func (a *appHarness) settled() int {
	a.d.usageApp.mu.Lock()
	defer a.d.usageApp.mu.Unlock()
	for _, run := range a.d.usageApp.runs {
		if !run.begun {
			return -1
		}
	}
	return len(a.d.usageApp.runs)
}

func (a *appHarness) settle() {
	a.t.Helper()
	a.eventually("the end of the start", func() bool { return a.settled() >= 0 })
}

// Whatever hangs, an agent starts at once, and as it was when its settings are late.
func TestAStartInTheAppDoesNotWait(t *testing.T) {
	const enough = appPrepare + 400*time.Millisecond
	begun := func(a *appHarness) {
		a.t.Helper()
		began := time.Now()
		a.start("agy", "-c")
		if took := time.Since(began); took > enough {
			a.t.Errorf("it took %v", took)
		}
	}
	for name, lock := range map[string]func(*appHarness) *sync.Mutex{
		"the lock of the settings": func(a *appHarness) *sync.Mutex { return &a.d.usage.mu },
		"the lock of the starts":   func(a *appHarness) *sync.Mutex { return &a.d.usageApp.mu },
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			held := lock(a)
			held.Lock()
			begun(a)
			held.Unlock()
			if !slices.Equal(a.args, []string{"-c"}) {
				t.Errorf("%q", a.args)
			}
			a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "harbor-orchestrator: "+appLate) })
			if a.sessions() != 0 || len(a.folders()) != 0 {
				t.Error("it reports")
			}
		})
	}
	t.Run("herdr does not name the process", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		answer := make(chan struct{})
		a.srv.Handle("pane.process_info", func(map[string]any) (any, string) {
			<-answer
			return map[string]any{"process_info": map[string]any{"foreground_processes": []map[string]any{{"pid": a.pid, "argv": append([]string{"agy"}, a.args...)}}}}, ""
		})
		began := time.Now()
		a.start("agy")
		if took := time.Since(began); took > enough {
			t.Errorf("it took %v", took)
		}
		a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "harbor-orchestrator: "+appNoProcess) })
		close(answer) // This is too late.
		time.Sleep(200 * time.Millisecond)
		if a.sessions() != 0 {
			t.Error("a late answer counts")
		}
	})
	t.Run("the list of all processes hangs", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		a.harness.stop()
		if err := os.MkdirAll(a.d.usageApp.folder(runtime.NewExecutionID()), 0o700); err != nil {
			t.Fatal(err)
		}
		listed, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		wait := func() { once.Do(func() { close(listed) }); <-release }
		a.procs.listing.Store(&wait)
		defer close(release)
		a.harness.start()
		<-listed
		a.signIn("ada") // This one is not in the keychain, where a start looks.
		if _, secret := a.reporting(); a.line(secret) != http.StatusOK {
			t.Error("it does not report")
		}
	})
}

// A day is not reported as active for a start whose secret could not be written.
func TestNothingIsCountedWithoutASecret(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	agreeFor(t, a.d, "acme", "antigravity", "https://a.example", "https://b.example")
	a.before = func() { // The folder of the start cannot be written any more.
		folder := a.d.usageApp.folder(a.folders()[0].Name())
		if err := errors.Join(os.Chmod(folder, 0o500)); err != nil {
			t.Error(err)
		}
		t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	}
	a.start("agy")
	a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "harbor-orchestrator: "+appNoSecret) })
	if events, _ := a.waiting(); len(events) != 0 || a.sessions() != 0 {
		t.Errorf("%v", events)
	}
	if got := a.uncounted(); strings.Contains(got, a.dir) {
		t.Errorf("a path: %s", got)
	}
}

func TestAStartOfTheDaemonRemovesTheSecretsOfBefore(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	id, _ := a.reporting()
	a.harness.stop()
	app, old := &a.d.usageApp, time.Now().Add(-time.Hour)
	gone, stranger := runtime.NewExecutionID(), "notes"
	for _, name := range []string{id, gone, stranger} {
		if err := errors.Join(os.MkdirAll(app.folder(name), 0o700), os.WriteFile(app.settings(name), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	// A daemon that broke off can leave a secret, or one that it had not finished.
	for _, path := range []string{app.secret(id), app.secret(id) + ".new", app.secret(stranger)} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(app.folder(gone), old, old); err != nil {
		t.Fatal(err)
	}
	a.harness.start()
	app = &a.d.usageApp
	if isThere(app.secret(id)) || isThere(app.secret(id)+".new") {
		t.Error("a secret of before is still there")
	}
	a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "antigravity/: "+appInherited) })
	a.eventually("the end of what nobody uses", func() bool { return !isThere(app.folder(gone)) })
	if !isThere(app.settings(id)) || !isThere(app.secret(stranger)) {
		t.Errorf("%v", a.folders())
	}
	a.procs.Kill(a.pid)
	a.eventually("the end of the one that ran", func() bool { return !isThere(app.folder(id)) && !strings.Contains(a.uncounted(), appInherited) })
}

// The agent of a task has no close of its own that herdsman hears of.
func TestTheAgentOfATaskReportsUntilItEnds(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	tree := t.TempDir()
	a.srv.Handle("pane.list", func(map[string]any) (any, string) {
		return map[string]any{"panes": []map[string]any{{"pane_id": a.pane, "tab_id": "t", "workspace_id": "w", "cwd": tree}}}, ""
	})
	a.srv.Handle("pane.send_input", func(map[string]any) (any, string) { return map[string]any{}, "" })
	resp := &WorktreeNewResponse{Herdr: true, Path: tree, Task: "one", Branch: "one"}
	if err := a.d.worktrees.enterWorkspace(t.Context(), &repository{main: tree}, WorktreeNewRequest{Dir: tree, Task: "one", Agent: "agy -c"}, resp); err != nil {
		t.Fatal(err)
	}
	id, secret := filepath.Base(filepath.Dir(a.args[1])), ""
	a.eventually("its secret", func() bool { secret = a.secretOf(id); return secret != "" })
	a.procs.Kill(a.pid)
	a.eventually("its end", func() bool { return len(a.folders()) == 0 && a.line(secret) == http.StatusNotFound })
}
