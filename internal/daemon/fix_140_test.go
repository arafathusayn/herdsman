package daemon

import (
	"context"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

func TestG14RouteStopDriveEndsWithContext(t *testing.T) {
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
	_, _ = (&routeService{d: h.d}).driveControl(ctx, controlCall{verb: route.VerbStop}, op)
	got, gerr := h.d.ops.Get(op.ID)
	if gerr != nil {
		t.Fatal(gerr)
	}
	if got.State != ops.OpRunning {
		t.Fatalf("route stop drive ignored its context: state %s", got.State)
	}
}
