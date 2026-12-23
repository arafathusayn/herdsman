package daemon

import (
	"context"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

func TestG14RouteStopRunsDespiteCancelledContext(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	plan, err := route.PlanControl(context.Background(), route.ControlRequest{Verb: route.VerbStop, Start: latestStart(t, h, repo), Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	op, err := h.d.ops.Submit(context.Background(), plan.Spec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, derr := (&routeService{d: h.d}).driveControl(ctx, controlCall{verb: route.VerbStop}, op)
	if derr != nil {
		t.Fatalf("route stop drive: %v", derr)
	}
	got, gerr := h.d.ops.Get(op.ID)
	if gerr != nil {
		t.Fatal(gerr)
	}
	if got.State != ops.OpDone {
		t.Fatalf("route stop did not run to its end with a cancelled request context: state %s", got.State)
	}
}
