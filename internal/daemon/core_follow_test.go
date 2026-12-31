package daemon

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
	"github.com/arafathusayn/herdsman/sdk/config"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// newFollowHarness is a daemon that follows its cores, as a real one does.
func newFollowHarness(t *testing.T) (*harness, *coretest.World) {
	t.Helper()
	h, w := newCoreHarnessWith(t, func(cfg *Config) { cfg.Core.NoReconcile = false })
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	return h, w
}

func seen(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not seen: %s", what)
		}
	}
}

// `runtime doctor`, `task runtime default` and `up` ask the doctor before anything
// runs on the core. The daemon must still hear when an agent there ends.
func TestAnEndIsNoticedAfterADoctorLookedFirst(t *testing.T) {
	for name, route := range map[string]*corev1.RouteId{"the core": nil, "a route": {Value: "harbor"}} {
		t.Run(name, func(t *testing.T) {
			h, w := newFollowHarness(t)
			_, repo := shareRepo(t, "")
			for range 2 {
				doc, err := (&runtimeService{d: h.d}).Doctor(t.Context(), &daemonv1.RuntimeServiceDoctorRequest{Repo: repo, Route: route})
				if err != nil || doc.GetSelection().GetBackend() != runtime.BackendCore {
					t.Fatalf("%v %v", doc, err)
				}
			}
			c := h.d.coreRT()
			if c.followed(w.Core.Socket) != nil || w.Core.Subscribers() != 0 {
				t.Error("the doctor made the daemon follow a core")
			}
			if _, err := h.d.worktrees.New(t.Context(), WorktreeNewRequest{Dir: repo, Task: "one", Base: "main", NoSetup: true, Agent: "claude"}); err != nil {
				t.Fatal(err)
			}
			endIsNoticed(t, h, w)
		})
	}
}

// endIsNoticed ends the terminal of the only agent, and waits for its record.
func endIsNoticed(t *testing.T, h *harness, w *coretest.World) {
	t.Helper()
	records := h.d.coreRT().records
	rows, err := records.List(t.Context(), "", "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	endTerminalOf(t, w, rows[0])
	seen(t, "the end of the agent", func() bool {
		rows, err = records.List(t.Context(), "", "")
		return err == nil && rows[0].Desired == runtime.DesiredStopped
	})
}

func endTerminalOf(t *testing.T, w *coretest.World, e runtime.Execution) {
	t.Helper()
	conn, err := hc.Dial(t.Context(), w.Core.Socket, hc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Kill(t.Context(), e.TerminalAddress); err != nil {
		t.Fatal(err)
	}
}

// The same through `herdsman up`: the check of the route, and then its start.
func TestTheEndOfARoutesAgentIsNoticedAfterTheCheckOfUp(t *testing.T) {
	h, w := newFollowHarness(t)
	c := routeClient(t, h)
	repo := coreRepo(t, h)
	if _, err := c.Runtime.Doctor(t.Context(), &daemonv1.RuntimeServiceDoctorRequest{Repo: repo, Route: &corev1.RouteId{Value: "harbor"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Route.Up(t.Context(), coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, c, repo); !strings.Contains(start.GetReason(), core.ClaudeStartLine) {
		t.Fatalf("%+v", start)
	}
	endIsNoticed(t, h, w)
}

// A start that the daemon was stopped in goes on after the restart. No record names
// its core yet, so the step that starts the agent has to follow it.
func TestAStartThatGoesOnAfterARestartIsFollowed(t *testing.T) {
	h, w := newFollowHarness(t)
	h.stop()
	stopped := make(chan struct{})
	h.cfg.OpsFault = func(point string) {
		if point != "step:1:done" {
			return
		}
		h.d.mu.Lock()
		cancel := h.d.opsCancel
		h.d.mu.Unlock()
		cancel()
		close(stopped)
	}
	h.start()
	repo := coreRepo(t, h)
	if _, err := routeClient(t, h).Route.Up(t.Context(), coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	<-stopped
	h.stop()
	if n := w.Core.Calls("terminal.run"); n != 0 {
		t.Fatalf("%d agents were started before the stop", n)
	}
	h.cfg.OpsFault = nil
	h.start()
	seen(t, "the start of the agent", func() bool {
		rows, err := h.d.coreRT().records.List(t.Context(), "", "")
		return err == nil && len(rows) == 1 && rows[0].Evidence.PID != 0
	})
	endIsNoticed(t, h, w)
}

// An inventory of a core that nobody follows writes nothing and tells nothing.
func TestAnInventoryOfACoreThatIsNotFollowedOnlyLooks(t *testing.T) {
	h, w := newCoreHarness(t)
	w.OpenApp()
	c := routeClient(t, h)
	repo := coreRepo(t, h)
	if _, err := c.Route.Up(t.Context(), coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	waitHalt(t, c, repo)
	rt := h.d.coreRT()
	rt.mu.Lock()
	clear(rt.reconcilers)
	rt.mu.Unlock()
	before, err := rt.records.List(t.Context(), "", "")
	if err != nil || len(before) != 1 {
		t.Fatalf("%+v %v", before, err)
	}
	endTerminalOf(t, w, before[0])
	told := len(h.d.hub.read("runtime", eventPosition{}, 1000, 1<<20, 0, 0, 0).events)
	inv, err := rt.routeInventory(t.Context(), repo, "harbor")
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Entries) != 0 {
		t.Errorf("the ended agent is in the inventory: %+v", inv)
	}
	after, err := rt.records.List(t.Context(), "", "")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Errorf("a look changed the record:\n%+v\n%+v %v", before, after, err)
	}
	if n := len(h.d.hub.read("runtime", eventPosition{}, 1000, 1<<20, 0, 0, 0).events); n != told {
		t.Errorf("a look told %d events", n-told)
	}
	if rt.followed(w.Core.Socket) != nil {
		t.Error("a look is kept")
	}
}

// A core has one follower, however many starts ask for it at once.
func TestACoreIsFollowedOnce(t *testing.T) {
	h, w := newFollowHarness(t)
	c := h.d.coreRT()
	got := make([]*core.Reconciler, 8)
	var all sync.WaitGroup
	for i := range got {
		all.Go(func() { got[i] = c.watch(c.ctx, w.Core.Socket) })
	}
	all.Wait()
	for _, r := range got {
		if r == nil || r != got[0] {
			t.Fatal("two reconcilers for one endpoint")
		}
	}
	seen(t, "the follower", func() bool { return w.Core.Subscribers() > 0 })
	time.Sleep(100 * time.Millisecond) // A second one would come now.
	if n := w.Core.Subscribers(); n != 1 {
		t.Errorf("%d followers", n)
	}
	// Another socket is another endpoint, also when it leads to the same core.
	link := filepath.Join(filepath.Dir(w.Core.Socket), "link.sock")
	if err := os.Symlink(w.Core.Socket, link); err != nil {
		t.Fatal(err)
	}
	if c.watch(c.ctx, link) == got[0] {
		t.Error("another endpoint has the same reconciler")
	}
	seen(t, "the follower of the other endpoint", func() bool { return w.Core.Subscribers() == 2 })
}

// A core that is not up yet is followed as soon as it answers.
func TestACoreThatStartsLaterIsFollowed(t *testing.T) {
	h, w := newFollowHarness(t)
	c := h.d.coreRT()
	link := filepath.Join(filepath.Dir(w.Core.Socket), "link.sock")
	c.watch(c.ctx, link)
	time.Sleep(100 * time.Millisecond)
	if err := os.Symlink(w.Core.Socket, link); err != nil {
		t.Fatal(err)
	}
	seen(t, "the follower", func() bool { return w.Core.Subscribers() == 1 })
}

// Another core at the endpoint freezes its reconciler. A later start does not
// begin anew there, because only a person settles that. The doctor still says it.
func TestAFrozenReconcilerStaysTheEndpointsOwn(t *testing.T) {
	h, w := newFollowHarness(t)
	c := h.d.coreRT()
	r := c.watch(c.ctx, w.Core.Socket)
	seen(t, "the follower", func() bool { return w.Core.Subscribers() == 1 })
	w.Core.Wipe("another0000000000000000000000001")
	w.Core.Restart()
	seen(t, "the freeze", func() bool { frozen, _ := r.Frozen(); return frozen })
	seen(t, "the end of the follower", func() bool { return w.Core.Subscribers() == 0 })
	if c.watch(c.ctx, w.Core.Socket) != r || c.provider(w.Core.Socket).Reconciler != r {
		t.Error("the endpoint got a new reconciler")
	}
	time.Sleep(100 * time.Millisecond)
	if n := w.Core.Subscribers(); n != 0 {
		t.Errorf("%d followers of a frozen endpoint", n)
	}
	doc, err := (&runtimeService{d: h.d}).Doctor(t.Context(), &daemonv1.RuntimeServiceDoctorRequest{})
	if err != nil {
		t.Fatal(err)
	}
	said := false
	for _, check := range doc.GetChecks() {
		said = said || check.GetName() == "core-identity" && check.GetState() == "fail"
	}
	if !said {
		t.Errorf("the doctor does not say it: %v", doc.GetChecks())
	}
}

// Tests that drive the passes themselves have a reconciler that nothing runs.
func TestNoReconcileFollowsNothing(t *testing.T) {
	h, w := newCoreHarness(t)
	c := h.d.coreRT()
	r := c.watch(c.ctx, w.Core.Socket)
	time.Sleep(100 * time.Millisecond)
	if r == nil || c.followed(w.Core.Socket) != r || w.Core.Subscribers() != 0 {
		t.Errorf("%v, %d followers", r, w.Core.Subscribers())
	}
}

// A step of the journal can come while the daemon ends.
func TestNoFollowerStartsAfterTheEnd(t *testing.T) {
	h, w := newFollowHarness(t)
	c := h.d.coreRT()
	ended, cancel := context.WithCancel(c.ctx)
	cancel()
	if c.watch(ended, w.Core.Socket) == nil || c.followed(w.Core.Socket) != nil {
		t.Error("a core counts as followed, and nothing follows it")
	}
	c.watch(c.ctx, w.Core.Socket)
	seen(t, "the follower", func() bool { return w.Core.Subscribers() == 1 })
}

// Git names the repository when there are settings for single ones. The end of the
// daemon does not wait for it.
func TestThePolicyLookupOfAPassEndsWithIt(t *testing.T) {
	h, _ := newFollowHarness(t)
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDSMAN_CONFIG", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(config.UserDir(os.Environ()), "config.toml"), "[projects.\"github.com/acme/app\".branch]\nname = \"special\"\n")
	started := filepath.Join(bin, "started")
	mustWrite(t, filepath.Join(bin, "git"), "#!/bin/sh\n: > '"+started+"'\nexec sleep 600\n")
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan bool, 1)
	go func() { done <- h.d.coreRT().restricted(ctx, t.TempDir(), "harbor") }()
	seen(t, "git", func() bool { _, err := os.Stat(started); return err == nil })
	cancel()
	select {
	case restricted := <-done:
		if !restricted {
			t.Error("an unknown policy is not the stricter one")
		}
	case <-time.After(5 * time.Second):
		t.Error("the lookup goes on after the end")
		<-done
	}
}
