package daemon

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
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
			rows, err := c.records.List(t.Context(), "", "")
			if err != nil || len(rows) != 1 {
				t.Fatalf("%+v %v", rows, err)
			}
			conn, err := hc.Dial(t.Context(), w.Core.Socket, hc.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.Kill(t.Context(), rows[0].TerminalAddress); err != nil {
				t.Fatal(err)
			}
			seen(t, "the end of the agent", func() bool {
				rows, err = c.records.List(t.Context(), "", "")
				return err == nil && rows[0].Desired == runtime.DesiredStopped
			})
		})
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
	if err := r.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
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
