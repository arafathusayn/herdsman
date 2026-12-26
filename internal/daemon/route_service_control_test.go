package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/wtree"
	"github.com/arafathusayn/herdsman/sdk/client"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func latestStart(t *testing.T, h *harness, repo string) *ops.Operation {
	t.Helper()
	starts, err := (&routeService{d: h.d}).starts(route.UpKey(repo, "harbor"))
	if err != nil || len(starts) == 0 {
		t.Fatalf("starts: %v %v", starts, err)
	}
	return starts[len(starts)-1]
}

// A second caller of a verb that is mid-step gets its progress, not a second run.
func TestABusyVerbReportsItsProgress(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	h.stop()
	entered, release := make(chan struct{}), make(chan struct{})
	h.cfg.RouteTeardown = func(context.Context, string, string) error {
		close(entered)
		<-release
		return nil
	}
	h.start()
	c = routeClient(t, h)
	ctx := context.Background()
	id := &corev1.RouteId{Value: "harbor"}
	first := make(chan error, 1)
	go func() {
		_, err := c.Route.Pause(ctx, &daemonv1.RouteServicePauseRequest{Route: id, Repo: repo, Teardown: true})
		first <- err
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the teardown step never ran")
	}
	again, err := c.Route.Pause(ctx, &daemonv1.RouteServicePauseRequest{Route: id, Repo: repo, Teardown: true})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if again.GetResult().GetState() != string(ops.OpRunning) {
		t.Fatalf("%+v", again.GetResult())
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// A verb decides from the route's state, so a second verb must not change that
// state before the first is journaled.
func TestOverlappingVerbsAreJournaledInOrder(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	start := latestStart(t, h, repo)
	s := &routeService{d: h.d}
	ctx := context.Background()
	id := &corev1.RouteId{Value: "harbor"}
	req := &daemonv1.RouteServiceDeleteRequest{Route: id, Repo: repo, KeepWorktrees: true}

	// The delete asks herdr which agents run, after it read the state.
	entered, answer := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.srv.Handle("agent.get", func(map[string]any) (any, string) {
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-answer
		}
		return nil, "agent_not_found"
	})
	deleted := make(chan error, 1)
	go func() { _, err := s.Delete(ctx, req); deleted <- err }()
	select {
	case <-entered:
	case err := <-deleted:
		t.Fatalf("the delete never asked about its agents: %v", err)
	}
	paused := make(chan error, 1)
	go func() {
		_, err := s.Pause(ctx, &daemonv1.RouteServicePauseRequest{Route: id, Repo: repo})
		paused <- err
	}()
	select {
	case <-paused:
		paused <- nil
	case <-time.After(500 * time.Millisecond):
	}
	close(answer)
	<-deleted
	<-paused

	verbs, err := s.controlOps(repo, "harbor", start.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, op := range verbs {
		if generationOf(op) != i+1 {
			t.Fatalf("verb %d of %d (%s) has number %d", i+1, len(verbs), op.Kind, generationOf(op))
		}
	}
	if len(verbs) == 0 || verbs[0].Kind != route.KindOf(route.VerbDelete) {
		t.Fatalf("the first verb was not journaled first: %+v", verbs)
	}
}

// reaches waits until the call is there, or until it ends before that. A slow
// machine only makes it wait longer.
func reaches(t *testing.T, called chan error, there <-chan struct{}) (ended bool, err error) {
	t.Helper()
	select {
	case err := <-called:
		return true, err
	case <-there:
	case <-time.After(testWait):
		// Not fatal: what the test holds must be let go first.
		t.Error("the call neither ended nor got to where it waits")
	}
	return false, nil
}

// holdExports makes each export of the harness wait, once it holds the
// account, for a value on release. awaiting has a value once a call has found
// the journal held by that export and waits for its end.
func holdExports(h *harness) (entered, release, awaiting chan struct{}) {
	h.stop()
	entered, release, awaiting = make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	h.cfg.OpsFault = func(p string) {
		switch p {
		case "export:barrier":
			select {
			case <-awaiting: // of a call that waited for the export before
			default:
			}
			entered <- struct{}{}
			<-release
		case "export:await":
			select {
			case awaiting <- struct{}{}:
			default:
			}
		}
	}
	h.start()
	return entered, release, awaiting
}

// upCall is a start of the route harbor in a new repository, with no adjutant.
func upCall(t *testing.T, c *client.Client, repo string) func() error {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() error {
		q := upRequest(repo)
		q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
		q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
		_, err := c.Route.Up(context.Background(), q)
		return err
	}
}

const unknownProfileConfig = "[schema]\nversion = \"1.0.0\"\n[policy]\nprofile = \"open\"\n"

// A start reads the repository's policy for the last time just before the
// journal, so one that changes right after that is accepted. The policy that
// holds by then still keeps its agent from starting.
func TestAStartAcceptedUnderAnEarlierPolicyLaunchesNoAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		config, state, reason string
		starts                int
	}{
		"unchanged":  {"", "done", "", 1},
		"restricted": {restrictedConfig, "failed", "no sandbox", 0},
		"unknown":    {unknownProfileConfig, "failed", "its policy is unknown", 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.stop()
			repo := filepath.Join(h.ph, "proj")
			h.cfg.OpsFault = func(p string) {
				if p == "submit" && tc.config != "" {
					if err := os.WriteFile(filepath.Join(repo, "herdsman.config.toml"), []byte(tc.config), 0o644); err != nil {
						t.Error(err)
					}
				}
			}
			h.start()
			c, world := routeClient(t, h), herdrtest.ServeWorld(h.fx)
			if err := upCall(t, c, repo)(); err != nil {
				t.Fatalf("a start whose policy changed after the journal: %v", err)
			}
			eventually(t, func() bool { return latestStart(t, h, repo).State != ops.OpRunning })
			res, err := c.Route.Get(context.Background(), &daemonv1.RouteServiceGetRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo})
			if err != nil {
				t.Fatal(err)
			}
			if start := res.GetStart(); start.GetState() != tc.state || !strings.Contains(start.GetReason(), tc.reason) {
				t.Errorf("state %s: %s", start.GetState(), start.GetReason())
			}
			if n := world.Starts(policyAgent); n != tc.starts {
				t.Errorf("the agent was started %d times, want %d", n, tc.starts)
			}
		})
	}
}

// A start and a verb wait for an export instead of failing under it.
func TestRouteCallsWaitForAnExport(t *testing.T) {
	h := newHarness(t)
	entered, release, awaiting := holdExports(h)
	c := routeClient(t, h)
	sdk := dialOps(t, h.ph)
	underExport := func(name string, during func(), call func() error) error {
		t.Helper()
		dest := filepath.Join(t.TempDir(), "export")
		exported, called := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := sdk.Export(context.Background(), &daemonv1.ExportRequest{Dest: dest})
			exported <- err
		}()
		<-entered
		go func() { called <- call() }()
		if ended, err := reaches(t, called, awaiting); ended {
			t.Errorf("%s did not wait for the export: %v", name, err)
			called <- nil
		}
		if during != nil {
			during()
		}
		release <- struct{}{}
		if err := <-exported; err != nil {
			t.Fatal(err)
		}
		return <-called
	}
	herdrtest.ServeWorld(h.fx)
	repo := filepath.Join(h.ph, "proj")
	if err := underExport("up", nil, upCall(t, c, repo)); err != nil || t.Failed() {
		t.Fatalf("up after the export: %v", err)
	}
	eventually(t, func() bool { return latestStart(t, h, repo).State == ops.OpDone })
	if err := underExport("pause", nil, func() error {
		_, err := c.Route.Pause(context.Background(), &daemonv1.RouteServicePauseRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo})
		return err
	}); err != nil {
		t.Fatalf("pause after the export: %v", err)
	}
	// What a call checked before the wait is checked again after it.
	changed := filepath.Join(h.ph, "changed")
	err := underExport("up", func() {
		writeRepoConfig(t, changed, unknownProfileConfig)
	}, upCall(t, c, changed))
	if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "open") {
		t.Fatalf("a start under a policy that changed meanwhile: %v", err)
	}
	// A verb holds the daemon open, but not for an export that goes on.
	last := filepath.Join(t.TempDir(), "export")
	go func() { _, _ = sdk.Export(context.Background(), &daemonv1.ExportRequest{Dest: last}) }()
	<-entered
	called := make(chan error, 1)
	go func() {
		_, err := c.Route.Resume(context.Background(), &daemonv1.RouteServiceResumeRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo})
		called <- err
	}()
	if ended, err := reaches(t, called, awaiting); ended {
		t.Errorf("resume did not wait for the export: %v", err)
	} else {
		go h.d.Stop("test")
		select {
		case err := <-called:
			if err == nil {
				t.Error("resume succeeded in a daemon that stops")
			}
		case <-time.After(20 * time.Second):
			t.Error("resume waits on in a daemon that stops")
		}
	}
	release <- struct{}{}
	<-h.d.Done()
}

// Another operation on the route's lock refuses the verb and journals nothing.
func TestALockedRouteRefusesAVerb(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	ctx := context.Background()
	plan, err := route.PlanControl(ctx, route.ControlRequest{Verb: route.VerbPause, Start: latestStart(t, h, repo), Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	plan.Spec.Key, plan.Spec.Kind = "another-operation", "route.other"
	if _, err := h.d.ops.Submit(ctx, plan.Spec); err != nil {
		t.Fatal(err)
	}
	_, err = c.Route.Pause(ctx, &daemonv1.RouteServicePauseRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo})
	if codeOf(err) != rpc.FailedPrecondition {
		t.Fatalf("got %v", err)
	}
}

// An unfinished resume can restart agents, so finishing it needs a real caller.
func TestAnUnfinishedResumeNeedsAVerifiedCaller(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	ctx := context.Background()
	id := &corev1.RouteId{Value: "harbor"}
	if _, err := c.Route.Pause(ctx, &daemonv1.RouteServicePauseRequest{Route: id, Repo: repo}); err != nil {
		t.Fatal(err)
	}
	plan, err := route.PlanControl(ctx, route.ControlRequest{Verb: route.VerbResume, From: route.ControlPaused, Start: latestStart(t, h, repo), Generation: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.d.ops.Submit(ctx, plan.Spec); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Route.Resume(ctx, &daemonv1.RouteServiceResumeRequest{Route: id, Repo: repo, Caller: &daemonv1.UpCaller{Pid: 1}}); err == nil {
		t.Fatal("a caller that is not the peer finished the resume")
	}
	res, err := c.Route.Resume(ctx, &daemonv1.RouteServiceResumeRequest{Route: id, Repo: repo, Caller: &daemonv1.UpCaller{Pid: int64(os.Getpid())}})
	if err != nil || res.GetResult().GetState() != string(ops.OpDone) || res.GetResult().GetControl() != route.ControlRunning {
		t.Fatalf("%v %v", res, err)
	}
}

// The recovery pass of a daemon that has just started can take the operation of
// a new verb before its own call does. The call waits for it all the same.
func TestAVerbThatRecoveryTookFirstIsWaitedFor(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	var armed, held atomic.Bool
	var recovery sync.WaitGroup
	taken := make(chan struct{}, 1)
	h.cfg.OpsFault = func(point string) {
		switch {
		case point == "submit" && armed.CompareAndSwap(true, false):
			list, err := h.d.ops.List()
			if err != nil {
				t.Error(err)
				return
			}
			at := slices.IndexFunc(list, func(op *ops.Operation) bool { return op.State == ops.OpRunning })
			if at < 0 {
				t.Error("no operation runs")
				return
			}
			held.Store(true)
			recovery.Go(func() {
				if _, err := h.d.ops.Drive(context.Background(), list[at].ID); err != nil {
					t.Error(err)
				}
			})
			<-taken
		case strings.HasSuffix(point, ":intended") && held.CompareAndSwap(true, false):
			taken <- struct{}{}
			time.Sleep(300 * time.Millisecond) // The call comes to the operation in this time.
		}
	}
	c = withRecovery(t, h)
	ctx := context.Background()
	id := &corev1.RouteId{Value: "harbor"}
	for _, verb := range []struct {
		want string
		run  func() (*daemonv1.RouteControl, error)
	}{
		{"paused", func() (*daemonv1.RouteControl, error) {
			res, err := c.Route.Pause(ctx, &daemonv1.RouteServicePauseRequest{Route: id, Repo: repo})
			return res.GetResult(), err
		}},
		{"running", func() (*daemonv1.RouteControl, error) {
			res, err := c.Route.Resume(ctx, &daemonv1.RouteServiceResumeRequest{Route: id, Repo: repo, Caller: &daemonv1.UpCaller{Pid: int64(os.Getpid())}})
			return res.GetResult(), err
		}},
		{"stopped", func() (*daemonv1.RouteControl, error) {
			res, err := c.Route.Stop(ctx, &daemonv1.RouteServiceStopRequest{Route: id, Repo: repo, GraceSeconds: 1})
			return res.GetResult(), err
		}},
		{"deleted", func() (*daemonv1.RouteControl, error) {
			res, err := c.Route.Delete(ctx, &daemonv1.RouteServiceDeleteRequest{Route: id, Repo: repo, Force: true})
			return res.GetResult(), err
		}},
	} {
		armed.Store(true)
		res, err := verb.run()
		if err != nil || res.GetState() != string(ops.OpDone) || res.GetControl() != verb.want {
			t.Errorf("%s: %v %v", verb.want, res, err)
		}
		recovery.Wait()
		if armed.Load() {
			t.Errorf("%s: nothing was submitted", verb.want)
		}
	}
}

func TestDriveControlOfAnUnknownOperation(t *testing.T) {
	h := newHarness(t)
	_, err := (&routeService{d: h.d}).driveControl(context.Background(), controlCall{verb: route.VerbPause}, &ops.Operation{ID: "absent"})
	if codeOf(err) != rpc.Internal {
		t.Fatalf("got %v", err)
	}
}

// A task recorded on the route is stopped, and another route's is not. The
// worktree layer does not record a task's route yet, so the test writes it.
func TestRouteTeardownStopsTheRoutesTasks(t *testing.T) {
	folder := filepath.Join(t.TempDir(), ".herdsman", "harbor-2026-11-09")
	s, repo, worktree, common := verbRepo(t)
	ctx := context.Background()
	state, err := wtree.OpenState(common)
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.DB().ExecContext(ctx, `INSERT INTO tasks (task, route, created_at) VALUES (?, ?, 1)`, "task", folder)
	state.Close()
	if err != nil {
		t.Fatal(err)
	}
	w := setupLedger(t)
	useLedger(t, w.service)
	w.pids = []ledger.Process{{Pid: 5, Group: 5, Parent: 1, Start: ledgerStart, Command: "server"}}
	if _, err := s.ResourceAdd(ctx, WorktreeResourceAddRequest{Dir: worktree, Execution: "zz", Kind: ledger.KindProcess, ID: "5"}); err != nil {
		t.Fatal(err)
	}
	if err := teardownRoute(s)(ctx, repo, folder+"-another"); err != nil || len(w.calls) != 0 {
		t.Fatalf("another route's teardown: %v, %v", err, w.calls)
	}
	if err := teardownRoute(s)(ctx, repo, folder); err != nil {
		t.Fatal(err)
	}
	if len(w.calls) == 0 {
		t.Fatal("the route's task was not stopped")
	}
}

// A shutdown waits for a verb that is under way, so that its end is journaled.
func TestShutdownWaitsForARunningVerb(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.srv.Handle("agent.prompt", func(p map[string]any) (any, string) {
		if p["wait"] != nil {
			once.Do(func() { close(entered) })
			<-release
		}
		return map[string]any{"type": "agent_prompted"}, ""
	})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		// The connection may end before the answer; the journal has the result.
		_, _ = c.Route.Stop(context.Background(), &daemonv1.RouteServiceStopRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo, GraceSeconds: 20})
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("no agent was asked for its last report")
	}
	go h.d.Stop("test")
	select {
	case <-h.d.Done():
		t.Error("the daemon stopped while a verb was running")
	case <-time.After(4 * time.Second): // beyond the drain of the connections
	}
	close(release)
	select {
	case <-h.d.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon did not stop")
	}
	<-stopped
	h.restart()
	list, err := h.d.ops.List()
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(list, func(op *ops.Operation) bool { return op.Kind == route.KindOf(route.VerbStop) }); i < 0 || list[i].State != ops.OpDone {
		t.Errorf("the stop is not journaled as done: %+v", list)
	}
}
