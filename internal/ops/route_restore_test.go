package ops_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

type forgets struct{}

func (forgets) Apply(context.Context, ops.Step) error { return nil }
func (forgets) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Matches, "", nil
}

// The undo of an imported delete puts the inbox where the imported account has
// it, and the folder in the repository where it was.
func TestUndoOfAnImportedRouteDeleteStaysInItsAccount(t *testing.T) {
	const forget = "route.forget-channel"
	ctx := context.Background()
	r := newRig(t, rigOptions{extra: map[string]ops.Effect{forget: forgets{}}})
	repo, _ := dirtyWorktree(t)
	inbox, folder := filepath.Join(r.state, "repo-harbor"), filepath.Join(repo, ".herdsman", "harbor-1")
	message := filepath.Join("orch", "new", "m1.md")
	write(t, filepath.Join(inbox, message), "unique message")
	write(t, filepath.Join(inbox, "state", "owner.json"), `{"owner":"daemon"}`)
	write(t, filepath.Join(folder, "route.md"), "the route")
	taken := filepath.Join(t.TempDir(), "routes", "harbor")
	mustNot(t, os.Mkdir(filepath.Dir(taken), 0o700))
	data, err := json.Marshal(map[string]any{"key": "harbor", "repo": repo, "route": "harbor", "inbox": inbox, "folder": folder,
		"control": map[string]any{"verb": "delete", "snapshot": taken, "targets": []string{folder, inbox}, "captures": []string{folder, inbox}}})
	mustNot(t, err)
	op, err := r.eng.Submit(ctx, ops.Spec{Kind: route.KindDelete, Plan: "delete harbor", Steps: []ops.StepSpec{{Name: "forget", Key: "forget-channel", Effect: forget, Spec: string(data)}}})
	mustNot(t, err)
	targets := []string{folder, inbox}
	mustNot(t, route.Pipeline{Recovery: r.rec}.Capture(ctx, route.SnapshotRequest{Route: "harbor", Repo: repo, Operation: op.ID, Dest: taken, Targets: targets, Remove: targets}))
	mustNot(t, os.RemoveAll(inbox), os.RemoveAll(folder))
	_, err = r.eng.Drive(ctx, op.ID)
	mustNot(t, err)

	dest, state := filepath.Join(t.TempDir(), "export"), filepath.Join(t.TempDir(), "imported")
	_, err = r.rec.Export(ctx, dest)
	mustNot(t, err, ops.Import(ctx, dest, state))
	imported := openRig(t, state, rigOptions{})
	del, err := imported.eng.Get(op.ID)
	mustNot(t, err)
	here := filepath.Join(state, "repo-harbor")
	if ch, ok := route.ForgottenChannelOf(del); !ok || ch.Inbox != here || ch.Repo != repo {
		t.Fatalf("%+v, %v", ch, ok)
	}
	var step struct {
		Control struct {
			Snapshot          string
			Targets, Captures []string
		}
	}
	mustNot(t, json.Unmarshal([]byte(del.Steps[0].Spec), &step))
	if step.Control.Snapshot != snapshotRecord(t, imported, op.ID).Dir {
		t.Errorf("the snapshot is at %s", step.Control.Snapshot)
	}
	// What the delete checked before still holds for the moved folders.
	var live []route.SnapshotTarget
	for _, path := range step.Control.Captures {
		live = append(live, route.SnapshotTarget{Path: path})
	}
	mustNot(t, route.Pipeline{Recovery: imported.rec}.Verify(ctx, step.Control.Snapshot, live))
	if got := step.Control; len(got.Targets) != 2 || got.Targets[0] != folder || got.Targets[1] != here || len(got.Captures) != 2 || got.Captures[0] != folder || got.Captures[1] != here {
		t.Errorf("%+v", got)
	}

	_, err = imported.rec.Undo(ctx, ops.UndoRequest{Snapshot: op.ID, Target: filepath.Join(t.TempDir(), "restored")})
	mustNot(t, err)
	if got := read(t, filepath.Join(here, message)); got != "unique message" {
		t.Errorf("the message is %q", got)
	}
	read(t, filepath.Join(here, "state", "owner.json"))
	read(t, filepath.Join(folder, "route.md"))
	if _, err := os.Lstat(inbox); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the mail went to the first account: %v", err)
	}
}
