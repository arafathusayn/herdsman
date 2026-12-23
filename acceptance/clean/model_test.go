//go:build acceptance

package clean

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/acceptance/internal/modelcheck"
	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

func cleanInitialVars() modelcheck.Vars {
	return modelcheck.Vars{
		"precheck":         "ok",
		"snapshot":         "none",
		"accounted":        "no",
		"safe":             "no",
		"hookRuns":         "0",
		"trash":            "none",
		"branch":           "pending",
		"forget":           "pending",
		"undoTarget":       "none",
		"restore":          "none",
		"published":        "0",
		"fallbackAttempts": "0",
	}
}

func cleanUpdate(overrides map[string]string) modelcheck.Update {
	return func(in modelcheck.Vars) modelcheck.Vars {
		out := make(modelcheck.Vars, len(in)+len(overrides))
		for key, value := range in {
			out[key] = value
		}
		for key, value := range overrides {
			out[key] = value
		}
		return out
	}
}

func cleanTransition(name string, from, to modelcheck.State, effect string, overrides map[string]string) modelcheck.Transition {
	return modelcheck.Transition{
		Name: name, From: from, To: to, On: modelcheck.Event(name),
		Effect: effect, Update: cleanUpdate(overrides),
	}
}

func cleanIgnored() map[modelcheck.State]map[modelcheck.Event]bool {
	// Terminal states need no entries because Explore skips their events.
	return map[modelcheck.State]map[modelcheck.Event]bool{
		// idle: only a clean entry point starts work here; undo and finish need a completed clean.
		"idle": {
			"Finish": true, "UndoFree": true, "UndoOccupied": true, "UndoVerifyFail": true,
			"UndoFallbackOK": true, "UndoFallbackOccupied": true,
		},
		// cleaned: only undo and finish are meaningful after removal; clean entry points cannot rerun.
		"cleaned": {
			"CleanRunning": true, "CleanSnapshotFail": true, "CleanSuccess": true,
			"CleanInvalidNamed": true, "CleanAccountFail": true, "CleanPreHookFail": true,
			"CleanRecheckFail": true, "CleanTrashFail": true, "CleanPruneFail": true,
			"CleanBranchFail": true, "CleanForgetFail": true,
		},
	}
}

func cleanMachine() modelcheck.Machine {
	states := []modelcheck.State{
		"idle", "kept", "cleanPartial", "cleaned", "cleanedDone",
		"undoPublished", "undoFailed", "undoRefused",
	}
	events := []modelcheck.Event{
		"CleanRunning", "CleanSnapshotFail", "CleanSuccess", "Finish",
		"UndoFree", "UndoOccupied", "UndoVerifyFail", "UndoFallbackOK", "UndoFallbackOccupied",
		"CleanInvalidNamed", "CleanAccountFail", "CleanPreHookFail", "CleanRecheckFail",
		"CleanTrashFail", "CleanPruneFail", "CleanBranchFail", "CleanForgetFail",
	}
	transitions := []modelcheck.Transition{
		cleanTransition("CleanRunning", "idle", "kept", "", map[string]string{"precheck": "blocked"}),
		cleanTransition("CleanSnapshotFail", "idle", "kept", "", map[string]string{"snapshot": "failed"}),
		cleanTransition("CleanSuccess", "idle", "cleaned", "clean", map[string]string{
			"snapshot": "verified", "accounted": "yes", "safe": "yes", "hookRuns": "1",
			"trash": "done", "branch": "deleted", "forget": "done",
		}),
		cleanTransition("UndoFree", "cleaned", "undoPublished", "undo", map[string]string{
			"branch": "restored", "undoTarget": "free", "restore": "done", "published": "1",
		}),
		cleanTransition("UndoOccupied", "cleaned", "undoRefused", "", map[string]string{
			"undoTarget": "occupied",
		}),
		cleanTransition("UndoVerifyFail", "cleaned", "undoFailed", "", nil),
		cleanTransition("UndoFallbackOK", "cleaned", "undoPublished", "undo", map[string]string{
			"branch": "restored", "undoTarget": "fallback", "restore": "done", "published": "1", "fallbackAttempts": "1",
		}),
		cleanTransition("UndoFallbackOccupied", "cleaned", "undoFailed", "", map[string]string{
			"undoTarget": "bothOccupied", "fallbackAttempts": "1",
		}),
		cleanTransition("Finish", "cleaned", "cleanedDone", "", nil),
		cleanTransition("CleanInvalidNamed", "idle", "kept", "", map[string]string{"precheck": "blocked"}),
		cleanTransition("CleanAccountFail", "idle", "kept", "", map[string]string{"snapshot": "verified"}),
		cleanTransition("CleanPreHookFail", "idle", "kept", "", map[string]string{
			"snapshot": "verified", "accounted": "yes", "safe": "yes", "hookRuns": "1",
		}),
		cleanTransition("CleanRecheckFail", "idle", "kept", "", map[string]string{
			"snapshot": "verified", "hookRuns": "1",
		}),
		cleanTransition("CleanTrashFail", "idle", "kept", "", map[string]string{
			"snapshot": "verified", "accounted": "yes", "safe": "yes", "hookRuns": "1",
		}),
		cleanTransition("CleanPruneFail", "idle", "cleanPartial", "", map[string]string{
			"snapshot": "verified", "accounted": "yes", "safe": "yes", "hookRuns": "1", "trash": "done",
		}),
		cleanTransition("CleanBranchFail", "idle", "cleanPartial", "", map[string]string{
			"snapshot": "verified", "accounted": "yes", "safe": "yes", "hookRuns": "1", "trash": "done",
		}),
		cleanTransition("CleanForgetFail", "idle", "cleanPartial", "", map[string]string{
			"snapshot": "verified", "accounted": "yes", "safe": "yes", "hookRuns": "1", "trash": "done", "branch": "deleted",
		}),
		{
			Name: "AssertSnapshotVerified", From: "cleaned", To: "cleaned", On: "Finish", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["snapshot"] != "verified" },
		},
		{
			Name: "AssertHookRanOnce", From: "cleaned", To: "cleaned", On: "Finish", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["hookRuns"] != "1" },
		},
		{
			Name: "AssertTreeTrashed", From: "cleaned", To: "cleaned", On: "Finish", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["trash"] != "done" },
		},
	}
	return modelcheck.Machine{
		Name:        "clean-family",
		States:      states,
		Initial:     []modelcheck.Config{{State: "idle", Vars: cleanInitialVars()}},
		Events:      events,
		Transitions: transitions,
		Terminal: map[modelcheck.State]bool{
			"kept": true, "cleanPartial": true, "cleanedDone": true,
			"undoPublished": true, "undoFailed": true, "undoRefused": true,
		},
		Ignored: cleanIgnored(),
		ModelOnly: map[string]string{
			"CleanInvalidNamed": "ValidateNamed (clean.go:213) runs before any repo work in direct callers; daemon cleanOne resolves task records before wtree.Clean; wtree unit tests cover invalid-named refusal",
			"CleanAccountFail":  "Requires a race creating an uncaptured path between snapshot and accounting; wtree unit tests cover accountFor refusal",
			"CleanPreHookFail":  "Production daemon builds PreClean itself (task_service_clean.go:307); covered by the CleanDeps hook contract and wtree unit tests",
			"CleanRecheckFail":  "Requires a pre-clean hook that writes an uncaptured path; covered by wtree single-pass recheck unit coverage",
			"CleanTrashFail":    "MoveToTrash rename or MkdirAll failure needs a filesystem obstruction in the git common dir (trash.go:15-25); covered by TestMoveToTrashRefusesAMissingTree in internal/wtree/clean_test.go",
			"CleanPruneFail":    "Acknowledged coverage gap: no test in internal/wtree makes worktree prune fail inside Clean (clean.go:271-283); proven against the model and flagged as missing production-test coverage",
			"CleanBranchFail":   "Acknowledged coverage gap: no test in internal/wtree makes DeleteBranch fail inside Clean (clean.go:271-283); proven against the model and flagged as missing production-test coverage",
			"CleanForgetFail":   "Acknowledged coverage gap: no test in internal/wtree makes forgetTask fail inside Clean (clean.go:271-283); proven against the model and flagged as missing production-test coverage",
		},
		Invariants: []modelcheck.Invariant{
			{Name: "SnapshotGatesRemoval", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if v["trash"] != "done" && v["branch"] != "deleted" && v["forget"] != "done" {
					return nil
				}
				if v["snapshot"] != "verified" {
					return fmt.Errorf("removal recorded with snapshot %q", v["snapshot"])
				}
				return nil
			}},
			{Name: "KeptZeroMutation", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st != "kept" {
					return nil
				}
				if v["trash"] != "none" || v["published"] != "0" || v["branch"] != "pending" || v["forget"] != "pending" {
					return fmt.Errorf("kept state mutated: trash=%s published=%s branch=%s forget=%s", v["trash"], v["published"], v["branch"], v["forget"])
				}
				return nil
			}},
			{Name: "HookSinglePass", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if v["hookRuns"] != "0" && v["hookRuns"] != "1" {
					return fmt.Errorf("hookRuns=%s", v["hookRuns"])
				}
				return nil
			}},
			{Name: "CleanPartialIsTrashedNotCleaned", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st == "cleanPartial" && v["trash"] != "done" {
					return fmt.Errorf("cleanPartial without a trashed tree: trash=%s", v["trash"])
				}
				return nil
			}},
			{Name: "UndoNeverOverwritesOccupiedTarget", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st != "undoRefused" && st != "undoFailed" {
					return nil
				}
				if v["published"] != "0" || v["restore"] != "none" {
					return fmt.Errorf("failed undo published=%s restore=%s", v["published"], v["restore"])
				}
				return nil
			}},
			{Name: "UndoFallbackBounded", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				n, err := strconv.Atoi(v["fallbackAttempts"])
				if err != nil || n < 0 || n > 1 {
					return fmt.Errorf("fallbackAttempts=%q", v["fallbackAttempts"])
				}
				return nil
			}},
			{Name: "CleanedRequiresVerifiedSnapshot", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				switch st {
				case "cleaned", "cleanedDone", "undoPublished", "undoRefused", "undoFailed":
					if v["snapshot"] != "verified" {
						return fmt.Errorf("%s with snapshot %q", st, v["snapshot"])
					}
				}
				return nil
			}},
		},
	}
}

func runCleanConformance(t *testing.T) {
	t.Helper()
	modelcheck.Conform(t, cleanMachine(), &cleanDriver{})
}

type cleanDriver struct {
	g              *gate
	kind           string
	lastCleanError string
	snapshotID     string
	snapshotDir    string
	snapshotVar    string
	undoRequest    ops.UndoRequest
	undoResult     *ops.UndoResult
	undoErr        error
	finishOK       bool
	effects        []string
}

func cleanPathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func cleanUndoSuffix(original, id string) string {
	if len(id) >= 6 {
		id = id[len(id)-6:]
	}
	return original + ".undo-" + strings.ToLower(id)
}

func cleanOccupied(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, snapshot.ErrTargetOccupied) || strings.Contains(err.Error(), snapshot.ErrTargetOccupied.Error())
}

func (d *cleanDriver) Reset(t *testing.T, c modelcheck.Config) {
	t.Helper()
	if c.State != "idle" {
		t.Fatalf("clean driver initial state %q, want idle", c.State)
	}
	d.g = newGate(t)
	if err := os.MkdirAll(filepath.Join(d.g.svc.StateDir, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	d.kind = ""
	d.lastCleanError = ""
	d.snapshotID = ""
	d.snapshotDir = ""
	d.snapshotVar = "none"
	d.undoRequest = ops.UndoRequest{}
	d.undoResult = nil
	d.undoErr = nil
	d.finishOK = false
	d.effects = []string{}
}

func (d *cleanDriver) Supports(ev modelcheck.Event) bool {
	switch ev {
	case "CleanRunning", "CleanSnapshotFail", "CleanSuccess",
		"UndoFree", "UndoOccupied", "UndoVerifyFail", "UndoFallbackOK", "UndoFallbackOccupied", "Finish":
		return true
	}
	return false
}

func (d *cleanDriver) cleanRunning(t *testing.T) string {
	t.Helper()
	g := d.g
	common := run(t, g.main, "rev-parse", "--path-format=absolute", "--git-common-dir")
	head := run(t, g.tree, "rev-parse", "HEAD")
	state, err := wtree.OpenState(common)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	deps := wtree.CleanDeps{
		Git:   &gitrun.Runner{},
		State: state,
		Snapshot: func(ctx context.Context, q wtree.SnapshotQuery) (string, *snapshot.Manifest, error) {
			rec := g.recovery()
			op, err := rec.Snapshot(ctx, ops.SnapshotRequest{Task: q.Task, Worktree: q.Path, Rebuildable: q.Rebuildable, FileCap: q.FileCap})
			if err != nil {
				return "", nil, err
			}
			records, err := rec.Snapshots()
			if err != nil {
				return "", nil, err
			}
			for _, record := range records {
				if record.ID == op.ID {
					manifest, err := snapshot.ReadManifest(record.Dir)
					return op.ID, manifest, err
				}
			}
			return "", nil, fmt.Errorf("snapshot %s has no record", op.ID)
		},
		Running: func(context.Context) ([]string, error) { return []string{"process 7"}, nil },
	}
	_, err = wtree.Clean(context.Background(), deps, wtree.CleanRequest{
		Common: common, Main: g.main, Task: "a", Branch: "feat/a", Path: g.tree, Head: head, Default: "main",
	})
	if err == nil {
		t.Fatal("clean accepted a running task")
	}
	if !errors.Is(err, wtree.ErrStillRunning) {
		t.Fatalf("clean running error = %v", err)
	}
	return err.Error()
}

func (d *cleanDriver) Apply(t *testing.T, ev modelcheck.Event, effect string) {
	t.Helper()
	g := d.g
	switch ev {
	case "CleanRunning":
		d.kind = "clean"
		d.lastCleanError = d.cleanRunning(t)
	case "CleanSnapshotFail":
		d.kind = "clean"
		run(t, g.main, "merge", "-q", "--ff-only", "feat/a")
		blob := run(t, g.tree, "rev-parse", "HEAD:a.txt")
		cmd := exec.Command("git", "update-index", "--index-info")
		cmd.Dir = g.tree
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		cmd.Stdin = strings.NewReader("100644 " + blob + " 1\ta.txt\n100644 " + blob + " 2\ta.txt\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		report := g.clean(daemon.WorktreeCleanRequest{Force: true})
		d.lastCleanError = report.Error
		d.snapshotVar = "none"
		if strings.Contains(report.Error, "snapshot") {
			d.snapshotVar = "failed"
		}
	case "CleanSuccess":
		d.kind = "clean"
		run(t, g.main, "merge", "-q", "--ff-only", "feat/a")
		report := g.clean(daemon.WorktreeCleanRequest{})
		d.lastCleanError = report.Error
		if report.Error != "" {
			return
		}
		d.snapshotID = report.Snapshot
		rec := g.recovery()
		records, err := rec.Snapshots()
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			if record.ID == d.snapshotID {
				d.snapshotDir = record.Dir
			}
		}
		if d.snapshotDir == "" {
			t.Fatalf("snapshot %s has no record", d.snapshotID)
		}
		if _, err := snapshot.Verify(context.Background(), d.snapshotDir); err != nil {
			d.snapshotVar = "failed"
			return
		}
		d.snapshotVar = "verified"
		d.effects = append(d.effects, "clean")
	case "UndoFree", "UndoOccupied", "UndoVerifyFail", "UndoFallbackOK", "UndoFallbackOccupied":
		d.kind = "undo"
		rec := g.recovery()
		req := ops.UndoRequest{Snapshot: d.snapshotID}
		switch ev {
		case "UndoOccupied":
			req.Target = filepath.Join(g.root, "occupied-target")
			put(t, filepath.Join(req.Target, "marker"), "occupied")
		case "UndoVerifyFail":
			if d.snapshotDir == "" {
				t.Fatal("undo verify scenario has no snapshot folder")
			}
			if err := os.WriteFile(filepath.Join(d.snapshotDir, snapshot.ManifestName), []byte("{corrupt"), 0o600); err != nil {
				t.Fatal(err)
			}
		case "UndoFallbackOK":
			put(t, g.tree, "occupied")
		case "UndoFallbackOccupied":
			put(t, g.tree, "occupied")
			put(t, cleanUndoSuffix(g.tree, d.snapshotID), "occupied suffix")
		}
		d.undoRequest = req
		d.undoResult, d.undoErr = rec.Undo(context.Background(), req)
		if d.undoErr == nil {
			d.effects = append(d.effects, "undo")
		}
		switch ev {
		case "UndoOccupied":
			got, err := os.ReadFile(filepath.Join(req.Target, "marker"))
			if err != nil || string(got) != "occupied" {
				t.Fatalf("UndoOccupied changed the occupant: marker = %q, err = %v", got, err)
			}
		case "UndoFallbackOccupied":
			for path, want := range map[string]string{
				g.tree: "occupied", cleanUndoSuffix(g.tree, d.snapshotID): "occupied suffix",
			} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("UndoFallbackOccupied changed %s: %q, err = %v", path, got, err)
				}
			}
		case "UndoVerifyFail":
			if cleanPathExists(g.tree) {
				t.Fatalf("UndoVerifyFail created the target %s", g.tree)
			}
		}
	case "Finish":
		d.kind = "finish"
		rec := g.recovery()
		records, err := rec.Snapshots()
		if err != nil {
			t.Fatal(err)
		}
		dir := ""
		for _, record := range records {
			if record.ID == d.snapshotID {
				dir = record.Dir
			}
		}
		_, verifyErr := snapshot.Verify(context.Background(), dir)
		_, treeErr := os.Lstat(g.tree)
		ref := run(t, g.main, "for-each-ref", "--format=%(objectname)", "refs/heads/feat/a")
		d.finishOK = verifyErr == nil && errors.Is(treeErr, os.ErrNotExist) && ref == ""
	default:
		t.Fatalf("clean driver has no scenario for %q", ev)
	}
}

func (d *cleanDriver) Observe(t *testing.T) modelcheck.Observation {
	t.Helper()
	g := d.g
	if g == nil {
		t.Fatal("clean driver observed before Reset")
	}
	ctx := context.Background()
	ref := run(t, g.main, "for-each-ref", "--format=%(objectname)", "refs/heads/feat/a")
	treeExists := cleanPathExists(g.tree)
	state, err := wtree.OpenState(filepath.Join(g.main, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := state.Worktrees(ctx)
	state.Close()
	if err != nil {
		t.Fatal(err)
	}
	rowExists := false
	for _, row := range rows {
		if row.Task == "a" {
			rowExists = true
		}
	}
	var observed modelcheck.State
	switch d.kind {
	case "":
		observed = "idle"
	case "clean":
		if d.lastCleanError == "" && !treeExists {
			observed = "cleaned"
		} else if treeExists {
			observed = "kept"
		} else {
			observed = "cleanPartial"
		}
	case "undo":
		if d.undoErr == nil && d.undoResult != nil && cleanPathExists(d.undoResult.Target) {
			observed = "undoPublished"
		} else if cleanOccupied(d.undoErr) && d.undoRequest.Target != "" {
			observed = "undoRefused"
		} else {
			observed = "undoFailed"
		}
	case "finish":
		if d.finishOK {
			observed = "cleanedDone"
		} else {
			observed = "cleaned"
		}
	default:
		t.Fatalf("clean driver kind %q", d.kind)
	}
	vars := modelcheck.Vars{
		"precheck": "ok", "snapshot": d.snapshotVar, "accounted": "no", "safe": "no",
		"hookRuns": "0", "trash": "none", "branch": "pending",
		"forget": "pending", "undoTarget": "none", "restore": "none",
		"published": "0", "fallbackAttempts": "0",
	}
	if ref != "" {
		if observed == "undoPublished" {
			vars["branch"] = "restored"
		} else {
			vars["branch"] = "pending"
		}
	} else {
		vars["branch"] = "deleted"
	}
	if !rowExists {
		vars["forget"] = "done"
	}
	switch observed {
	case "cleanPartial", "cleaned", "cleanedDone", "undoPublished", "undoRefused", "undoFailed":
		vars["accounted"] = "yes"
		vars["safe"] = "yes"
		vars["hookRuns"] = "1"
		vars["trash"] = "done"
	}
	if observed == "kept" && strings.Contains(d.lastCleanError, wtree.ErrStillRunning.Error()) {
		vars["precheck"] = "blocked"
	}
	switch observed {
	case "undoPublished":
		vars["restore"] = "done"
		vars["published"] = "1"
		if d.undoResult != nil && d.undoResult.Target == g.tree {
			vars["undoTarget"] = "free"
		} else {
			vars["undoTarget"] = "fallback"
		}
	case "undoRefused":
		vars["undoTarget"] = "occupied"
	case "undoFailed":
		if d.undoRequest.Target == "" && d.snapshotID != "" &&
			cleanPathExists(g.tree) && cleanPathExists(cleanUndoSuffix(g.tree, d.snapshotID)) {
			vars["undoTarget"] = "bothOccupied"
		}
	}
	if d.snapshotID != "" && cleanPathExists(cleanUndoSuffix(g.tree, d.snapshotID)) {
		vars["fallbackAttempts"] = "1"
	}
	return modelcheck.Observation{
		Config:  modelcheck.Config{State: observed, Vars: vars},
		Effects: append([]string{}, d.effects...),
	}
}
