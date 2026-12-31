package daemon

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/automations"
	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// The log and the events of the daemon go further than the person who wrote the settings.
// So an error of the settings has no text of a file there, whichever file it is.

// hiddenIn are files that cannot be used, for each kind of reason one.
var hiddenIn = map[string]string{
	"a version":     "[schema]\nversion = \"HIDDEN@example.org\"\n",
	"an unknown":    "[policy]\n\"HIDDEN@example.org\" = 1\n",
	"a choice":      "[merge]\nstrategy = \"HIDDEN\"\n",
	"no TOML":       "HIDDEN\n",
	"a claim's key": "[usage.orgs.acme.required_claims]\n\"HIDDEN@example.org\" = 1\n",
}

// logLines is a log that a test reads while the daemon writes it.
type logLines struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logLines) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text.WriteString(line + "\n")
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func TestTheSweepLogsNoTextOfTheSettings(t *testing.T) {
	h := newHarness(t)
	h.stop()
	home := t.TempDir()
	environ := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config")}
	h.cfg.RetentionPolicy = configuredRetention("", environ)
	log := &logLines{}
	h.cfg.Log = log.add
	h.start()
	files := maps.Clone(hiddenIn)
	files["an age"], files["a size"] = "[retention]\nundo = \"HIDDEN\"\n", "[retention]\ncap = \"HIDDEN\"\n"
	wants := map[string]string{"an age": "retention.undo: want a positive duration", "a size": "retention.cap: want a positive size"}
	for name, text := range files {
		writeUserConfig(t, environ, text)
		before := len(log.String())
		h.d.sweep(context.Background())
		got := log.String()[before:]
		if !strings.Contains(got, "retention: ") || !strings.Contains(got, wants[name]) || strings.Contains(got, "HIDDEN") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestAnAutomationThatCannotReadTheSettingsLogsNoTextOfThem(t *testing.T) {
	for name, text := range hiddenIn {
		for _, whose := range []string{"the user's", "a repository's"} {
			home, state, project := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "proj")
			environ := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "PATH=" + os.Getenv("PATH")}
			if err := os.Mkdir(project, 0o700); err != nil {
				t.Fatal(err)
			}
			if whose == "the user's" {
				writeUserConfig(t, environ, text)
			} else {
				mustWrite(t, filepath.Join(project, "herdsman.config.toml"), text)
			}
			log := &logLines{}
			sink := newAutomationSink(state, environ, herdr.New(filepath.Join(state, "no-herdr")), &strings.Builder{}, log.add)
			if err := sink.Deliver(context.Background(), ops.OutboxEvent{Key: "k", Topic: route.TopicStarted, Payload: fmt.Sprintf(startedPayloadFormat, project)}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(state, "automations", "log.jsonl"))
			if err != nil || !strings.Contains(string(got), "herdsman daemon automations list") || strings.Contains(string(got)+log.String(), "HIDDEN") {
				t.Errorf("%s, %s: %s %v", name, whose, got, err)
			}
		}
	}
}

func TestTheViewLoopPublishesNoTextOfTheSettings(t *testing.T) {
	log := &logLines{}
	h, w := newCoreHarnessWith(t, func(cfg *Config) { cfg.Log = log.add })
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	started, err := h.d.coreTask(t.Context(), route.TaskLaunch{Repo: repo, Path: repo, Task: "fix", Branch: "fix", Command: []string{"claude"}})
	if err != nil {
		t.Fatal(err)
	}
	c := h.d.coreRT()
	e, ok := c.viewExecution(t.Context(), started.Execution.ID)
	if !ok {
		t.Fatal("no execution")
	}
	inRepo := filepath.Join(repo, "..", "herdsman.config.toml")
	quotes := func(text string) bool {
		return strings.Contains(text, "HIDDEN") || strings.Contains(strings.ToLower(text), "github.com/acme")
	}
	// The loop looks every few seconds, so it gets one mistake of each file.
	for _, f := range []struct{ name, user, repository, want string }{
		{"the user's", hiddenIn["a version"], "", "config.toml: there is a mistake"},
		{"a repository's", "", hiddenIn["a version"], "herdsman.config.toml: there is a mistake"},
	} {
		write(f.user)
		mustWrite(t, inRepo, f.repository)
		before := len(log.String())
		ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
		ended := make(chan struct{})
		go func() { defer close(ended); c.runViews(ctx) }()
		got := ""
		for ctx.Err() == nil && !strings.Contains(got, f.want) && !quotes(got) {
			time.Sleep(20 * time.Millisecond)
			got = log.String()[before:]
		}
		stop()
		<-ended
		if !strings.Contains(got, "tui_view") || !strings.Contains(got, f.want) || quotes(got) {
			t.Errorf("%s: %q", f.name, got)
		}
	}
	mustWrite(t, inRepo, "")

	// The settings are good, and a socket that they name does not answer.
	socket := filepath.Join(t.TempDir(), "HIDDEN.sock")
	write("[runtime.tui_view]\nenabled = true\nsocket = \"" + socket + "\"\n")
	if err := os.Remove(w.Core.Socket); err != nil {
		t.Fatal(err)
	}
	before := len(log.String())
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	ended := make(chan struct{})
	go func() { defer close(ended); c.runViews(ctx) }()
	got := ""
	for ctx.Err() == nil && !strings.Contains(got, "tui_view") {
		time.Sleep(20 * time.Millisecond)
		got = log.String()[before:]
	}
	stop()
	<-ended
	if !strings.Contains(got, "does not answer") || strings.Contains(got, w.Core.Socket) || quotes(got) {
		t.Errorf("a core that is away: %q", got)
	}
	if err := c.ensureView(t.Context(), e, true); err == nil || !strings.Contains(err.Error(), w.Core.Socket) {
		t.Errorf("whoever asks gets the place: %v", err)
	}
	_, away := herdr.New(socket).Check(t.Context())
	for _, err := range []error{away, fmt.Errorf("mirror helper launch uncertain: %w", away), viewError{errors.New("the server at " + socket + " says no"), []string{socket}}} {
		if got := viewProblem(err); !strings.Contains(err.Error(), "HIDDEN") || !strings.Contains(got, "does not answer") || quotes(got) {
			t.Errorf("%q from %v", got, err)
		}
	}

	for text, want := range map[string]string{
		"[runtime.core]\nready_timeout = \"HIDDEN\"\n": "herdsman runtime doctor",
		"[runtime.tui_view]\nenabled = true\n":         "requires an explicit absolute socket path",
		hiddenIn["a choice"]:                           "there is a mistake; herdsman config show",
		overriding("ready_timeout = \"7s\"") + "[projects.\"github.com/ACME/App\".runtime.core]\nready_timeout = \"7s\"\n": "settings for single repositories",
	} {
		write(text)
		if err := c.ensureView(t.Context(), e, true); err == nil || !strings.Contains(viewProblem(err), want) || quotes(viewProblem(err)) {
			t.Errorf("%q: %v", text, err)
		}
	}
	if got := viewProblem(errors.New("the socket does not answer")); got != "the socket does not answer" {
		t.Error(got)
	}
	for _, ev := range h.d.hub.read("runtime", eventPosition{}, 1000, 1<<20, 0, 0, 0).events {
		if strings.Contains(string(ev.Payload), "HIDDEN") {
			t.Errorf("%s", ev.Payload)
		}
	}
}

// The rules of the policy are settings too.
func TestADeniedAutomationLogsNoRuleOfThePolicy(t *testing.T) {
	home, state, project := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "proj")
	environ := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "PATH=" + os.Getenv("PATH")}
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAutomationConfig(t, project, "touch first")
	writeUserConfig(t, environ, "[policy]\ndeny = [\"/HIDDEN@example.org/bin/touch\"]\n")
	settings, _, err := automations.LoadProject(project, environ)
	if err != nil {
		t.Fatal(err)
	}
	store, err := automations.DefaultApprovals(environ)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Approve(project, settings.Rules[0]); err != nil {
		t.Fatal(err)
	}
	sink := newAutomationSink(state, environ, herdr.New(filepath.Join(state, "no-herdr")), &strings.Builder{}, func(string) {})
	if err := sink.Deliver(context.Background(), ops.OutboxEvent{Key: "k", Topic: route.TopicStarted, Payload: fmt.Sprintf(startedPayloadFormat, project)}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(state, "automations", "log.jsonl"))
	if err != nil || !strings.Contains(string(got), `"status":"denied"`) || !strings.Contains(string(got), "[policy] deny") || strings.Contains(string(got), "HIDDEN") {
		t.Errorf("%s %v", got, err)
	}
}

// Which socket Herdr has is a setting of the environment.
func TestAPauseOnTheTUILogsNoSocket(t *testing.T) {
	home, state, project := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "proj")
	environ := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "PATH=" + os.Getenv("PATH")}
	mustWrite(t, filepath.Join(project, "herdsman.config.toml"), "[automations]\nexperimental = true\n[automations.on.\"route.started\"]\nbuiltin = \"route pause\"\n")
	settings, _, err := automations.LoadProject(project, environ)
	if err != nil {
		t.Fatal(err)
	}
	store, err := automations.DefaultApprovals(environ)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Approve(project, settings.Rules[0]); err != nil {
		t.Fatal(err)
	}
	client := herdr.New(filepath.Join(t.TempDir(), "HIDDEN.sock"))
	sink := newAutomationSink(state, environ, client, &strings.Builder{}, func(string) {})
	sink.orchestrator = harborOrchestrator
	if err := sink.Deliver(context.Background(), ops.OutboxEvent{Key: "k", Topic: route.TopicStarted, Payload: fmt.Sprintf(startedPayloadFormat, project)}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(state, "automations", "log.jsonl"))
	if err != nil || !strings.Contains(string(got), `"status":"failed"`) || !strings.Contains(string(got), "the Herdr server does not answer") || strings.Contains(string(got), "HIDDEN") {
		t.Errorf("%s %v", got, err)
	}
	// Herdr can also go away after it named the agents.
	pause := RoutePause(client, func(context.Context, automations.Event) ([]string, error) { return []string{"pane-1"}, nil })
	if err := pause(context.Background(), automations.Event{Values: map[string]string{"route": "harbor"}}); err == nil || !strings.Contains(err.Error(), "pane-1: the Herdr server does not answer") || strings.Contains(err.Error(), "HIDDEN") {
		t.Error(err)
	}
}

// A pause can answer with the reason of an operation before it.
func TestAnAutomaticPauseHasNoReasonOfAnOperation(t *testing.T) {
	h, _, _ := runtimeSinkHarness(t, "review.p0", "/srv/HIDDEN")
	if err := h.d.pauseRoute(context.Background(), "/srv/HIDDEN", "HIDDEN"); err == nil || !strings.Contains(err.Error(), "herdsman pause") || strings.Contains(err.Error(), "HIDDEN") {
		t.Error(err)
	}
}

func TestTheReconcilerLogsNoSocketOfTheSettings(t *testing.T) {
	log := &logLines{}
	h, w := newCoreHarnessWith(t, func(cfg *Config) { cfg.Log = log.add })
	c := h.d.coreRT()
	c.cfg.NoReconcile = false
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	// A core that lacks a method ends the reconciler; one that is away does not.
	w.Core.Drop("events.subscribe")
	hidden := filepath.Join(filepath.Dir(w.Core.Socket), "HIDDEN.sock")
	if err := os.Symlink(w.Core.Socket, hidden); err != nil {
		t.Fatal(err)
	}
	c.watch(ctx, hidden)
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(log.String(), "reconciler"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no line in the log")
		}
	}
	if got := log.String(); !strings.Contains(got, "events.subscribe") || !strings.Contains(got, "[runtime.core]") || strings.Contains(got, "HIDDEN") {
		t.Errorf("%q", got)
	}
	if got := c.reconcilerProblem(hidden, errors.New("no "+hidden)); !strings.Contains(got, "does not answer") || strings.Contains(got, "HIDDEN") {
		t.Errorf("%q", got)
	}
	// The daemon's own core is no setting.
	if got := c.reconcilerProblem(w.Core.Socket, errors.New("x")); got != "herdr-core reconciler on "+w.Core.Socket+": x" {
		t.Errorf("%q", got)
	}
}

func TestAWakeThatFailsNamesNoSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "HIDDEN.sock")
	_, away := herdr.New(socket).Check(t.Context())
	if err := wakeProblem(fmt.Errorf("%w: %s", notice.ErrQueueNotReady, away), socket); !errors.Is(err, notice.ErrQueueNotReady) || strings.Contains(err.Error(), "HIDDEN") {
		t.Error(err)
	}
	if err := wakeProblem(away, ""); err == nil || errors.Is(err, notice.ErrQueueNotReady) || strings.Contains(err.Error(), "HIDDEN") {
		t.Error(err)
	}
	if err := wakeProblem(notice.ErrQueueNotReady, "/x"); err != notice.ErrQueueNotReady {
		t.Error(err)
	}
}

// The whole way of a wake, from the notice to the event, with a core that went away.
func TestAWakeWithoutCorePublishesNoSocket(t *testing.T) {
	r := newWorkerRig(t, NoticeConfig{})
	c, ctx := r.h.d.coreRT(), testCtxD(t)
	at := slices.IndexFunc(r.execs, func(e runtime.Execution) bool { return e.HarnessKind == "codex" })
	if at < 0 {
		t.Fatal("no codex")
	}
	e, dir := r.execs[at], t.TempDir()
	const conversation = "0b7f3c1e-5d2a-4c8e-9f10-2a3b4c5d6e7f"
	e.Conversation = &runtime.Conversation{Value: conversation, Provenance: core.ProvenanceCodexRollout}
	e.Observation.Process, e.Observation.Readiness = runtime.ProcessLive, runtime.ReadinessReady
	e.Observation.Visibility, e.Observation.Program = runtime.VisibilityVerified, runtime.ProgramDone
	e, err := c.records.Put(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	svc := r.h.d.noticeSvc()
	if err := svc.Approve(e, dir); err != nil {
		t.Fatal(err)
	}
	n, err := svc.Issue(ctx, notice.IssueRequest{Key: "task", Kind: notice.KindBrief, Execution: e.ID, Content: "a task"})
	if err != nil {
		t.Fatal(err)
	}
	// What a wake looks at before it dials: the conversation, the program and its version.
	when := time.Now().Add(time.Second)
	c.cfg.Sessions = &core.SessionRoots{Codex: filepath.Join(dir, "sessions")}
	mustWrite(t, filepath.Join(dir, "sessions", when.Format("2006"), when.Format("01"), when.Format("02"), "rollout-"+when.Format("2006-01-02T15-04-05")+"-"+conversation+".jsonl"),
		fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":%q}}`+"\n"+`{"notice":%q}`+"\n", when.UTC().Format(time.RFC3339), conversation, e.Cwd, n.ID))
	binary := filepath.Join(dir, "codex")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho codex-cli 0.164.0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.w.Procs.Put(e.Evidence.PID, 1, binary, "--no-daemon")
	if err := os.Remove(r.w.Core.Socket); err != nil {
		t.Fatal(err)
	}
	if err := svc.QueueWake(ctx, e.ID); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range r.h.d.hub.read("runtime", eventPosition{}, 1000, 1<<20, 0, 0, 0).events {
		if text := string(ev.Payload); strings.Contains(text, "queue_unavailable") {
			found = true
			if !strings.Contains(text, "does not answer") || strings.Contains(text, r.w.Core.Socket) {
				t.Error(text)
			}
		}
	}
	if !found {
		t.Error("no event")
	}
}

// awaySender is a core whose connection breaks while it types.
type awaySender struct{ core.Sender }

func (awaySender) Send(context.Context, string, string, string) (hc.SendResult, error) {
	return hc.SendResult{}, &net.OpError{Op: "read", Net: "unix", Addr: &net.UnixAddr{Name: "/HIDDEN.sock", Net: "unix"}, Err: errors.New("broken pipe")}
}

func TestASubmitWithoutAnAnswerPublishesNoSocket(t *testing.T) {
	r := newWorkerRig(t, NoticeConfig{})
	c := r.h.d.coreRT()
	c.cfg.Person = func(route.Caller) error { return nil }
	submitter := c.submitter()
	dial := submitter.DialFor
	submitter.DialFor = func(ctx context.Context, e runtime.Execution) (core.Sender, func(), error) {
		sender, end, err := dial(ctx, e)
		return awaySender{sender}, end, err
	}
	r.w.Procs.Put(os.Getpid(), 1, "zsh")
	if err := r.h.d.noticeSvc().Approve(r.execs[0], t.TempDir()); err != nil {
		t.Fatal(err)
	}
	res, err := routeClient(t, r.h).Runtime.Submit(testCtxD(t), &daemonv1.RuntimeServiceSubmitRequest{ExecutionId: r.execs[0].ID, Text: "go on", Pid: int64(os.Getpid()), Confirmed: true})
	if err != nil || res.GetState() != core.SubmitUnresolved || !strings.Contains(res.GetDetail(), "HIDDEN") {
		t.Fatalf("whoever asked gets the place: %+v %v", res, err)
	}
	found := false
	for _, ev := range r.h.d.hub.read("runtime", eventPosition{}, 1000, 1<<20, 0, 0, 0).events {
		found = found || strings.Contains(string(ev.Payload), "submit_unresolved") && strings.Contains(string(ev.Payload), "may still be typed")
		if strings.Contains(string(ev.Payload), "HIDDEN") {
			t.Errorf("%s", ev.Payload)
		}
	}
	if !found {
		t.Error("no event")
	}
}

// A hang is not a mistake in the settings.
func TestASweepSaysThatTheSettingsHang(t *testing.T) {
	if err := settingsProblem(errSettingsHang); !errors.Is(err, errSettingsHang) {
		t.Error(err)
	}
}

// settingsReaders are the functions of this package that read the settings, and where an
// error of theirs goes. The text of such an error can quote a file. An answer to the person
// who asked may do that, and a log or an event may not.
var settingsReaders = map[string]string{
	"configuredUsage":        "log and status: config.SafeError",
	"configuredRetention":    "log: settingsProblem, in readRetention; a command gets it as it is",
	"newAutomationSink":      "log of the automations: a fixed sentence",
	"coreRuntime.ensureView": "log and event: viewProblem, in runViews; whoever asks for the view gets it as it is",

	"configRPC.loadNamed":          "answer to config show, up and the like; for the view see ensureView",
	"Daemon.existingRuntimeConfig": "answer to up and runtime doctor",
	"loadWithoutView":              "answer, or left out by executionEndpoint and appFor",
	"runtimeService.Doctor":        "answer to runtime doctor",
	"loadPolicyNamed":              "answer, or the reason of an operation, which only whoever asks for it gets; restricted takes any error as a yes",
	"routeService.upOnce":          "answer to up",
	"routeService.request":         "answer to up",
	"projectFile":                  "answer to config",
	"configRPC.Export":             "answer to config export",
	"WorktreeService.shapeOf":      "answer to a command about worktrees",
	"repository.chosenBy":          "answer to a command about worktrees, or the reason of an operation",
	"markedContextRepo":            "left out: a folder that cannot be read is not the one",
	"AdminEnv.automationsDryRun":   "answer to daemon automations",
	"planAgain":                    "answer to up",
	"WorktreeService.loadSettings": "answer to a command about worktrees, or the reason of an operation",
	"automationsOpen":              "answer to daemon automations",
	"SuggestService.pins":          "answer to suggest",
	"SuggestService.userFile":      "answer to suggest",
	"readUserConfig":               "answer to suggest",
}

// loaders are the functions that read the settings, by the package they are in.
var loaders = map[string][]string{
	"github.com/arafathusayn/herdsman/sdk/config":           {"Load", "ReadFile", "UserFile", "ProjectFile", "FileIn", "ProjectKeys", "ProjectSettings"},
	"github.com/arafathusayn/herdsman/internal/repoconfig":  {"Load", "LoadNamed", "AdmitFile", "AdmitEnvironment"},
	"github.com/arafathusayn/herdsman/internal/automations": {"LoadProject"},
}

// readersIn are the functions and variables of a file that use a loader. A method has the
// name of its type before its own.
func readersIn(t *testing.T, name string, source any) (readers []string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string][]string{} // the loaders, by the name that the file has for their package
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		as := filepath.Base(path)
		if spec.Name != nil {
			as = spec.Name.Name
		}
		if loaders[path] != nil && as == "." {
			t.Errorf("%s: import %s with a name, or nobody can tell who uses it", name, path)
		}
		named[as] = append(named[as], loaders[path]...)
	}
	for _, decl := range file.Decls {
		who := ""
		switch d := decl.(type) {
		case *ast.FuncDecl:
			who = d.Name.Name
			if d.Recv != nil {
				of := d.Recv.List[0].Type
				if star, ok := of.(*ast.StarExpr); ok {
					of = star.X
				}
				if generic, ok := of.(*ast.IndexExpr); ok {
					of = generic.X
				}
				who = of.(*ast.Ident).Name + "." + who
			}
		case *ast.GenDecl:
			if spec, ok := d.Specs[0].(*ast.ValueSpec); ok {
				who = spec.Names[0].Name
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			if use, ok := n.(*ast.SelectorExpr); ok {
				if of, ok := use.X.(*ast.Ident); ok && slices.Contains(named[of.Name], use.Sel.Name) && !slices.Contains(readers, who) {
					readers = append(readers, who)
				}
			}
			return true
		})
	}
	return readers
}

func TestAReaderIsFoundUnderAnyName(t *testing.T) {
	const source = `package p

import (
	cfg "github.com/arafathusayn/herdsman/sdk/config"
	config "example.org/other"
)

var load = cfg.Load

func (a *one) Doctor() { cfg.ReadFile("") }
func (b two[T]) Doctor() { func() { cfg.Load(cfg.Options{}) }() }
func (c three) Doctor() { config.Load() }
func plain() { cfg.UserDir(nil) }
`
	if got := readersIn(t, "p.go", source); !slices.Equal(got, []string{"load", "one.Doctor", "two.Doctor"}) {
		t.Error(got)
	}
}

// Whoever adds a reader says in settingsReaders where its errors go.
func TestEveryReaderOfTheSettingsIsKnown(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{"coreRuntime.ensureView": true} // It reads through configRPC.loadNamed.
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, who := range readersIn(t, name, nil) {
			found[who] = true
			if settingsReaders[who] == "" {
				t.Errorf("%s: %s reads the settings: say in settingsReaders where its error goes, and show no text of a file in a log or an event", name, who)
			}
		}
	}
	for who := range settingsReaders {
		if !found[who] {
			t.Errorf("%s reads no settings any more", who)
		}
	}
}
