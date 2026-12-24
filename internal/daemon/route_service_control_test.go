package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/wtree"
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

// A start and a verb wait for an export instead of failing under it.
func TestRouteCallsWaitForAnExport(t *testing.T) {
	h := newHarness(t)
	h.stop()
	entered, release := make(chan struct{}), make(chan struct{})
	awaiting := make(chan struct{}, 1)
	h.cfg.OpsFault = func(p string) {
		switch p {
		case "export:barrier":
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
	c := routeClient(t, h)
	sdk := dialOps(t, h.ph)
	drainAwaiting := func() {
		for {
			select {
			case <-awaiting:
			default:
				return
			}
		}
	}
	underExport := func(name string, during func(), call func() error) error {
		t.Helper()
		dest := filepath.Join(t.TempDir(), "export")
		exported, called := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := sdk.Export(context.Background(), &daemonv1.ExportRequest{Dest: dest})
			exported <- err
		}()
		<-entered
		drainAwaiting()
		go func() { called <- call() }()
		var callErr error
		finished := false
		select {
		case callErr = <-called:
			finished = true
			t.Errorf("%s did not wait for the export: %v", name, callErr)
		case <-awaiting:
		case <-time.After(30 * time.Second):
			t.Errorf("%s did not reach the wait for the export", name)
		}
		if during != nil {
			during()
		}
		release <- struct{}{}
		if err := <-exported; err != nil {
			t.Fatal(err)
		}
		if !finished {
			select {
			case callErr = <-called:
			case <-time.After(30 * time.Second):
				t.Fatalf("%s did not return after the export ended", name)
			}
		}
		return callErr
	}
	herdrtest.ServeWorld(h.fx)
	up := func(repo string) func() error {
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
	repo := filepath.Join(h.ph, "proj")
	if err := underExport("up", nil, up(repo)); err != nil || t.Failed() {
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
		body := "[schema]\nversion = \"1.0.0\"\n[policy]\nprofile = \"open\"\n"
		if err := os.WriteFile(filepath.Join(changed, "herdsman.config.toml"), []byte(body), 0o644); err != nil {
			t.Error(err)
		}
	}, up(changed))
	if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "open") {
		t.Fatalf("a start under a policy that changed meanwhile: %v", err)
	}
	// A verb holds the daemon open, but not for an export that goes on.
	last := filepath.Join(t.TempDir(), "export")
	go func() { _, _ = sdk.Export(context.Background(), &daemonv1.ExportRequest{Dest: last}) }()
	<-entered
	drainAwaiting()
	called := make(chan error, 1)
	go func() {
		_, err := c.Route.Resume(context.Background(), &daemonv1.RouteServiceResumeRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo})
		called <- err
	}()
	select {
	case err := <-called:
		t.Errorf("resume did not wait for the export: %v", err)
		release <- struct{}{}
		return
	case <-awaiting:
		go h.d.Stop("test")
		select {
		case err := <-called:
			if err == nil {
				t.Error("resume succeeded in a daemon that stops")
			}
		case <-time.After(20 * time.Second):
			t.Error("resume waits on in a daemon that stops")
		}
	case <-time.After(30 * time.Second):
		t.Errorf("resume did not reach the wait for the export")
		release <- struct{}{}
		go h.d.Stop("test")
		<-h.d.Done()
		return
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
