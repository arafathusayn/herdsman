package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/coreconfig"
	"github.com/arafathusayn/herdsman/internal/suggest"
	"github.com/arafathusayn/herdsman/sdk/config"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const appSection = "[projects.\"github.com/Acme/App\"]"

// userSettings makes repo the repository acme/app and returns a writer of the
// user's file. The file spells the name in another letter case.
func userSettings(t *testing.T, repo string) func(text string) (path string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/app.git"}} {
		if _, err := (&gitrun.Runner{}).Run(context.Background(), repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(config.UserDir(os.Environ()), "config.toml")
	return func(text string) string {
		mustWrite(t, path, text)
		return path
	}
}

// overriding is a [runtime.core] and what follows it, for this repository alone.
func overriding(core string) string {
	return "[projects.\"github.com/Acme/App\".runtime.core]\n" + core + "\n"
}

func TestANewStartTakesTheRepositorysOverrides(t *testing.T) {
	h, w := newCoreHarness(t)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	optIn := filepath.Join(h.ph, "herdsman.config.toml")
	if err := os.Remove(optIn); err != nil {
		t.Fatal(err)
	}
	h.setDefaultBackend(runtime.BackendTUI)
	const general = "[runtime]\nbackend = \"herdr-tui\"\n[runtime.core]\nready_timeout = \"3s\"\nconnect_timeout = \"4s\"\n"
	path := write(general + "[projects.\"github.com/Acme/App\".runtime]\nbackend = \"herdr-core\"\n" + overriding("ready_timeout = \"7s\""))

	sel, rc, err := h.d.selectRuntime(repo, "", "", "")
	if err != nil || sel.Backend != runtime.BackendCore || sel.ConfigPath != path || sel.ConfigSection != appSection {
		t.Fatalf("the override's backend: %+v %v", sel, err)
	}
	if got := rc.Settings.ReadyTimeout; got.Value != "7s" || got.From != "user file "+path+" "+appSection {
		t.Errorf("ready timeout %v", got)
	}
	if got := rc.Settings.ConnectTimeout; got.Value != "4s" || got.From != "user file "+path {
		t.Errorf("connect timeout %v", got)
	}

	// Each stronger source wins, and is the one named.
	if sel, _, err := h.d.selectRuntime(repo, "", runtime.BackendTUI, ""); err != nil || sel.Backend != runtime.BackendTUI || sel.Source != runtime.SourceFlag || sel.ConfigSection != "" {
		t.Errorf("--backend: %+v %v", sel, err)
	}
	named := filepath.Join(t.TempDir(), "named.toml")
	mustWrite(t, named, "[runtime]\nbackend = \"herdr-tui\"\n")
	sel, rc, err = h.d.selectRuntime(repo, named, "", "")
	if err != nil || sel.Backend != runtime.BackendTUI || sel.ConfigPath != named || sel.ConfigSection != "" || rc.Settings.ReadyTimeout.Value != "7s" {
		t.Errorf("-c: %+v %v %v", sel, rc.Settings.ReadyTimeout, err)
	}
	mustWrite(t, optIn, "[runtime.core]\nready_timeout = \"9s\"\n")
	sel, rc, err = h.d.selectRuntime(repo, "", "", "")
	if err != nil || rc.Settings.ReadyTimeout.Value != "9s" || !strings.HasPrefix(rc.Settings.ReadyTimeout.From, "project file ") {
		t.Errorf("the repository's file: %v %v", rc.Settings.ReadyTimeout, err)
	}
	// That file says nothing of the backend, so it is not where it comes from.
	if sel.ConfigPath != path || sel.ConfigSection != appSection {
		t.Errorf("the backend's source: %+v", sel)
	}

	// Settings that are not this repository's change and hurt nothing.
	other := "[projects.\"github.com/other/x\".runtime]\nbackend = \"nope\"\n[projects.\"github.com/other/x\".runtime.core]\nready_timeout = [1]\n"
	write(general + other)
	if sel, _, err := h.d.selectRuntime(repo, "", "", ""); err != nil || sel.Backend != runtime.BackendTUI || sel.ConfigPath != path || sel.ConfigSection != "" {
		t.Errorf("another repository's settings: %+v %v", sel, err)
	}
	write(general + "[projects.\"github.com/acme/app\".runtime]\nbackend = \"nope\"\n")
	if _, _, err := h.d.selectRuntime(repo, "", "", ""); runtime.CodeOf(err) != runtime.CodeUnknownBackend || !strings.Contains(err.Error(), path+" [projects.\"github.com/acme/app\"]") {
		t.Errorf("a bad backend of its own: %v", err)
	}
	if err := h.d.taskBackend(context.Background(), repo); err == nil {
		t.Error("a task started on a bad override")
	}
	sel, rc, err = h.d.selectRuntime(repo, "", "", runtime.BackendCore)
	if err != nil || sel.Backend != runtime.BackendCore || !strings.Contains(rc.keptOutBy(rc.Settings.Endpoint()), path+" [projects.\"github.com/acme/app\"] is \"nope\"") {
		t.Errorf("a route that exists: %+v %q %v", sel, rc.keptOutBy(rc.Settings.Endpoint()), err)
	}
	_ = w
}

// A start that is on its way goes on with what it recorded, whatever the user's
// settings for this repository alone say by then, and also after a restart of
// the daemon.
func TestAnExistingCoreRouteKeepsWhatItStartedWith(t *testing.T) {
	h, w := newCoreHarness(t)
	ctx := context.Background()
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	first := "[projects.\"github.com/Acme/App\".runtime.app]\nbinary = \"first-app\"\n"
	write(first)
	if _, err := routeClient(t, h).Route.Up(ctx, coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, routeClient(t, h), repo); start.GetState() != "stopped" {
		t.Fatalf("the start is not on its way: %+v", start)
	}
	if app := route.CoreAppOf(journaledStart(t, h, repo, "harbor")); app.Binary != "first-app" {
		t.Fatalf("the start's app: %+v", app)
	}
	elsewhere := filepath.Join(h.ph, "elsewhere.sock")
	for name, text := range map[string]string{
		"another core and app":   overriding("socket = \""+elsewhere+"\"") + "[projects.\"github.com/Acme/App\".runtime.app]\nbinary = \"second-app\"\n",
		"over a general core":    "[runtime.core]\nsocket = \"/srv/general.sock\"\n" + overriding("socket = \""+elsewhere+"\""),
		"a value that is no use": overriding("ready_timeout = \"soon\""),
		"nothing changed":        first,
		"another backend":        "[projects.\"github.com/Acme/App\".runtime]\nbackend = \"nope\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			write(text)
			h.restart()
			c := routeClient(t, h)
			for _, goOn := range []bool{false, true} {
				again := coreUp(repo)
				again.Continue = goOn
				res, err := c.Route.Up(ctx, again)
				if err != nil || res.GetStart().GetBackend() != runtime.BackendCore {
					t.Fatalf("up again, continue %v: %v %v", goOn, res, err)
				}
				waitHalt(t, c, repo)
			}
			op := journaledStart(t, h, repo, "harbor")
			ep, _ := route.CoreEndpointOf(op)
			if ep.Socket != w.Core.Socket || route.CoreAppOf(op).Binary != "first-app" || h.d.coreRT().endpointOf(repo, "harbor") != w.Core.Socket {
				t.Fatalf("the start moved: %+v %+v", ep, route.CoreAppOf(op))
			}
			doc, err := (&runtimeService{d: h.d}).Doctor(ctx, &daemonv1.RuntimeServiceDoctorRequest{Repo: repo, Route: &corev1.RouteId{Value: "harbor"}})
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]*daemonv1.RuntimeCheck{}
			for _, ch := range doc.GetChecks() {
				got[ch.GetName()] = ch
			}
			if name == "nothing changed" || name == "another backend" {
				return // The harness's file sets the backend, above the override.
			}
			if ch := got["repository-settings"]; ch.GetState() != "warn" {
				t.Errorf("doctor does not say that the settings are not used: %v", doc.GetChecks())
			}
			if ch := got["core-socket"]; ch.GetState() != "ok" || !strings.Contains(ch.GetDetail(), w.Core.Socket) || !strings.HasPrefix(got["app-binary"].GetDetail(), "first-app") {
				t.Errorf("doctor's socket and app: %v, %v", ch, got["app-binary"])
			}
		})
	}
	// Only what is new stops.
	write(overriding("ready_timeout = \"soon\""))
	fresh := coreUp(repo)
	fresh.Route, fresh.DryRun = &corev1.RouteId{Value: "other"}, true
	if _, err := routeClient(t, h).Route.Up(ctx, fresh); codeOf(err) != rpc.InvalidArgument || !strings.Contains(err.Error(), "ready_timeout") {
		t.Fatalf("a new route on a bad value: %v", err)
	}
	// The general settings are compared as before.
	write("[runtime.core]\nsocket = \"" + elsewhere + "\"\n")
	again := coreUp(repo)
	again.Continue = true
	if _, err := routeClient(t, h).Route.Up(ctx, again); codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), runtime.CodeBackendMigrationRequired) {
		t.Fatalf("another core in the general settings: %v", err)
	}
}

// General settings that are complete only with those for the repository are the
// settings in force, for a route that exists too.
func TestACoreRouteGoesOnWithSettingsThatNeedTheOverride(t *testing.T) {
	h, w := newCoreHarness(t)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	c := routeClient(t, h)
	tui := filepath.Join(h.ph, "tui.sock")
	const general = "[runtime.tui_view]\nenabled = true\n"
	socket := "[projects.\"github.com/Acme/App\".runtime.tui_view]\nsocket = \"" + tui + "\"\n"
	write(general + socket)
	up := func(goOn bool) error {
		req := coreUp(repo)
		req.Continue = goOn
		_, err := c.Route.Up(t.Context(), req)
		return err
	}
	if err := up(false); err != nil {
		t.Fatal(err)
	}
	waitHalt(t, c, repo)
	first := latestStart(t, h, repo).ID
	for _, goOn := range []bool{false, true} {
		if err := up(goOn); err != nil {
			t.Fatalf("up again, continue %v: %v", goOn, err)
		}
		waitHalt(t, c, repo)
	}
	if latestStart(t, h, repo).ID != first {
		t.Fatal("up made another start")
	}
	doc, err := (&runtimeService{d: h.d}).Doctor(t.Context(), &daemonv1.RuntimeServiceDoctorRequest{Repo: repo, Route: &corev1.RouteId{Value: "harbor"}})
	if err != nil {
		t.Fatal(err)
	}
	view := ""
	for _, ch := range doc.GetChecks() {
		if ch.GetName() == "repository-settings" || ch.GetName() == "selection" && ch.GetState() != "ok" {
			t.Errorf("doctor: %v", ch)
		}
		if strings.HasPrefix(ch.GetName(), "tui-view") {
			view += ch.GetDetail()
		}
	}
	if !strings.Contains(view, tui) {
		t.Errorf("doctor does not show the view's socket: %v", doc.GetChecks())
	}
	// A mistake beside the socket is the repository's settings' alone.
	write(general + socket + overriding("ready_timeout = \"soon\""))
	if err := up(true); err != nil {
		t.Errorf("a bad value beside the socket: %v", err)
	}
	waitHalt(t, c, repo)
	// Tasks from before their core and app were recorded have the general ones.
	write(general + "[runtime.core]\nsocket = \"/srv/general.sock\"\n[runtime.app]\nhome = \"" + w.AppHome + "\"\n" + socket)
	old := runtime.Execution{Repo: repo}
	if ep, app := h.d.coreRT().executionEndpoint(old), h.d.coreRT().appFor(old); ep.Socket != "/srv/general.sock" || app == nil || app.Home != w.AppHome {
		t.Errorf("an older task: %+v %+v", ep, app)
	}
	// The same value without the socket is of no use to a new route or an old one.
	write(general)
	if err := up(true); err == nil || !strings.Contains(err.Error(), "absolute socket") {
		t.Errorf("incomplete general settings: %v", err)
	}
	// A general core of another address is compared as ever.
	write(general + "[runtime.core]\nsocket = \"" + filepath.Join(h.ph, "elsewhere.sock") + "\"\n" + socket)
	if err := up(true); err == nil || !strings.Contains(err.Error(), runtime.CodeBackendMigrationRequired) || !strings.Contains(err.Error(), w.Core.Socket) {
		t.Errorf("another core in the general settings: %v", err)
	}
}

// [launch] counts only with a file named by -c. The user's settings for the
// repository fill what that file leaves out.
func TestLaunchTakesTheRepositorysOverridesBelowTheNamedFile(t *testing.T) {
	h := newHarness(t)
	s := &routeService{d: h.d}
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	own := "[projects.\"github.com/Acme/App\".launch]\ncommand = [\"own\"]\n"
	general := "[launch]\ncommand = [\"general\"]\n[launch.env]\nA = \"general\"\nB = \"general\"\nC = \"general\"\n"
	write(general + own + "[projects.\"github.com/Acme/App\".launch.env]\nB = \"own\"\nC = \"own\"\n")
	read := func(file string) (route.UpRequest, error) {
		t.Helper()
		req := upRequest(repo)
		if file != "" {
			req.ConfigPath = writeLaunchConfig(t, h.dir, file)
		}
		q, err := s.request(req)
		if err == nil {
			q.Launch, err = configuredLaunch(q, repoconfig.Load)
		}
		return q, err
	}
	q, err := read("[launch.env]\nC = \"named\"\n")
	if err != nil || q.Launch == nil || q.Launch.Command[0] != "own" || q.Launch.Env["A"] != "general" || q.Launch.Env["B"] != "own" || q.Launch.Env["C"] != "named" {
		t.Fatalf("%+v %v", q.Launch, err)
	}
	if q, err = read("[launch]\ncommand = [\"named\"]\n"); err != nil || q.Launch.Command[0] != "named" {
		t.Fatalf("the named file: %+v %v", q.Launch, err)
	}
	mustWrite(t, filepath.Join(repo, "herdsman.config.toml"), "[launch]\ncommand = [\"repository\"]\n")
	if q, err = read(""); err != nil || q.Launch != nil {
		t.Fatalf("without -c: %+v %v", q.Launch, err)
	}

}

// The same command goes on with a start that is on its way, also when the
// user's settings for the repository came after it or are of no use. Only what
// is new stops at those.
func TestAStartOnItsWayIsNotStoppedByLaterLaunchOverrides(t *testing.T) {
	h, _ := newCoreHarness(t)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	c := routeClient(t, h)
	req := coreUp(repo)
	req.OrchestratorCommand = ""
	req.ConfigPath = writeLaunchConfig(t, h.dir, "[launch]\ncommand = [\"codex\", \"--no-daemon\"]\n")
	if _, err := c.Route.Up(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, c, repo); start.GetState() != "stopped" {
		t.Fatalf("the start is not on its way: %+v", start)
	}
	first := latestStart(t, h, repo)
	for _, own := range []string{"[[projects.\"github.com/Acme/App\".launch.prelude]]\nargv = [\"later\"]\n", "[projects.\"github.com/Acme/App\".launch]\nprelude_timeout = \"soon\"\n"} {
		write(own)
		if _, err := c.Route.Up(t.Context(), req); err != nil {
			t.Fatalf("up again with %q: %v", own, err)
		}
		waitHalt(t, c, repo)
		if now := latestStart(t, h, repo); now.ID != first.ID || now.Plan != first.Plan {
			t.Fatalf("another start: %s", now.Plan)
		}
	}
	fresh := coreUp(repo)
	fresh.Route, fresh.OrchestratorCommand, fresh.ConfigPath = &corev1.RouteId{Value: "other"}, "", req.ConfigPath
	if _, err := c.Route.Up(t.Context(), fresh); codeOf(err) != rpc.InvalidArgument || !strings.Contains(err.Error(), "prelude_timeout") {
		t.Fatalf("a new route on a bad value: %v", err)
	}
	// Another command is another plan, whatever the settings are.
	req.AdjutantCommand = "claude --verbose"
	if _, err := c.Route.Up(t.Context(), req); err == nil || !strings.Contains(err.Error(), "herdsman up harbor --continue") {
		t.Fatalf("another command: %v", err)
	}
}

// A start after a failed one is new: it launches what the settings in force
// say, or nothing. The plan prints no value of a variable, so one without the
// overrides can read the same as the failed one.
func TestAStartAfterAFailedOneHasTheOverridesInForce(t *testing.T) {
	h := newHarness(t)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	c := routeClient(t, h)
	const general = "[launch.env]\nTARGET = \"general\"\n[projects.\"github.com/Acme/App\".launch.env]\nTARGET = \"project\"\n"
	req := upRequest(repo)
	req.DryRun, req.OrchestratorCommand, req.Caller = false, "", &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	req.ConfigPath = writeLaunchConfig(t, h.dir, "[launch]\ncommand = [\"codex\"]\n")
	blocked := filepath.Join(repo, ".herdsman")
	mustWrite(t, blocked, "")
	launched := func() (steps string) {
		for _, st := range latestStart(t, h, repo).Steps {
			steps += st.Spec
		}
		return steps
	}
	write(general)
	if _, err := c.Route.Up(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, c, repo); start.GetState() != "failed" || !strings.Contains(launched(), `"TARGET":"project"`) {
		t.Fatalf("the first start: %+v", start)
	}
	failed := latestStart(t, h, repo).ID
	write("[launch.env]\nTARGET = \"general\"\n[projects.\"github.com/Acme/App\".launch]\nprelude_timeout = \"soon\"\n")
	if _, err := c.Route.Up(t.Context(), req); codeOf(err) != rpc.InvalidArgument || latestStart(t, h, repo).ID != failed {
		t.Fatalf("a new start without the overrides: %v", err)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	write(general + "EXTRA = \"required\"\n")
	if _, err := c.Route.Up(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	waitHalt(t, c, repo)
	if steps := launched(); latestStart(t, h, repo).ID == failed || !strings.Contains(steps, `"TARGET":"project"`) || !strings.Contains(steps, `"EXTRA":"required"`) || strings.Contains(steps, `"TARGET":"general"`) {
		t.Fatalf("the next start launches: %s", steps)
	}
}

// A start on herdr-core after a failed one is still the same route, so it shows
// its agents in the app of the first.
func TestACoreStartAfterAFailedOneKeepsTheApp(t *testing.T) {
	h, w := newCoreHarness(t)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	c := routeClient(t, h)
	app := func(name string) {
		write("[projects.\"github.com/Acme/App\".runtime.app]\nbinary = \"" + name + "\"\n")
	}
	app("first-app")
	w.Core.Fail("machine.exec", "internal")
	if _, err := c.Route.Up(t.Context(), coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, c, repo); start.GetState() != "failed" {
		t.Fatalf("the start did not fail: %+v", start)
	}
	failed := latestStart(t, h, repo).ID
	app("second-app")
	if _, err := c.Route.Up(t.Context(), coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	waitHalt(t, c, repo)
	if now := latestStart(t, h, repo); now.ID == failed || route.CoreAppOf(now).Binary != "first-app" {
		t.Fatalf("the next start's app: %+v", route.CoreAppOf(now))
	}
}

// A standalone task has no start in the journal: its record holds the core and
// the app it was launched with.
func TestACoreTaskKeepsItsCoreAndApp(t *testing.T) {
	h, w := newCoreHarness(t)
	ctx := context.Background()
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	write("[projects.\"github.com/Acme/App\".runtime.app]\nhome = \"" + w.AppHome + "\"\n")
	got, err := h.d.coreTask(ctx, route.TaskLaunch{Repo: repo, Path: repo, Task: "fix", Branch: "fix", Command: []string{"claude"}})
	if err != nil {
		t.Fatal(err)
	}
	c := h.d.coreRT()
	e, ok := c.viewExecution(ctx, got.Execution.ID)
	if !ok || e.App == nil || e.App.Chosen == nil || e.App.Chosen.Home != w.AppHome {
		t.Fatalf("the record's app: %+v", e.App)
	}
	write(overriding("socket = \"/srv/other.sock\"") + "[projects.\"github.com/Acme/App\".runtime.app]\nhome = \"/srv/other-app\"\n")
	if app := c.appFor(e); app == nil || app.Home != w.AppHome {
		t.Errorf("the task's app moved: %+v", app)
	}
	if ep := c.executionEndpoint(e); ep.Socket != w.Core.Socket {
		t.Errorf("the task's core moved: %+v", ep)
	}
	// A record from before either was kept reads as it did then.
	e.App = &runtime.AppBinding{}
	if ep, app := c.executionEndpoint(e), c.appFor(e); ep.Socket != w.Core.Socket || app != nil {
		t.Errorf("an older record: %+v %+v", ep, app)
	}

	// The view only displays the agent, so it follows the settings in force, and
	// one that cannot be used is no reason to say that nothing was shown.
	for text, want := range map[string]string{
		"[projects.\"github.com/Acme/App\".runtime.tui_view]\nenabled = true\n": "absolute socket",
		overriding("ready_timeout = \"soon\""):                                  "ready_timeout",
	} {
		write(text)
		shown, err := (&runtimeService{d: h.d}).Show(ctx, &daemonv1.RuntimeServiceShowRequest{ExecutionId: got.Execution.ID})
		if err != nil || shown.GetBackend() != runtime.BackendCore || len(shown.GetProblems()) != 1 || !strings.Contains(shown.GetProblems()[0], want) {
			t.Errorf("show with %q: %v %v", text, shown, err)
		}
	}
}

// The view loop asks for every agent every few seconds.
func TestARepositorysNameIsRememberedForAMinute(t *testing.T) {
	repo := t.TempDir()
	userSettings(t, repo)
	var names repositoryNames
	at := time.Unix(1794000000, 0)
	if key, err := names.key(repo, at); err != nil || key != "github.com/acme/app" {
		t.Fatalf("%q %v", key, err)
	}
	t.Setenv("PATH", t.TempDir())
	if key, err := names.key(repo, at.Add(59*time.Second)); err != nil || key != "github.com/acme/app" {
		t.Fatalf("git ran again: %q %v", key, err)
	}
	if _, err := names.key(repo, at.Add(time.Minute)); err == nil {
		t.Fatal("the name was not asked for again")
	}
}

func TestTheRuntimeDoctorGoesOnWithoutTheRepositorysName(t *testing.T) {
	h, _ := newCoreHarness(t)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	write(overriding("ready_timeout = \"7s\""))
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := (&runtimeService{d: h.d}).Doctor(context.Background(), &daemonv1.RuntimeServiceDoctorRequest{Repo: repo})
	if err != nil {
		t.Fatal(err)
	}
	said := ""
	for _, ch := range doc.GetChecks() {
		if ch.GetName() == "repository-settings" && ch.GetState() == "warn" {
			said = ch.GetDetail()
		}
	}
	if !strings.Contains(said, "remote get-url origin") || doc.GetSelection().GetBackend() != runtime.BackendCore {
		t.Fatalf("said %q, selected %v", said, doc.GetSelection())
	}
	if _, _, err := h.d.selectRuntime(repo, "", "", ""); err == nil {
		t.Fatal("a start went on without its repository's settings")
	}
}

// An inspect daemon starts no process, so it reads the name from the
// repository's own files.
func TestInspectRuntimeSettingsRunNoGit(t *testing.T) {
	common := filepath.Join(t.TempDir(), "main.git")
	linked, repo, plain := filepath.Join(common, "worktrees", "one"), t.TempDir(), t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	marker := fakeGit(t)
	mustWrite(t, filepath.Join(common, "config"), "[remote \"origin\"]\n\turl = git@github.com:acme/app.git\n")
	mustWrite(t, filepath.Join(linked, "commondir"), "../..\n")
	mustWrite(t, filepath.Join(repo, ".git"), "gitdir: "+linked+"\n")
	mustWrite(t, filepath.Join(plain, ".git", "config"), "[core]\n\tbare = false\n")
	mustWrite(t, filepath.Join(config.UserDir(os.Environ()), "config.toml"), "[runtime.core]\nready_timeout = \"3s\"\n"+overriding("ready_timeout = \"7s\""))
	d := &Daemon{cfg: Config{Inspect: true}}
	for root, want := range map[string]string{repo: "7s", plain: "3s"} {
		rc, err := d.readRuntimeConfig(root, "")
		if err != nil || rc.Settings.ReadyTimeout.Value != want {
			t.Errorf("%s: %v %v, want %s", root, rc.Settings.ReadyTimeout, err, want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("an inspect read ran git")
	}
}

func TestSuggestCatalogsFollowTheRepositorysOverrides(t *testing.T) {
	s := newSuggestService(t)
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	mustWrite(t, filepath.Join(repo, ".git", "refs", "keep"), "")
	mustWrite(t, filepath.Join(repo, ".git", "objects", "keep"), "")
	origin := func(text string) { mustWrite(t, filepath.Join(repo, ".git", "config"), text) }
	origin("[remote \"origin\"]\n\turl = https://github.com/acme/app.git\n")
	pin := func(name, digit string) string {
		return "https://example.test/" + name + "@" + strings.Repeat(digit, 40)
	}
	list := func(pins ...string) string { return "sources = [\"" + strings.Join(pins, "\", \"") + "\"]\n" }
	user := filepath.Join(s.userConfigFolder(), "config.toml")
	mustWrite(t, user, "[suggest]\n"+list(pin("a", "1"), pin("b", "1"))+
		"[projects.\"github.com/Acme/App\".suggest]\n"+list(pin("a", "2"), pin("c", "2"))+
		"[projects.\"github.com/other/x\".suggest]\n"+list("not a pin"))
	mustWrite(t, filepath.Join(repo, "herdsman.config.toml"), "[suggest]\n"+list(pin("a", "3"), pin("b", "3"), pin("c", "3"), pin("d", "3")))
	read := func() (string, []suggest.Problem) {
		t.Helper()
		res, err := s.Sources(context.Background(), SuggestSourcesRequest{Dir: repo})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range res.Sources {
			out = append(out, strings.TrimPrefix(p.URL, "https://example.test/")+p.Commit[:1])
		}
		return strings.Join(out, " "), res.Problems
	}
	if got, problems := read(); got != "a2 c2 b1 d3" || len(problems) != 0 {
		t.Errorf("sources %q, problems %v", got, problems)
	}
	// The commands that edit go on with the general list.
	if pins, err := s.changeablePins(); err != nil || len(pins) != 2 || pins[0].String() != pin("a", "1") {
		t.Errorf("the list to edit: %v %v", pins, err)
	}

	// Without a name the general settings count, and that is said.
	origin("[broken")
	got, problems := read()
	if got != "a1 b1 c3 d3" || len(problems) != 1 || problems[0].File != user || !strings.Contains(problems[0].Err, "remote get-url origin") {
		t.Errorf("without a name: %q, %v", got, problems)
	}
	mustWrite(t, user, "[projects.\"github.com/acme/app\".suggest]\n"+list(pin("a", "2")))
	mustWrite(t, filepath.Join(repo, "herdsman.config.toml"), "")
	found, err := s.Search(context.Background(), SuggestSearchRequest{Dir: repo})
	if err != nil || len(found.Problems) != 1 || len(found.Items) == 0 {
		t.Errorf("a search without a name: %d items, %v, %v", len(found.Items), found.Problems, err)
	}

	// An inspect daemon reads the name from the repository's files.
	origin("[remote \"origin\"]\n\turl = https://github.com/acme/app.git\n")
	marker := fakeGit(t)
	s.Inspect = true
	if got, problems := read(); got != "a2" || len(problems) != 0 {
		t.Errorf("in inspect mode: %q, %v", got, problems)
	}
	origin("[core]\n")
	if got, problems := read(); got != "" || len(problems) != 0 {
		t.Errorf("in inspect mode without an origin: %q, %v", got, problems)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("an inspect read ran git")
	}
}

// A start from before the program and the app were recorded has the defaults,
// not what the settings say by now.
func TestAnOlderStartTakesNoNewProgram(t *testing.T) {
	rc := runtimeConfig{Existing: true, Settings: coreconfig.Settings{Binary: coreconfig.Setting{Value: "/new", From: "user file"}}}
	op := &ops.Operation{Steps: []ops.Step{{StepSpec: ops.StepSpec{Spec: `{"backend":"herdr-core","socket":"/srv/old.sock"}`}}}}
	ep, err := keptEndpoint(rc, op, runtime.BackendCore)
	if err != nil || ep.Socket != "/srv/old.sock" || ep.Binary != coreconfig.DefaultBinary {
		t.Fatalf("%+v %v", ep, err)
	}
	s := coreconfig.Settings{AppBinary: coreconfig.Setting{Value: "/new-app", From: "user file"}, AppHome: coreconfig.Setting{Value: "/new", From: "user file"}}
	if app := keptApp(s, op).App(); app != (coreconfig.App{}) {
		t.Fatalf("the app: %+v", app)
	}
}
