package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// Another owner's hold is not the route's pause on herdr-core either: the pause
// places its own beside it, and lifting that leaves the other.
func TestTheRoutesOwnCoreHoldIsApart(t *testing.T) {
	h, w := newCoreHarness(t)
	ctx := context.Background()
	repo, box := filepath.Join(h.ph, "proj"), filepath.Join(h.ph, "proj-harbor")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	adj := coreParty(t, h, w, repo, execAdj, "proj-harbor-adjutant", "adjutant", 1)
	orc := coreParty(t, h, w, repo, execOrc, "proj-harbor-orchestrator", "orchestrator", 1)
	ch := coreChannel{h.d}
	if err := ch.Open(ctx, route.ChannelOpen{Route: "harbor", Repo: repo, Inbox: box, PolicyFiles: []string{h.rules}}); err != nil {
		t.Fatal(err)
	}
	rt, ae := h.d.route("harbor")
	if ae != nil {
		t.Fatal(ae)
	}
	for _, x := range []runtime.Execution{adj, orc} {
		if err := errOf(rt.do(ctx, func() *APIError {
			_, e := rt.enroll(x.Agent, x.Role, inbox.ExecutionIdentity(x.HarnessKind, x.ID))
			return e
		})); err != nil {
			t.Fatal(err)
		}
	}
	if err := ch.Approve(ctx, "harbor", []runtime.Execution{adj, orc}); err != nil {
		t.Fatal(err)
	}
	as(w, adj.Evidence.PID)
	c := NewClient(SocketPath(h.ph), testVersion)
	c.Name = adj.Agent
	t.Cleanup(func() { c.Close() })
	if _, err := c.Hold(ctx, "harbor", orc.Agent, "the user decides first"); err != nil {
		t.Fatal(err)
	}
	if ch.Held("harbor", orc.Agent) {
		t.Error("another owner's hold stands for the route's pause")
	}
	for _, held := range []bool{true, false} {
		if err := ch.Hold(ctx, "harbor", orc.Agent, held); err != nil || ch.Held("harbor", orc.Agent) != held {
			t.Fatalf("hold %v: %v", held, err)
		}
	}
	if owners, ok := rt.holdOwners(orc.Agent); !ok || len(owners) != 1 || owners[0].K != adj.Agent {
		t.Errorf("the holds of the orchestrator: %+v", owners)
	}
}

// A route that is paused and then stopped keeps the pause's holds. The resume
// lifts them once the new pair is approved.
func TestACoreResumeLiftsTheHoldsOfAnEarlierPause(t *testing.T) {
	r := newSoloRoute(t, true)
	r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
	r.start(0)
	ch, names := coreChannel{r.h.d}, []string{"proj-harbor-adjutant", "proj-harbor-orchestrator"}
	res, err := r.c.Route.Pause(t.Context(), &daemonv1.RouteServicePauseRequest{Route: r.req.Route, Repo: r.repo})
	if err != nil || res.GetResult().GetState() != "done" {
		t.Fatalf("pause: %v %v", res, err)
	}
	r.stop()
	for _, name := range names {
		if !ch.Held("harbor", name) {
			t.Fatalf("the pause does not hold %s", name)
		}
	}
	r.resume()
	for _, name := range names {
		if ch.Held("harbor", name) {
			t.Errorf("%s is still held", name)
		}
	}
}
