package daemon

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/route"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// replaceFile writes a whole file by rename, so a concurrent read sees the old
// or the new text and never half of it.
func replaceFile(path, body string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-")
	if err != nil {
		return err
	}
	name := f.Name()
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// A start that was planned before the repository became restricted is refused
// at the submit, not started under the policy of the first read.
func TestUpRefusesWhenThePolicyTightensBeforeTheSubmit(t *testing.T) {
	h := newHarness(t)
	h.stop()
	var armed atomic.Bool
	var once sync.Once
	var mu sync.Mutex
	edits := 0
	var editErr error
	repo := filepath.Join(h.ph, "proj")
	path := filepath.Join(repo, "herdsman.config.toml")
	h.cfg.OpsFault = func(p string) {
		if p != "up:submit" || !armed.Load() {
			return
		}
		once.Do(func() {
			err := replaceFile(path, restrictedConfig)
			mu.Lock()
			edits++
			editErr = err
			mu.Unlock()
		})
	}
	h.start()
	c := routeClient(t, h)
	world := herdrtest.ServeWorld(h.fx)
	h.fx.Fail("agent.start", "agent_start_failed")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q := upRequest(repo)
	q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	if _, err := c.Route.Up(ctx, q); err != nil {
		t.Fatal(err)
	}
	get := &daemonv1.RouteServiceGetRequest{Route: q.GetRoute(), Repo: repo}
	state := "running"
	for i := 0; i < 500 && state == "running"; i++ {
		time.Sleep(10 * time.Millisecond)
		res, err := c.Route.Get(ctx, get)
		if err != nil {
			t.Fatal(err)
		}
		state = res.GetStart().GetState()
	}
	if state == "running" || state == "done" {
		t.Fatalf("the start is %s", state)
	}
	h.fx.Fail("agent.start", "")
	armed.Store(true)
	q.Continue = true
	_, err := c.Route.Up(ctx, q)
	if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "no sandbox") {
		t.Fatalf("a start under a policy that tightened meanwhile: %v", err)
	}
	mu.Lock()
	got, edit := edits, editErr
	mu.Unlock()
	if edit != nil {
		t.Fatal(edit)
	}
	if got != 1 {
		t.Fatalf("the configuration edit ran %d times, want 1", got)
	}
	if n := world.Starts(policyAgent); n != 0 {
		t.Fatalf("the agent was started %d times", n)
	}
}

// An edit that leaves the request the same does not stop a start.
func TestUpStartsAfterAHarmlessConfigEdit(t *testing.T) {
	h := newHarness(t)
	h.stop()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	const config = "[schema]\nversion = \"1.0.0\"\n[policy]\nprofile = \"trusted-local\"\n"
	path := filepath.Join(repo, "herdsman.config.toml")
	if err := replaceFile(path, config); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var mu sync.Mutex
	edits := 0
	var editErr error
	h.cfg.OpsFault = func(p string) {
		if p != "up:submit" {
			return
		}
		once.Do(func() {
			err := replaceFile(path, "# a harmless edit\n"+config)
			mu.Lock()
			edits++
			editErr = err
			mu.Unlock()
		})
	}
	h.start()
	c := routeClient(t, h)
	world := herdrtest.ServeWorld(h.fx)
	ctx := context.Background()
	q := upRequest(repo)
	q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	if _, err := c.Route.Up(ctx, q); err != nil {
		t.Fatalf("a start after a harmless edit: %v", err)
	}
	for i := 0; i < 500 && latestStart(t, h, repo).State == "running"; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if start := latestStart(t, h, repo); start.State != "done" {
		t.Fatalf("the start is %s: %s", start.State, start.Reason)
	}
	mu.Lock()
	got, edit := edits, editErr
	mu.Unlock()
	if edit != nil {
		t.Fatal(edit)
	}
	if got != 1 {
		t.Fatalf("the harmless edit ran %d times, want 1", got)
	}
	if n := world.Starts(policyAgent); n != 1 {
		t.Fatalf("the agent was started %d times, want 1", n)
	}
}

// A configuration that changes on every read is refused after three tries.
func TestUpRefusesWhenThePolicyChangesOnEveryRead(t *testing.T) {
	h := newHarness(t)
	h.stop()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "herdsman.config.toml")
	body := func(n int) string {
		return "[schema]\nversion = \"1.0.0\"\n[policy]\nprofile = \"trusted-local\"\ndeny = [\"x" + strconv.Itoa(n) + "\"]\n"
	}
	if err := replaceFile(path, body(0)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	attempts := 0
	var editErr error
	h.cfg.OpsFault = func(p string) {
		if p != "up:submit" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if err := replaceFile(path, body(attempts)); err != nil && editErr == nil {
			editErr = err
		}
	}
	h.start()
	c := routeClient(t, h)
	herdrtest.ServeWorld(h.fx)
	ctx := context.Background()
	q := upRequest(repo)
	q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	_, err := c.Route.Up(ctx, q)
	if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "up again") {
		t.Fatalf("a start whose configuration kept changing: %v", err)
	}
	mu.Lock()
	got, edit := attempts, editErr
	mu.Unlock()
	if edit != nil {
		t.Fatal(edit)
	}
	if got != 3 {
		t.Fatalf("up made %d attempts, want 3", got)
	}
	list, err := c.Route.List(ctx, &daemonv1.RouteServiceListRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.GetStarts()) != 0 {
		t.Fatalf("a start was journaled: %+v", list.GetStarts())
	}
	if caller, ok := h.d.callers.Get(route.UpKey(repo, "harbor")); ok {
		t.Fatalf("a refused start left its caller: %+v", caller)
	}
}

// A date that rolls over between the reads does not refuse a start.
func TestUpStartsWhenTheDateRollsOver(t *testing.T) {
	h := newHarness(t)
	h.stop()
	var mu sync.Mutex
	today := newClock()
	h.cfg.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now := today.Now()
		today.Add(24 * time.Hour)
		return now
	}
	h.start()
	c := routeClient(t, h)
	herdrtest.ServeWorld(h.fx)
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	q := upRequest(repo)
	q.Date = ""
	q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	if _, err := c.Route.Up(ctx, q); err != nil {
		t.Fatalf("a start under a date that rolled over: %v", err)
	}
	for i := 0; i < 500 && latestStart(t, h, repo).State == "running"; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if start := latestStart(t, h, repo); start.State != "done" {
		t.Fatalf("the start is %s: %s", start.State, start.Reason)
	}
}

// Rewriting a launch environment in another order is the same request.
func TestUpStartsWhenTheLaunchEnvironmentIsRewrittenInAnotherOrder(t *testing.T) {
	h := newHarness(t)
	h.stop()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.dir, "route.toml")
	body := func(env string) string {
		return "[launch]\ncommand = [\"codex\"]\nenv = { " + env + " }\n"
	}
	first := `A = "1", B = "2", C = "3"`
	second := `C = "3", B = "2", A = "1"`
	if err := replaceFile(path, body(first)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	edits := 0
	var editErr error
	h.cfg.OpsFault = func(p string) {
		if p != "up:submit" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		edits++
		env := body(second)
		if edits%2 == 0 {
			env = body(first)
		}
		if err := replaceFile(path, env); err != nil && editErr == nil {
			editErr = err
		}
	}
	h.start()
	c := routeClient(t, h)
	herdrtest.ServeWorld(h.fx)
	ctx := context.Background()
	q := upRequest(repo)
	q.OrchestratorCommand = ""
	q.ConfigPath = path
	q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	if _, err := c.Route.Up(ctx, q); err != nil {
		t.Fatalf("a start with the environment written in another order: %v", err)
	}
	for i := 0; i < 500 && latestStart(t, h, repo).State == "running"; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if start := latestStart(t, h, repo); start.State != "done" {
		t.Fatalf("the start is %s: %s", start.State, start.Reason)
	}
	mu.Lock()
	got, edit := edits, editErr
	mu.Unlock()
	if edit != nil {
		t.Fatal(edit)
	}
	if got != 1 {
		t.Fatalf("the environment edit ran %d times, want 1", got)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), second) {
		t.Fatalf("the launch environment was not rewritten in another order: %s", b)
	}
}

// A dry run also reads the policy again before it answers.
func TestUpDryRunUsesAStricterPolicyThatArrivesDuringChecks(t *testing.T) {
	h := newHarness(t)
	h.stop()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "herdsman.config.toml")
	var once sync.Once
	var mu sync.Mutex
	edits := 0
	var editErr error
	h.cfg.OpsFault = func(p string) {
		if p != "up:planned" {
			return
		}
		once.Do(func() {
			err := replaceFile(path, restrictedConfig)
			mu.Lock()
			edits++
			editErr = err
			mu.Unlock()
		})
	}
	h.start()
	c := routeClient(t, h)
	ctx := context.Background()
	q := upRequest(repo)
	q.NoAdjutant, q.AdjutantCommand = true, ""
	res, err := c.Route.Up(ctx, q)
	if err != nil {
		t.Fatalf("dry run after a stricter policy arrived: %v", err)
	}
	if !strings.Contains(res.GetStart().GetPlan(), "profile: restricted") {
		t.Fatalf("the dry run kept the old policy:\n%s", res.GetStart().GetPlan())
	}
	mu.Lock()
	got, edit := edits, editErr
	mu.Unlock()
	if edit != nil {
		t.Fatal(edit)
	}
	if got != 1 {
		t.Fatalf("the configuration edit ran %d times, want 1", got)
	}
}

// A JSON snapshot of route.UpRequest must not silently drop a field.
func TestUpRequestHasNoFieldJSONWouldDrop(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(ft reflect.Type, path string)
	walk = func(ft reflect.Type, path string) {
		switch ft.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(ft.Elem(), path)
		case reflect.Map:
			walk(ft.Key(), path+"[key]")
			walk(ft.Elem(), path+"[value]")
		case reflect.Struct:
			if seen[ft] {
				return
			}
			seen[ft] = true
			for i := 0; i < ft.NumField(); i++ {
				field := ft.Field(i)
				fieldPath := path + "." + field.Name
				if !field.IsExported() {
					t.Errorf("%s is unexported and JSON would drop it", fieldPath)
				}
				if field.Tag.Get("json") == "-" {
					t.Errorf("%s is tagged json:\"-\" and JSON would drop it", fieldPath)
				}
				walk(field.Type, fieldPath)
			}
		}
	}
	walk(reflect.TypeOf(route.UpRequest{}), "UpRequest")
}
