package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// soon is a context for a call that must not wait for ever.
func soon(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// stuckStep needs a person.
type stuckStep struct{}

func (stuckStep) Apply(context.Context, ops.Step) error { return errors.New("boom") }
func (stuckStep) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Unknown, "", nil
}

func stepOf(effect string, locks ...string) ops.Spec {
	return ops.Spec{Kind: "test", Plan: "hold", Locks: locks, Steps: []ops.StepSpec{{Name: "s", Effect: effect, Key: "s", Spec: "{}"}}}
}

// stopped leaves an operation with the locks that only a person can end.
func stopped(t *testing.T, h *harness, locks ...string) string {
	t.Helper()
	op, err := h.d.ops.Submit(soon(t), stepOf("test.stuck", locks...))
	if err != nil {
		t.Fatal(err)
	}
	if op, err = h.d.ops.DriveWaiting(soon(t), op.ID); err != nil || op.State != ops.OpStopped {
		t.Fatalf("%+v, %v", op, err)
	}
	return op.ID
}

// wantWayOut checks that a text names the commands that end the operation.
func wantWayOut(t *testing.T, text, id string) {
	t.Helper()
	for _, command := range []string{"herdsman daemon ops show " + id, "herdsman daemon ops resolve " + id + " 0 done", "herdsman daemon ops resolve " + id + " 0 rerun"} {
		if !strings.Contains(text, command) {
			t.Errorf("%q does not name %q", text, command)
		}
	}
}

// A verb of a route waits for an export, but for nothing that a person must end.
func TestAVerbNamesTheWayOutOfAStoppedOperation(t *testing.T) {
	h := newHarness(t)
	h.stop()
	dest := filepath.Join(t.TempDir(), "export")
	h.cfg.Effects = map[string]ops.Effect{"test.stuck": stuckStep{}}
	h.cfg.OpsFault = func(point string) {
		if point == "export:barrier" {
			if err := errors.Join(os.Mkdir(dest, 0o700), os.WriteFile(filepath.Join(dest, "occupant.txt"), nil, 0o600)); err != nil {
				t.Error(err)
			}
		}
	}
	h.start()
	c := routeClient(t, h)
	repo, _ := upNoAdjutant(t, h, c)
	id := &corev1.RouteId{Value: "harbor"}
	verbs := map[string]func() error{
		"pause": func() error {
			_, err := c.Route.Pause(soon(t), &daemonv1.RouteServicePauseRequest{Route: id, Repo: repo})
			return err
		},
		"delete": func() error {
			_, err := c.Route.Delete(soon(t), &daemonv1.RouteServiceDeleteRequest{Route: id, Repo: repo, Force: true, KeepFolder: true, KeepWorktrees: true})
			return err
		},
	}
	plan, err := route.PlanControl(soon(t), route.ControlRequest{Verb: route.VerbPause, Start: latestStart(t, h, repo), Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	holder := stopped(t, h, plan.Spec.Locks...)
	for name, verb := range verbs {
		t.Log(name)
		wantWayOut(t, wantFailure(t, verb(), rpc.FailedPrecondition).Message, holder)
	}
	if err := h.d.ops.Resolve(holder, 0, ops.ResolveDone); err != nil {
		t.Fatal(err)
	}
	if _, err := h.d.ops.Drive(soon(t), holder); err != nil {
		t.Fatal(err)
	}

	_, err = h.d.recovery.Export(soon(t), dest)
	var failed *ops.OperationError
	if !errors.As(err, &failed) || failed.Op.State != ops.OpConflict {
		t.Fatalf("err = %v", err)
	}
	for name, verb := range verbs {
		t.Log(name)
		wantWayOut(t, wantFailure(t, verb(), rpc.FailedPrecondition).Message, failed.Op.ID)
	}
}
