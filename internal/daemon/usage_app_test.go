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
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// appHarness is a daemon and a herdr app whose agents are processes of a fake table.
type appHarness struct {
	*usageHarness
	world *herdrtest.World
	procs *coretest.Procs
	pane  string
	args  []string // what the last agent was started with
	pid   int
	// runs makes the processes of a start. Nil is the usual one.
	runs func(argv []string)
}

func newAppHarness(t *testing.T) *appHarness {
	t.Helper()
	a := &appHarness{usageHarness: newUsageHarness(t), procs: coretest.NewProcs()}
	a.d.usageApp.table = a.procs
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
		return map[string]any{"type": "agent_started", "agent": herdrtest.Agent(a.pane, "s")}, ""
	})
	return a
}

func (a *appHarness) start(kind string, args ...string) runtime.Provider {
	a.t.Helper()
	p, err := a.d.runtimeRegistry().Open(runtime.BackendTUI, a.srv.Socket)
	if err != nil {
		a.t.Fatal(err)
	}
	got, err := p.EnsureExecution(a.t.Context(), runtime.Intent{Name: "harbor-orchestrator", Kind: kind, Cwd: a.home, Timeout: time.Second, Pane: a.pane, Args: args})
	if err != nil || got.Outcome != runtime.OutcomeCreated {
		a.t.Fatalf("%+v, %v", got, err)
	}
	return p
}

func (a *appHarness) folders() []os.DirEntry {
	all, _ := os.ReadDir(a.d.usageApp.root())
	return all
}

// secretOf is the secret in the only folder, or empty.
func (a *appHarness) secretOf() string {
	all := a.folders()
	if len(all) != 1 {
		return ""
	}
	raw, _ := os.ReadFile(a.d.usageApp.secret(all[0].Name()))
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
	p := a.start("agy", "--model", "x")
	secret, app := a.secretOf(), &a.d.usageApp
	if secret == "" {
		t.Fatalf("it does not report: %q, %s", a.args, a.uncounted())
	}
	id := a.folders()[0].Name()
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
	if _, err := p.Stop(t.Context(), runtime.Target{Pane: a.pane}); err != nil {
		t.Fatal(err)
	}
	if got := a.post(secret, "line", usagetest.Antigravity("agy", 9, 100, 9)); got != http.StatusNotFound || a.secretOf() != "" {
		t.Errorf("after the stop: %d", got)
	}
	if _, err := os.Stat(settings); err != nil {
		t.Error(err)
	}
	a.procs.Kill(a.pid)
	app.tick(t.Context())
	if len(a.folders()) != 0 {
		t.Error("its folder is still there")
	}
}

func (a *appHarness) eventually(what string, is func() bool) {
	a.t.Helper()
	for end := time.Now().Add(10 * time.Second); !is(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			a.t.Fatalf("%s: never", what)
		}
	}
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
		"no place to write": {kind: "agy", args: []string{"-c"}, signedIn: true, why: "antigravity/harbor-orchestrator: ", change: func(a *appHarness) {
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
			if !slices.Equal(a.args, c.args) || len(a.folders()) != 0 || len(a.d.usage.sessions) != 0 {
				t.Errorf("%q, %v", a.args, a.folders())
			}
			if got := a.uncounted(); !strings.Contains(got, c.why) || c.why == "" && strings.Contains(got, "harbor") {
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
			one := map[string]any{"pid": a.pid, "argv": argv}
			two(a, one, map[string]any{"pid": a.procs.Add(1, argv...), "argv": argv})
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
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			a.runs = func(argv []string) { runs(a, argv) }
			p := a.start("agy", "-c")
			if a.secretOf() != "" || len(a.d.usage.sessions) != 0 {
				t.Error("it reports")
			}
			if got := a.uncounted(); !strings.Contains(got, "harbor-orchestrator: its process in the pane") {
				t.Error(got)
			}
			if _, err := p.Stop(t.Context(), runtime.Target{Pane: a.pane}); err != nil {
				t.Fatal(err)
			}
			if got := a.uncounted(); strings.Contains(got, "harbor") {
				t.Error(got)
			}
		})
	}
}

func TestTheReportsOfAnAgentInTheAppEnd(t *testing.T) {
	for name, end := range map[string]func(*appHarness){
		"another process with its number": func(a *appHarness) { a.procs.Replace(a.pid) },
		"it is gone":                      func(a *appHarness) { a.procs.Kill(a.pid) },
		"the sign-in changes":             func(a *appHarness) { a.signIn("bob") },
		"the port changes": func(a *appHarness) {
			a.port = freePort(a.t.(*testing.T))
			port := int32(a.port)
			a.mu.Lock()
			a.settings = &configv1.Usage{Enabled: a.settings.Enabled, ReceiverPort: &port, Orgs: a.settings.Orgs}
			a.mu.Unlock()
			a.d.checkUsage()
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			a.start("agy")
			secret := a.secretOf()
			if a.post(secret, "line", usagetest.Antigravity("x", 0, 0, 0)) != http.StatusOK {
				t.Fatal("it does not report")
			}
			end(a)
			a.d.usageApp.tick(t.Context())
			if got := a.post(secret, "line", usagetest.Antigravity("x", 0, 0, 0)); got != http.StatusNotFound || a.secretOf() != "" {
				t.Errorf("%d", got)
			}
			changed := strings.HasSuffix(name, "changes")
			if (len(a.folders()) == 1) != changed || strings.Contains(a.uncounted(), "after a new start") != changed {
				t.Errorf("%v, %s", a.folders(), a.uncounted())
			}
		})
	}
	t.Run("the daemon stops", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		a.start("agy")
		if a.secretOf() == "" {
			t.Fatal("it does not report")
		}
		a.harness.stop()
		if a.secretOf() != "" || len(a.folders()) != 1 {
			t.Error("the secret is still there, or the settings are not")
		}
	})
}

// A start that failed can still have begun the tool, so its settings stay for a while.
func TestAStartInTheAppThatFails(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	a.srv.Handle("agent.start", func(map[string]any) (any, string) { return nil, "timeout" })
	p, err := a.d.runtimeRegistry().Open(runtime.BackendTUI, a.srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.EnsureExecution(t.Context(), runtime.Intent{Name: "x", Kind: "agy", Pane: a.pane, Timeout: time.Second}); err == nil {
		t.Fatal("it did not fail")
	}
	if len(a.folders()) != 1 || a.secretOf() != "" || len(a.d.usage.sessions) != 0 {
		t.Errorf("%v", a.folders())
	}
}

func TestTheSweepOfTheApp(t *testing.T) {
	a := newAppHarness(t)
	app, old := &a.d.usageApp, time.Now().Add(-time.Hour)
	make := func(name string, when time.Time) string {
		t.Helper()
		folder := app.folder(name)
		if err := errors.Join(os.MkdirAll(folder, 0o700), os.WriteFile(app.settings(name), nil, 0o600), os.WriteFile(app.secret(name), nil, 0o600), os.Chtimes(folder, when, when)); err != nil {
			t.Fatal(err)
		}
		return folder
	}
	runs, gone, fresh := runtime.NewExecutionID(), runtime.NewExecutionID(), runtime.NewExecutionID()
	for _, id := range []string{runs, gone} {
		make(id, old)
	}
	make(fresh, time.Now())
	stranger := make("notes", old)
	a.procs.Add(1, "agy", "--settings", app.settings(runs))
	app.tick(t.Context())
	if _, err := os.Stat(app.folder(fresh)); err != nil {
		t.Error("a start of a moment ago lost its settings")
	}
	for range 2 { // The removal of a secret makes a folder young again.
		app.mu.Lock()
		app.sweep(context.Background(), time.Now().Add(appSweepEvery+time.Second))
		app.mu.Unlock()
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	if !exists(app.settings(runs)) || exists(app.secret(runs)) || exists(app.folder(gone)) || !exists(filepath.Join(stranger, "secret")) {
		t.Errorf("%v", a.folders())
	}
}
