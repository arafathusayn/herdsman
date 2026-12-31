package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/route"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// A route's private inbox belongs to one route, however the starts meet.
func TestTwoCheckoutsNeverShareAnInbox(t *testing.T) {
	setup := func(t *testing.T) (request func(parent, name string) *daemonv1.UpRequest, up func(*daemonv1.UpRequest) *daemonv1.RouteStart) {
		h := newHarness(t)
		// The inbox's setup proof needs a sandbox policy file to prove.
		if err := os.MkdirAll(filepath.Join(h.home, ".claude"), 0o700); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(h.home, ".claude", "settings.json"), "{}\n")
		c := routeClient(t, h)
		herdrtest.ServeWorld(h.fx)
		request = func(parent, name string) *daemonv1.UpRequest {
			repo := filepath.Join(h.ph, parent, "proj")
			if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
				t.Fatal(err)
			}
			req := upRequest(repo)
			req.Route = &corev1.RouteId{Value: name}
			req.DryRun, req.AdjutantCommand, req.PairManual = false, "claude", true
			req.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
			return req
		}
		return request, func(req *daemonv1.UpRequest) *daemonv1.RouteStart {
			res, err := c.Route.Up(t.Context(), req)
			if err != nil {
				t.Error(err)
			}
			return res.GetStart()
		}
	}
	t.Run("at one time", func(t *testing.T) {
		request, up := setup(t)
		inboxes := make([]string, 4)
		var requests []*daemonv1.UpRequest
		for _, parent := range []string{"a", "b", "c", "d"} {
			requests = append(requests, request(parent, "harbor"))
		}
		var wg sync.WaitGroup
		for i, req := range requests {
			wg.Go(func() { inboxes[i] = up(req).GetInbox() })
		}
		wg.Wait()
		seen := map[string]bool{"": true}
		for _, inbox := range inboxes {
			if seen[inbox] {
				t.Fatalf("%q", inboxes)
			}
			seen[inbox] = true
		}
	})
	t.Run("the name to fall back to", func(t *testing.T) {
		request, up := setup(t)
		up(request("a", "harbor"))
		second := request("b", "harbor")
		second.DryRun = true
		planned := up(second).GetWorkspace()
		third := up(request("c", strings.TrimPrefix(planned, "proj-")))
		second.DryRun = false
		if got := up(second); third.GetWorkspace() != planned || got.GetInbox() == "" || got.GetInbox() == third.GetInbox() {
			t.Fatalf("planned %s; %s and %s", planned, got.GetInbox(), third.GetInbox())
		}
	})
}

// failedStarts starts a route that never gets as far as its agent, once with
// each of the configurations, and returns how often the prelude's tool ran.
func failedStarts(t *testing.T, between func(*herdrtest.World, *daemonv1.RouteStart), configs ...func(tool string) (config, line string)) string {
	t.Helper()
	h := newHarness(t)
	c := routeClient(t, h)
	world := herdrtest.ServeWorld(h.fx)
	world.SetRun(true)
	h.fx.Fail("agent.start", "internal")
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	count, tool := filepath.Join(h.dir, "count"), filepath.Join(h.dir, "record")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"ran $1\" >> '"+count+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, configure := range configs {
		req := upRequest(repo)
		req.DryRun, req.NoAdjutant, req.AdjutantCommand = false, true, ""
		req.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
		text, line := configure(tool)
		req.OrchestratorCommand = line
		req.ConfigPath = writeLaunchConfig(t, h.dir, "[launch]\ncommand = [\"codex\"]\n"+text)
		if _, err := c.Route.Up(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		start := waitStart(t, c, req.Route, repo)
		if start.GetState() != "failed" {
			t.Fatalf("%s: %s", start.GetState(), start.GetReason())
		}
		if between != nil {
			between(world, start)
		}
	}
	got, err := os.ReadFile(count)
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func TestAPreludeStepRunsAsOftenAsItMay(t *testing.T) {
	step := func(arg, more string) func(string) (string, string) {
		return func(tool string) (string, string) {
			return "[[launch.prelude]]\nargv = [\"" + tool + "\", \"" + arg + "\"]\n" + more, ""
		}
	}
	once := step("a", "once = true\n")
	if got := failedStarts(t, nil, once, step("b", ""), once); got != "ran a\nran b\n" {
		t.Errorf("a once step after another took its place: %q", got)
	}
	moved := func(tool string) (string, string) {
		first, _ := step("b", "")(tool)
		second, _ := once(tool)
		return first + second, ""
	}
	if got := failedStarts(t, nil, once, moved); got != "ran a\nran b\n" {
		t.Errorf("a once step under another number: %q", got)
	}
	line := func(tool string) (string, string) { return "", tool + " a && codex" }
	if got := failedStarts(t, nil, step("a", ""), line); got != "ran a\n" {
		t.Errorf("one command from the configuration and from a line: %q", got)
	}
	// An earlier version left markers that name no command.
	old := func(_ *herdrtest.World, start *daemonv1.RouteStart) {
		if err := os.Remove(filepath.Join(start.GetFolder(), ".steps", route.StepsOperation, "1.cmd")); err != nil {
			t.Fatal(err)
		}
	}
	if got := failedStarts(t, old, step("a", ""), step("b", "")); got != "ran a\nran b\n" {
		t.Errorf("another command after an upgrade: %q", got)
	}
	if got := failedStarts(t, old, once, once); got != "ran a\n" {
		t.Errorf("the same command after an upgrade: %q", got)
	}
}

// A folder kept by a delete still holds the markers of the deleted start.
func TestAStartInAKeptFolderRunsItsOwnPrelude(t *testing.T) {
	halted, once := [2]string{"halted"}, [2]string{"once", "once = true\n"}
	// 1.cmd is lost as an earlier version never wrote it, 2.rc as in a crash.
	t.Run("another command", func(t *testing.T) {
		startTwiceInOneFolder(t, [][2]string{{"old"}}, "1.cmd", [][2]string{{"new"}}, false, "ran old\nran new\n")
	})
	// Running the halted step again leaves the once step alone, whose number it has.
	t.Run("changed places", func(t *testing.T) {
		startTwiceInOneFolder(t, [][2]string{once, halted}, "2.rc", [][2]string{halted, once}, true, "ran once\nran halted\nran halted\n")
	})
}

// startTwiceInOneFolder starts a route, loses a marker, deletes the route but
// not its folder, and starts it again. A step is an argument and more settings.
func startTwiceInOneFolder(t *testing.T, first [][2]string, lost string, second [][2]string, rerun bool, want string) {
	t.Helper()
	h := newHarness(t)
	c := routeClient(t, h)
	herdrtest.ServeWorld(h.fx).SetRun(true)
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	count, tool := filepath.Join(h.dir, "count"), filepath.Join(h.dir, "record")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"ran $1\" >> '"+count+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := upRequest(repo)
	req.DryRun, req.NoAdjutant, req.AdjutantCommand, req.OrchestratorCommand = false, true, "", ""
	req.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	up := func(steps [][2]string, want string) string {
		t.Helper()
		text := "[launch]\ncommand = [\"codex\"]\n"
		for _, s := range steps {
			text += "[[launch.prelude]]\nargv = [\"" + tool + "\", \"" + s[0] + "\"]\n" + s[1]
		}
		req.ConfigPath = writeLaunchConfig(t, h.dir, text)
		if _, err := c.Route.Up(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		start := waitStart(t, c, req.Route, repo)
		if start.GetState() != want {
			t.Fatalf("%s: %s", start.GetState(), start.GetReason())
		}
		return filepath.Join(start.GetFolder(), ".steps", route.StepsOperation)
	}
	if err := os.Remove(filepath.Join(up(first, "done"), lost)); err != nil {
		t.Fatal(err)
	}
	res, err := c.Route.Delete(t.Context(), &daemonv1.RouteServiceDeleteRequest{Route: req.Route, Repo: repo, Force: true, KeepFolder: true, KeepWorktrees: true})
	if err != nil || res.GetResult().GetState() != "done" {
		t.Fatalf("%+v %v", res, err)
	}
	if rerun {
		up(second, "stopped")
		req.Continue, req.Verdicts = true, []*daemonv1.StepVerdict{{Step: 1, Verdict: "rerun"}}
	}
	up(second, "done")
	got, err := os.ReadFile(count)
	if err != nil || string(got) != want {
		t.Fatalf("%q %v", got, err)
	}
}

// A person can only confirm a pair whose checksum the route shows.
func TestACoreRouteShowsThePairToConfirm(t *testing.T) {
	h, w := newCoreHarness(t)
	c := routeClient(t, h)
	w.OpenApp()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		req := coreUp(repo)
		req.PairManual, req.Continue = true, i > 0
		if _, err := c.Route.Up(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		start := waitHalt(t, c, repo)
		if !strings.Contains(start.GetReason(), "confirm the execution identities") {
			continue
		}
		sum, _, err := route.CorePairState(latestStart(t, h, repo))
		if err != nil || sum == "" || start.GetPair().GetChecksum() != sum || start.GetInbox() == "" {
			t.Fatalf("inbox %q, pair %+v, on disk %q %v", start.GetInbox(), start.GetPair(), sum, err)
		}
		return
	}
	t.Fatal("the start never asked for a confirmation")
}

// A shell keeps the environment it was opened with, so a command that has another
// one now must not run there, nor count as run there.
func TestAPaneOfOtherSettingsIsNotUsed(t *testing.T) {
	target := func(value string) func(string) (string, string) {
		return func(tool string) (string, string) {
			script := "#!/bin/sh\necho \"${REVIEW_TARGET-unset}\" >> '" + filepath.Join(filepath.Dir(tool), "count") + "'\n"
			if err := os.WriteFile(tool, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			env := ""
			if value != "" {
				env = "env = { REVIEW_TARGET = \"" + value + "\" }\n"
			}
			return env + "[[launch.prelude]]\nargv = [\"" + tool + "\"]\nonce = true\n", ""
		}
	}
	for _, second := range []string{"second", ""} {
		for _, legacy := range []bool{false, true} {
			var pane string
			refused := 0
			between := func(world *herdrtest.World, start *daemonv1.RouteStart) {
				if strings.Contains(start.GetReason(), "herdr pane close "+pane) && pane != "" {
					refused++
					world.Destroy(pane)
				}
				pane = world.PaneByLabel("orchestrator")
				records, err := filepath.Glob(filepath.Join(start.GetFolder(), ".steps", "pane-*"))
				if err != nil || len(records) == 0 {
					t.Fatal(records, err)
				}
				for _, record := range records {
					// An interrupted upgrade leaves some of the records, of any label.
					if legacy && refused == 0 {
						other := filepath.Join(filepath.Dir(record), "pane-label-adjutant")
						if err := os.WriteFile(other, nil, 0o600); err != nil {
							t.Fatal(err)
						}
						if err := os.Remove(record); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			want := "first\n" + map[string]string{"second": "second\n", "": "unset\n"}[second]
			got := failedStarts(t, between, target("first"), target("first"), target(second), target(second), target(second))
			if got != want || refused != 1 {
				t.Errorf("%q, legacy %v: %q after %d refusals", second, legacy, got, refused)
			}
		}
	}
}

// A shell that a failed start left without its label says nothing about the
// start that finds it. The folder's name is no pattern either.
func TestAnUnlabeledPaneIsNotTakenForAnother(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	world := herdrtest.ServeWorld(h.fx)
	world.SetRun(true)
	h.fx.Fail("agent.start", "internal")
	count, tool := filepath.Join(h.dir, "count"), filepath.Join(h.dir, "record")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho \"$REVIEW_TARGET\" >> '"+count+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	up := func(name, target string) string {
		repo := filepath.Join(h.ph, name)
		if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
			t.Fatal(err)
		}
		req := upRequest(repo)
		req.DryRun, req.NoAdjutant, req.AdjutantCommand, req.OrchestratorCommand = false, true, "", ""
		req.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
		req.ConfigPath = writeLaunchConfig(t, h.dir, "[launch]\ncommand = [\"codex\"]\nenv = { REVIEW_TARGET = \""+target+"\" }\n[[launch.prelude]]\nargv = [\""+tool+"\"]\nonce = true\n")
		if _, err := c.Route.Up(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		return waitStart(t, c, req.Route, repo).GetFolder()
	}
	ran := func() string {
		got, _ := os.ReadFile(count)
		return string(got)
	}
	h.fx.Fail("pane.rename", "internal")
	first := up("proj[1", "first")
	h.fx.Fail("pane.rename", "")
	h.fx.Fail("tab.create", "internal")
	up("proj[1", "second")
	h.fx.Fail("tab.create", "")
	if got := ran(); got != "" {
		t.Fatalf("no pane was ready: %q", got)
	}
	up("proj[1", "second")
	if got := ran(); got != "second\n" {
		t.Errorf("%q", got)
	}
	before, err := os.ReadDir(filepath.Join(first, ".steps"))
	if err != nil {
		t.Fatal(err)
	}
	up("proj[[]1", "third")
	after, err := os.ReadDir(filepath.Join(first, ".steps"))
	if err != nil || len(after) != len(before) {
		t.Errorf("another checkout's start changed the records: %d, then %d (%v)", len(before), len(after), err)
	}
}
