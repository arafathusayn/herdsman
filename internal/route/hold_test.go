package route_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/route/routechan"
)

// holdOwners are the owners of the holds on a party's channel, sorted.
func holdOwners(t *testing.T, dir, party string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "state", "hold-"+party))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Holds map[string]json.RawMessage `json:"holds"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	var out []string
	for owner := range file.Holds {
		out = append(out, owner)
	}
	slices.Sort(out)
	return out
}

// adjutantHolds has the adjutant hold the orchestrator's channel for a reason
// of its own.
func (r *rig) adjutantHolds(p *route.UpPlan) {
	r.t.Helper()
	if err := routechan.Run(r.t.Context(), route.ChannelCall{Inbox: p.Inbox, Socket: r.srv.Socket, Executable: r.exe, Pane: r.world.PaneByLabel("adjutant"),
		Action: route.ChannelHold, Args: []string{p.AdjutantName, "hold", p.OrchestratorName, "the user decides first"}}); err != nil {
		r.t.Fatal(err)
	}
}

// restarted finishes the operation of spec as a daemon that starts again does.
func (r *rig) restarted(spec ops.Spec) *ops.Operation {
	r.t.Helper()
	e, done := r.engine()
	defer done()
	if err := e.Recover(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	op, err := e.Submit(context.Background(), spec)
	if err != nil {
		r.t.Fatal(err)
	}
	return op
}

// A hold belongs to who placed it. A daemon that ended around the route's own
// hold does not take one of another owner for it, neither for the hold that the
// pause has yet to place nor for one that the resume has yet to lift.
func TestAPauseAndAResumeLeaveTheHoldOfAnotherOwner(t *testing.T) {
	for _, point := range []string{"intended", "applied"} {
		t.Run(point, func(t *testing.T) {
			r := newRig(t)
			p, start, e, done := upped(t, r)
			done()
			r.adjutantHolds(p)
			crashed := func(spec ops.Spec, key string) {
				t.Helper()
				at := slices.IndexFunc(spec.Steps, func(s ops.StepSpec) bool { return s.Key == key })
				r.crashOn = "step:" + itoa(at) + ":" + point
				e, done = r.engine()
				crashDrive(t, e, spec)
				done()
				if op := r.restarted(spec); op.State != ops.OpDone {
					t.Fatalf("%s: %s", op.State, lastError(op))
				}
			}
			crashed(control(t, start, route.VerbPause, 1).Spec, "hold:"+p.OrchestratorName)
			if got := holdOwners(t, p.Inbox, p.OrchestratorName); !slices.Equal(got, []string{p.AdjutantName, p.OrchestratorName}) {
				t.Fatalf("after the pause the holds are of %v", got)
			}
			crashed(control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec, "unhold:"+p.OrchestratorName)
			if got := holdOwners(t, p.Inbox, p.OrchestratorName); !slices.Equal(got, []string{p.AdjutantName}) {
				t.Errorf("after the resume the holds are of %v", got)
			}
		})
	}
}
