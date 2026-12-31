package core_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/profile"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// The core path: preflight, reserve, spawn, authenticate, register,
// visibility, readiness and the dispatch gate, with no TUI anywhere.
func TestLaunchTransactionOnCore(t *testing.T) {
	w := newWorld(t)
	w.openApp()
	ctx := testCtx(t)
	c := w.dial()
	pre, err := core.Preflight(ctx, c, core.PreflightInput{Kind: "claude", Argv: []string{"claude", "--model", "opus"}, Roots: []string{"/repo"}})
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if pre.Program != "/usr/local/bin/claude" || pre.Core.ID != w.core.ID {
		t.Fatalf("preflight = %+v", pre)
	}
	l := w.launchOf("alpha", "alpha-orchestrator", "orchestrator", "claude")
	l.CoreSocket, l.CoreBinary = "/private/task-core.sock", "/opt/core/hc"
	rec := w.spawn(l)
	if rec.ID != l.Execution || rec.TerminalAddress == "" || rec.Observation.Process != runtime.ProcessStarting {
		t.Fatalf("spawned record = %+v", rec)
	}
	var run map[string]any
	for _, r := range w.core.Requests() {
		if r.Method == hc.MethodRun {
			run = r.Params
		}
	}
	if run["no_parent"] != true || run["no_notify"] != true || run["rm"] != false || run["keep"] != true {
		t.Fatalf("terminal.run flags = %v", run)
	}
	if _, ok := run["env"]; ok {
		t.Fatalf("terminal.run carried an env: %v", run["env"])
	}
	labels, _ := run["labels"].(map[string]any)
	if labels[herdrapp.LabelExecution] != l.Execution || labels[herdrapp.LabelSpace] != l.Placement.Space || labels[herdrapp.LabelTab] != l.Placement.Tab {
		t.Fatalf("labels = %v", labels)
	}

	rec, wr, err := w.register(l, rec.TerminalAddress, nil, nil)
	if err != nil || wr.code != 0 {
		t.Fatalf("register: %v (wrapper %d)", err, wr.code)
	}
	if rec.Evidence.PID != w.pidOf(rec.TerminalAddress) || rec.Evidence.Start == "" || rec.Observation.Process != runtime.ProcessLive {
		t.Fatalf("registered record = %+v", rec)
	}
	if wr.argv[0] != "/usr/local/bin/claude" {
		t.Fatalf("exec argv = %v", wr.argv)
	}
	if v, _, _ := w.p.ProbeRegister(ctx, l); v != core.ProbeMatches {
		t.Fatalf("probe register = %v", v)
	}

	rec, err = w.p.VisibilityStep(ctx, l, core.Timeouts{Visibility: 2 * time.Second, Poll: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("visibility: %v", err)
	}
	if rec.Observation.Visibility != runtime.VisibilityVerified || rec.App.PaneID == "" {
		t.Fatalf("visibility record = %+v %+v", rec.Observation, rec.App)
	}
	if rec.App.Socket != l.CoreSocket || rec.App.Binary != l.CoreBinary {
		t.Fatal("app adoption lost the execution's pinned endpoint")
	}
	if _, ok, _ := w.bindings.Load(w.appHome, w.core.ID); !ok {
		t.Fatal("the binding was not persisted")
	}

	if _, err := w.p.Enrollable(ctx, []string{l.Intent}); core.CodeOf(err) != core.CodeNeedsAttention {
		t.Fatalf("enrollable before readiness: %v", err)
	}
	w.core.SetStatus(rec.TerminalAddress, "idle")
	if rec, err = w.p.ReadyStep(ctx, l, core.Timeouts{Ready: 2 * time.Second, Poll: 20 * time.Millisecond}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	if rec.Observation.Readiness != runtime.ReadinessReady {
		t.Fatalf("readiness = %+v", rec.Observation)
	}
	if _, err := w.p.Enrollable(ctx, []string{l.Intent}); err != nil {
		t.Fatalf("enrollable: %v", err)
	}
	for _, m := range []string{hc.MethodSend, "terminal.keys"} {
		if n := w.core.Calls(m); n != 0 {
			t.Fatalf("%s was called %d times", m, n)
		}
	}
}

func TestPreflightRefusals(t *testing.T) {
	w := newWorld(t)
	ctx := testCtx(t)
	c := w.dial()
	cases := []struct {
		name string
		in   core.PreflightInput
		code string
	}{
		{"endpoint", core.PreflightInput{Kind: "claude", Argv: []string{"claude"}, ExpectCore: "another-core"}, core.CodeEndpointMismatch},
		{"unqualified", core.PreflightInput{Kind: "gemini", Argv: []string{"gemini"}}, core.CodeUnqualified},
		{"codex without --no-daemon", core.PreflightInput{Kind: "codex", Argv: []string{"codex", "--model", "x"}}, core.CodeUnqualified},
		{"restricted", core.PreflightInput{Kind: "claude", Argv: []string{"claude"}, Restricted: true}, core.CodeRestricted},
	}
	for _, tc := range cases {
		_, err := core.Preflight(ctx, c, tc.in)
		if core.CodeOf(err) != tc.code {
			t.Errorf("%s: %v, want %s", tc.name, err, tc.code)
		}
	}
	if _, err := core.Preflight(ctx, c, core.PreflightInput{Kind: "codex", Argv: []string{"codex", "--model", "x"}}); err == nil || !strings.Contains(err.Error(), "--no-daemon") {
		t.Errorf("the refusal does not name --no-daemon: %v", err)
	}
	w.core.SetExec("/bin/ls", hctest.ExecAnswer{Code: 1, Stderr: "Operation not permitted"})
	if _, err := core.Preflight(ctx, c, core.PreflightInput{Kind: "claude", Argv: []string{"claude"}, Roots: []string{"/home/x/Documents/repo"}}); core.CodeOf(err) != core.CodeRootUnreadable {
		t.Errorf("unreadable root: %v", err)
	}
	w.core.SetExec("/bin/sh", hctest.ExecAnswer{Code: 1})
	if _, err := core.Preflight(ctx, c, core.PreflightInput{Kind: "claude", Argv: []string{"claude"}}); core.CodeOf(err) != core.CodeProgramNotFound {
		t.Errorf("unknown program: %v", err)
	}
}

// A granted secret reaches the prelude and the harness, a denied one neither,
// and no marker of it is in core's terminal record: env, labels or argv.
func TestSecretsAndPreludeEnvironment(t *testing.T) {
	w := newWorld(t)
	l := w.launchOf("beta", "beta-orchestrator", "orchestrator", "claude")
	steps := filepath.Join(w.dir, "steps")
	seen := filepath.Join(w.dir, "seen")
	l.Descriptor.StepsDir = steps
	l.Descriptor.SecretRefs = "GRANTED=hs-test/granted"
	l.Descriptor.Prelude = []launch.NumberedStep{{N: 1, Step: launch.Step{Command: launch.Command{Argv: []string{"/bin/sh", "-c", `printf '%s|%s' "$GRANTED" "$DENIED" > ` + seen}}}}}
	rec := w.spawn(l)
	const marker = "marker-secret-7e1"
	core := []string{"DENIED=denied-secret-55", "PATH=/core/bin"}
	rec, wr, err := w.register(l, rec.TerminalAddress, core, mapKeychain{"hs-test/granted": marker})
	if err != nil || wr.code != 0 {
		t.Fatalf("register: %v (%d)", err, wr.code)
	}
	b, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != marker+"|" {
		t.Fatalf("the prelude saw %q", b)
	}
	env := envMap(wr.execEnv)
	if env["GRANTED"] != marker || env["DENIED"] != "" || env["PATH"] != "/usr/bin:/bin" {
		t.Fatalf("harness env = %v", env)
	}
	record := fmt.Sprint(w.core.Terminal(rec.TerminalAddress))
	if strings.Contains(record, marker) || strings.Contains(record, "GRANTED") {
		t.Fatalf("core's record holds the secret: %s", record)
	}
	for _, r := range w.core.Requests() {
		if strings.Contains(fmt.Sprint(r.Params), marker) {
			t.Fatalf("a core request carried the secret: %s %v", r.Method, r.Params)
		}
	}
}

// A failed prelude step ends the wrapper with a code; the launch is never
// registered, ready or enrolled.
func TestFailedPreludeIsNeverRegistered(t *testing.T) {
	w := newWorld(t)
	l := w.launchOf("gamma", "gamma-orchestrator", "orchestrator", "claude")
	l.Descriptor.StepsDir = filepath.Join(w.dir, "steps")
	l.Descriptor.Prelude = []launch.NumberedStep{{N: 1, Step: launch.Step{Command: launch.Command{Argv: []string{"/bin/sh", "-c", "exit 3"}}}}}
	rec := w.spawn(l)
	_, wr, err := w.register(l, rec.TerminalAddress, nil, nil)
	if wr.code != launch.ExitPrelude || wr.argv != nil {
		t.Fatalf("wrapper = %+v", wr)
	}
	if core.CodeOf(err) != core.CodeLaunchFailed || !strings.Contains(err.Error(), "exited 3") {
		t.Fatalf("register: %v", err)
	}
	if got := w.record(l.Intent); got.Evidence.PID != 0 {
		t.Fatalf("a failed launch was registered: %+v", got.Evidence)
	}
	if v, _, _ := w.p.ProbeRegister(testCtx(t), l); v != core.ProbeAbsent {
		t.Fatalf("probe = %v", v)
	}
	if _, err := w.p.Enrollable(testCtx(t), []string{l.Intent}); core.CodeOf(err) != core.CodeIdentityNotProven {
		t.Fatalf("enrollable: %v", err)
	}
}

// A core started under another agent's environment leaks nothing of it.
func TestEnvironmentStartsEmpty(t *testing.T) {
	w := newWorld(t)
	l := w.launchOf("delta", "delta-orchestrator", "orchestrator", "claude")
	l.Descriptor.Env = map[string]string{"HERDSMAN_INBOX": "/inbox", "CLAUDE_CONFIG_DIR": "/cfg"}
	rec := w.spawn(l)
	core := []string{"CLAUDECODE=1", "HERDR_PANE_ID=p7", "OPENAI_BASE_URL=http://other", "ANTHROPIC_API_KEY=k", "CODEX_THREAD_ID=x",
		"HC_SOCKET=/run/hc.sock", "HC_TERMINAL_ID=t9", "TERM=xterm-ghostty", "PATH=/agent/bin", "HOME=/elsewhere"}
	_, wr, err := w.register(l, rec.TerminalAddress, core, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(wr.execEnv)
	want := map[string]string{"HC_SOCKET": "/run/hc.sock", "HC_TERMINAL_ID": "t9", "TERM": "xterm-ghostty", "PATH": "/usr/bin:/bin",
		"HOME": "/home/u", "HERDSMAN_INBOX": "/inbox", "CLAUDE_CONFIG_DIR": "/cfg"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("harness env = %v\nwant %v", got, want)
	}
	bad := l.Descriptor
	bad.Env = map[string]string{"HERDR_PANE_ID": "p1"}
	if err := bad.Validate(); err == nil {
		t.Fatal("a descriptor may set HERDR_PANE_ID")
	}
}

// A process that is not the reserved terminal's program is refused, and
// nothing is registered.
func TestWrapperOfAnotherProcessIsRefused(t *testing.T) {
	w := newWorld(t)
	l := w.launchOf("eps", "eps-orchestrator", "orchestrator", "claude")
	rec := w.spawn(l)
	stranger := w.procs.Add(1, "sh")
	done := make(chan error, 1)
	go func() {
		_, err := w.p.RegisterStep(testCtx(t), l, core.Timeouts{Register: 5 * time.Second, Poll: 20 * time.Millisecond})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	w.peer.Store(int64(stranger))
	wr := &launch.Wrapper{VerifySandbox: profile.CheckCoreLaunch, Socket: w.reg.Path, Intent: l.Intent, Environ: []string{}, Stderr: &strings.Builder{}, DialWait: time.Second,
		Exec: func(string, []string, []string) error { t.Fatal("a refused wrapper started its harness"); return nil }}
	if code := wr.Main(testCtx(t)); code != launch.ExitRefused {
		t.Fatalf("wrapper code = %d", code)
	}
	if err := <-done; core.CodeOf(err) != core.CodeLaunchFailed {
		t.Fatalf("register: %v", err)
	}
	if got := w.record(l.Intent); got.Evidence.PID != 0 {
		t.Fatalf("registered: %+v", got)
	}
	_ = rec
}

// Crash points: whatever was or was not done before the daemon died, a retry
// adopts the one verified terminal, refuses an ambiguous one, and never
// starts a second. The shared cases are in gates_test.go; these two need a
// fake core that can hide a run or lose a record.
func TestUncertainSpawnIsReconciled(t *testing.T) {
	ctx := testCtx(t)
	t.Run("crash after the record, before the run", func(t *testing.T) {
		w := newWorld(t)
		l := w.launchOf("r1", "r1-o", "orchestrator", "claude")
		if v, _, _ := w.p.ProbeSpawn(ctx, l); v != core.ProbeAbsent {
			t.Fatalf("probe = %v", v)
		}
		w.spawn(l)
		if n := w.core.Calls(hc.MethodRun); n != 1 {
			t.Fatalf("runs = %d", n)
		}
	})
	t.Run("spawned and gone from core", func(t *testing.T) {
		w := newWorld(t)
		l := w.launchOf("r5", "r5-o", "orchestrator", "claude")
		rec := w.spawn(l)
		w.core.Mutate(rec.TerminalAddress, func(m map[string]any) { m["labels"] = map[string]string{} })
		if v, d, _ := w.p.ProbeSpawn(ctx, l); v != core.ProbeUnknown || !strings.Contains(d, core.CodeOutcomeUnknown) {
			t.Fatalf("probe = %v %s", v, d)
		}
		if _, err := w.p.SpawnStep(ctx, l); core.CodeOf(err) != core.CodeOutcomeUnknown {
			t.Fatalf("spawn: %v", err)
		}
		if n := w.core.Calls(hc.MethodRun); n != 1 {
			t.Fatalf("runs = %d", n)
		}
	})
	gateUncertainSpawn(t, func(t *testing.T) gate { return newWorld(t) })
}

// cutOff is a launch whose terminal runs and whose record lacks its address, as a
// spawn step leaves it that was cut off. It returns the whole record too.
func (w *world) cutOff(name string) (l core.Launch, whole runtime.Execution) {
	w.t.Helper()
	l = w.launchOf(name, name+"-o", "orchestrator", "claude")
	whole = w.spawn(l)
	bare := whole
	bare.TerminalAddress, bare.InitialCreatedMS = "", 0
	w.records = &core.MemRecords{} // a record never forgets when its terminal was made
	w.p.Records = w.records
	if _, err := w.records.Put(testCtx(w.t), bare); err != nil {
		w.t.Fatal(err)
	}
	return l, whole
}

// The register step finds the terminal of a spawn that was cut off, and starts
// none.
func TestRegisterFindsTheTerminalOfACutOffSpawn(t *testing.T) {
	// The step never polls here, so a refusal that waits for a poll does not come.
	refused := func(t *testing.T, w *world, l core.Launch, code, says string) {
		t.Helper()
		runs := w.core.Calls(hc.MethodRun)
		_, err := w.p.RegisterStep(testCtx(t), l, core.Timeouts{Register: 2 * time.Second, Poll: time.Hour})
		if core.CodeOf(err) != code || !strings.Contains(err.Error(), says) {
			t.Fatalf("register: %v", err)
		}
		if n := w.core.Calls(hc.MethodRun); n != runs {
			t.Fatalf("the step started %d terminals", n-runs)
		}
	}
	unchanged := func(t *testing.T, w *world, l core.Launch, before runtime.Execution) {
		t.Helper()
		if got := w.record(l.Intent); !reflect.DeepEqual(got, before) {
			t.Fatalf("the record changed:\n%+v\n%+v", before, got)
		}
	}
	t.Run("it runs", func(t *testing.T) {
		w := newWorld(t)
		w.reg.ArmWait = time.Second // a step that fails leaves the wrapper waiting
		l, whole := w.cutOff("c1")
		rec, run, err := w.register(l, whole.TerminalAddress, nil, nil)
		if err != nil || run.code != 0 {
			t.Fatalf("register: %v (wrapper %d)", err, run.code)
		}
		if whole.InitialCreatedMS == 0 || rec.TerminalAddress != whole.TerminalAddress || rec.InitialCreatedMS != whole.InitialCreatedMS || rec.Evidence.PID == 0 {
			t.Fatalf("record %+v\nwant the terminal of %+v", rec, whole)
		}
		if n := w.core.Calls(hc.MethodRun); n != 1 {
			t.Fatalf("runs = %d", n)
		}
	})
	t.Run("it has ended", func(t *testing.T) {
		w := newWorld(t)
		l, whole := w.cutOff("c2")
		w.core.Mutate(whole.TerminalAddress, func(m map[string]any) { m["state"], m["reason"] = "finished", "killed" })
		refused(t, w, l, core.CodeLaunchFailed, "ended before the launch registered")
		if got := w.record(l.Intent); got.TerminalAddress != whole.TerminalAddress || got.InitialCreatedMS != whole.InitialCreatedMS {
			t.Fatalf("the ended terminal is not in the record: %+v", got)
		}
	})
	t.Run("there are two", func(t *testing.T) {
		w := newWorld(t)
		l, _ := w.cutOff("c3")
		labels, err := l.Labels().Map()
		if err != nil {
			t.Fatal(err)
		}
		w.core.Add(labels)
		before := w.record(l.Intent)
		refused(t, w, l, core.CodeConflict, "2 terminals carry the labels")
		unchanged(t, w, l, before)
	})
	t.Run("there is none", func(t *testing.T) {
		w := newWorld(t)
		l, whole := w.cutOff("c4")
		w.core.Mutate(whole.TerminalAddress, func(m map[string]any) { m["labels"] = map[string]string{} })
		before := w.record(l.Intent)
		refused(t, w, l, core.CodeLaunchFailed, "has no terminal to register")
		unchanged(t, w, l, before)
	})
	t.Run("it is another execution's", func(t *testing.T) {
		w := newWorld(t)
		l, _ := w.cutOff("c5")
		other := w.launchOf("c5", "c5-o", "orchestrator", "claude")
		other.Intent, other.Descriptor.Intent = l.Intent, l.Intent
		if _, err := core.Spawn(testCtx(t), w.dial(), other); err != nil {
			t.Fatal(err)
		}
		before := w.record(l.Intent)
		refused(t, w, other, core.CodeConflict, "is recorded as execution "+l.Execution)
		unchanged(t, w, l, before)
	})
	t.Run("it was reserved on another core", func(t *testing.T) {
		w := newWorld(t)
		l, _ := w.cutOff("c6")
		rec := w.record(l.Intent)
		rec.EndpointID = "another-core"
		if _, err := w.records.Put(testCtx(t), rec); err != nil {
			t.Fatal(err)
		}
		before := w.record(l.Intent)
		refused(t, w, l, core.CodeConflict, "was reserved on core another-core")
		unchanged(t, w, l, before)
	})
	t.Run("there is no record", func(t *testing.T) {
		w := newWorld(t)
		l, _ := w.cutOff("c7")
		w.records = &core.MemRecords{}
		w.p.Records = w.records
		refused(t, w, l, core.CodeLaunchFailed, "has no terminal to register")
		if all, err := w.records.List(testCtx(t), "", ""); err != nil || len(all) != 0 {
			t.Fatalf("a record was made: %+v %v", all, err)
		}
	})
}

// Without a clear answer from core a launch is not closed, and the caller learns
// why.
func TestALaunchIsNotClosedWithoutAClearAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		unclear func(w *world, labels map[string]string)
		code    string
	}{
		"two terminals": {func(w *world, labels map[string]string) { w.core.Add(labels) }, core.CodeConflict},
		"no answer":     {func(w *world, _ map[string]string) { w.core.Fail("terminal.list", "internal") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			l, whole := w.cutOff("open")
			w.core.Mutate(whole.TerminalAddress, func(m map[string]any) { m["state"], m["reason"] = "finished", "exited" })
			labels, err := l.Labels().Map()
			if err != nil {
				t.Fatal(err)
			}
			tc.unclear(w, labels)
			before := w.record(l.Intent)
			closed, err := w.p.CloseEnded(testCtx(t), l, before)
			if closed || err == nil || core.CodeOf(err) != tc.code {
				t.Errorf("closed = %v, err = %v", closed, err)
			}
			if after := w.record(l.Intent); !reflect.DeepEqual(after, before) {
				t.Errorf("the record changed: %+v", after)
			}
		})
	}
}

// The registrar's evidence is the store's: a second running execution with
// the same process is refused.
func TestRecordsRefuseOneProcessTwice(t *testing.T) {
	m := &core.MemRecords{}
	ctx := context.Background()
	ev := runtime.ProcessEvidence{PID: 7, Start: "s"}
	if _, err := m.Put(ctx, runtime.Execution{ID: "a", LaunchIntent: "i1", Agent: "x", Evidence: ev, Desired: runtime.DesiredRunning}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Put(ctx, runtime.Execution{ID: "b", LaunchIntent: "i2", Agent: "y", Evidence: ev, Desired: runtime.DesiredRunning}); err == nil {
		t.Fatal("one process became two executions")
	}
	got, _ := m.Put(ctx, runtime.Execution{ID: "c", LaunchIntent: "i1", Agent: "x"})
	if got.ID != "a" || got.Evidence != ev {
		t.Fatalf("a repeated intent is not the same execution: %+v", got)
	}
}

func TestCoreNamesAreBounded(t *testing.T) {
	n := core.CoreName(strings.Repeat("Route_Name!", 9), "orchestrator-of-everything", runtime.NewExecutionID())
	if len(n) > 48 || strings.ContainsFunc(n, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') }) {
		t.Fatalf("name %q", n)
	}
	if a, b := core.OpaqueID("a", "b"), core.OpaqueID("a", "b"); a != b || a == core.OpaqueID("ab") {
		t.Fatal("opaque ids are not stable and distinct")
	}
	if !slices.Equal(core.Kinds(), []string{"claude", "codex"}) {
		t.Fatalf("kinds = %v", core.Kinds())
	}
	if !errors.Is(&core.Error{Code: core.CodeConflict, Msg: "x"}, &core.Error{Code: core.CodeConflict}) {
		t.Fatal("errors.Is on a code")
	}
}
