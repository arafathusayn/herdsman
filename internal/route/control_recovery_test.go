package route_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// undoable is a rig on the real undo: the delete's backend is the pipeline the
// daemon runs, and undo is the operation a person runs.
func undoable(t *testing.T, retention ops.Retention) (*rig, *ops.Recovery) {
	t.Helper()
	r, _ := recoverable(t)
	undo := ops.NewRecovery(ops.RecoveryOptions{StateDir: r.private, Retention: retention})
	r.undo = undo
	r.recovery = route.Pipeline{Recovery: undo}
	return r, undo
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestARealDeleteIsUndoneByUndo(t *testing.T) {
	r, undo := undoable(t, ops.Retention{})
	p, start, e, done := deleted(t, r)
	defer done()
	note, secret := filepath.Join(p.Folder, "note"), filepath.Join(p.Inbox, "secret")
	for _, f := range []string{note, secret} {
		if err := os.WriteFile(f, []byte(f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	op := drive(t, e, control(t, start, route.VerbDelete, 2).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	for _, gone := range []string{p.Folder, p.Inbox} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: %v", gone, err)
		}
	}
	res, err := undo.Undo(context.Background(), ops.UndoRequest{Snapshot: op.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, note); got != note {
		t.Fatalf("route folder: %q", got)
	}
	if got := read(t, secret); got != secret {
		t.Fatalf("inbox: %q", got)
	}
	if !strings.HasPrefix(res.Target, r.repo+".undo-") || res.Original {
		t.Fatalf("the repository tree went to %s", res.Target)
	}
}

// startedAgain starts a deleted route once more, under the key a second start
// of the day gets.
func startedAgain(t *testing.T, r *rig, e *ops.Engine, n int) (*route.UpPlan, *ops.Operation) {
	t.Helper()
	p := r.plan(r.request("claude --model opus", "codex"))
	p.Spec.Key += "#" + itoa(n)
	r.attest(p.Key)
	op := drive(t, e, p.Spec)
	if op.State != ops.OpDone {
		t.Fatalf("start %d: %s: %s", n, op.State, op.Reason)
	}
	return p, op
}

// The way back is before the next start. After it undo refuses the changed folders, and neither the new route nor
// the snapshot loses anything.
func TestUndoAfterTheNextStartLosesNothing(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run("the folder is kept "+strconv.FormatBool(keep), func(t *testing.T) {
			r, undo := undoable(t, ops.Retention{})
			p, start, e, done := deleted(t, r)
			defer done()
			old := filepath.Join(p.Inbox, "old")
			if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			op := drive(t, e, control(t, start, route.VerbDelete, 2, func(q *route.ControlRequest) { q.KeepFolder = keep }).Spec)
			if op.State != ops.OpDone {
				t.Fatalf("%s: %s", op.State, op.Reason)
			}
			startedAgain(t, r, e, 2)
			before := []map[string]string{contents(t, p.Folder), contents(t, p.Inbox)}
			if _, err := undo.Undo(context.Background(), ops.UndoRequest{Snapshot: op.ID}); err == nil || !strings.Contains(err.Error(), "nothing was overwritten") {
				t.Fatalf("undo after the next start: %v", err)
			}
			if after := []map[string]string{contents(t, p.Folder), contents(t, p.Inbox)}; len(before[1]) == 0 || !reflect.DeepEqual(after, before) {
				t.Errorf("the new route changed from %v to %v", before, after)
			}
			// Once the new folders are away, the same undo brings the old ones back.
			for _, dir := range []string{p.Folder, p.Inbox} {
				if keep && dir == p.Folder {
					continue
				}
				if err := os.Rename(dir, dir+".new"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := undo.Undo(context.Background(), ops.UndoRequest{Snapshot: op.ID}); err != nil {
				t.Fatalf("undo with free places: %v", err)
			}
			if got := read(t, old); got != "old" {
				t.Errorf("the old inbox has %q", got)
			}
		})
	}
}

// contents are the files under dir by their paths.
func contents(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files[path] = read(t, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// A route deleted, started and deleted again on one day has a snapshot of each
// delete, and undo restores each.
func TestARouteDeletedTwiceOnADayIsUndoneBothTimes(t *testing.T) {
	r, undo := undoable(t, ops.Retention{})
	p, start, e, done := deleted(t, r)
	defer done()
	remove := func(start *ops.Operation, note string) *ops.Operation {
		t.Helper()
		for _, dir := range []string{p.Folder, p.Inbox} {
			if err := os.WriteFile(filepath.Join(dir, "note"), []byte(note), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		op := drive(t, e, control(t, start, route.VerbDelete, 2).Spec)
		if op.State != ops.OpDone {
			t.Fatalf("the %s delete: %s: %s", note, op.State, op.Reason)
		}
		return op
	}
	first := remove(start, "first")
	_, start = startedAgain(t, r, e, 2)
	drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	second := remove(start, "second")
	if route.SnapshotOf(first) == route.SnapshotOf(second) {
		t.Fatalf("both deletes name the snapshot %s", route.SnapshotOf(first))
	}
	for note, op := range map[string]*ops.Operation{"first": first, "second": second} {
		if _, err := undo.Undo(context.Background(), ops.UndoRequest{Snapshot: op.ID}); err != nil {
			t.Fatalf("undo the %s delete: %v", note, err)
		}
		for _, dir := range []string{p.Folder, p.Inbox} {
			if got := read(t, filepath.Join(dir, "note")); got != note {
				t.Fatalf("undo of the %s delete brought back %q", note, got)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A delete journaled with a destination another delete already used keeps that
// path, but never takes the other's snapshot for its own; the next delete
// succeeds.
func TestADeleteDoesNotTakeAnotherDeletesSnapshot(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	p, start, e, done := deleted(t, r)
	defer done()
	taken := filepath.Join(r.repo, ".git", "herdsman", "snapshots", "routes", "harbor-2026-11-09-2")
	journaled := func(start *ops.Operation) ops.Spec {
		c := control(t, start, route.VerbDelete, 2)
		for i := range c.Spec.Steps {
			c.Spec.Steps[i].Spec = strings.ReplaceAll(c.Spec.Steps[i].Spec, c.Snapshot, taken)
		}
		return c.Spec
	}
	op := drive(t, e, journaled(start))
	if op.State != ops.OpDone || route.SnapshotOf(op) != taken {
		t.Fatalf("the first delete: %s: %s (%s)", op.State, op.Reason, route.SnapshotOf(op))
	}
	_, start = startedAgain(t, r, e, 2)
	drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	op = drive(t, e, journaled(start))
	if op.State != ops.OpFailed || !strings.Contains(op.Reason, "another operation") {
		t.Fatalf("over another delete's snapshot: %s: %s", op.State, op.Reason)
	}
	assertKept(t, r, p)
	if op = drive(t, e, control(t, start, route.VerbDelete, 3).Spec); op.State != ops.OpDone {
		t.Fatalf("the next delete: %s: %s", op.State, op.Reason)
	}
}

// What the first start and its verbs left in a kept folder says nothing about
// the next start of the day.
func TestAStartInAKeptFolderDoesItsOwnSteps(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	keep := func(q *route.ControlRequest) { q.KeepFolder = true }
	p, start, e, done := upped(t, r)
	defer done()
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	// The agents are gone without a stop, so the services' records stay too.
	drive(t, e, control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec)
	if op := drive(t, e, control(t, start, route.VerbDelete, 3, keep).Spec); op.State != ops.OpDone {
		t.Fatalf("the delete: %s: %s", op.State, op.Reason)
	}
	r.srv.ForgetRequests()
	_, start = startedAgain(t, r, e, 2)
	texts := func(want string) (n int) {
		for _, q := range r.srv.Requests() {
			if text, _ := q.Params["text"].(string); q.Method == "agent.prompt" && strings.Contains(text, want) {
				n++
			}
		}
		return n
	}
	for _, line := range []string{"herdsman adjutant", "herdsman orchestrator", "fix the login redirect"} {
		if texts(line) != 1 {
			t.Errorf("%q reached %d of the new agents", line, texts(line))
		}
	}
	for _, label := range []string{"courier", "card-watch", "checkpointer"} {
		if pane := r.world.PaneByLabel(label); pane == "" || len(r.world.Inputs(pane)) == 0 {
			t.Errorf("the %s service was not started", label)
		}
	}
	if sent, _ := filepath.Glob(filepath.Join(p.Inbox, p.OrchestratorName, "new", "*.md")); len(sent) != 1 {
		t.Errorf("the handshake was sent %d times", len(sent))
	}
	r.srv.ForgetRequests()
	pause := drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	if got := r.keysSent("esc"); len(got) != 2 {
		t.Errorf("the pause interrupted %v", got)
	}
	record, err := route.ReadControlRecord(p.Folder)
	if err != nil || record.Operation != pause.ID {
		t.Errorf("the last record is %+v %v, not the pause's", record, err)
	}
	drive(t, e, control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec)
	if n := texts("Continue from where you stopped"); n != 2 {
		t.Errorf("%d agents were told to continue", n)
	}
}

// A start journaled by a version that did not name its records' owner keeps
// its records where that version wrote them, so none of its texts goes twice.
func TestAStartOfAnOlderVersionSendsNothingTwice(t *testing.T) {
	r := newRig(t)
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	var sends []int
	for i := range p.Spec.Steps {
		var fields map[string]any
		if err := json.Unmarshal([]byte(p.Spec.Steps[i].Spec), &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "start")
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		p.Spec.Steps[i].Spec = string(raw)
		switch p.Spec.Steps[i].Effect {
		case "route.attach", "route.brief", "route.service", "route.handshake":
			sends = append(sends, i)
		}
	}
	if len(sends) != 7 {
		t.Fatalf("steps that send: %v", sends)
	}
	restart := func() *ops.Operation {
		e, done := r.engine()
		defer done()
		defer func() {
			if v := recover(); v != nil && v != any(crash{}) {
				panic(v)
			}
		}()
		if err := e.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		return drive(t, e, p.Spec)
	}
	for _, i := range sends {
		r.crashOn = "step:" + itoa(i) + ":applied"
		if op := restart(); op != nil {
			t.Fatalf("no crash at step %d: %s", i, op.State)
		}
	}
	if op := restart(); op == nil || op.State != ops.OpDone {
		t.Fatalf("after the crashes: %+v", op)
	}
	sent := 0
	for _, q := range r.srv.Requests() {
		if q.Method == "agent.prompt" {
			sent++
		}
	}
	if sent != 3 {
		t.Fatalf("%d texts were sent, not two start lines and the brief", sent)
	}
	for _, name := range []string{"service-courier", "service-card-watch", "service-checkpointer", "handshake-body.sent"} {
		if _, err := os.Stat(filepath.Join(p.Folder, ".steps", name)); err != nil {
			t.Error(err)
		}
	}
}

func damageOneScratch(t *testing.T, dest string) {
	t.Helper()
	var res ops.Resources
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dest, ops.ResourcesName))), &res); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, res.Scratch[len(res.Scratch)-1].Archive), []byte("damaged"), 0o600); err != nil {
		t.Error(err)
	}
}

func TestADamagedScratchArchiveStopsTheDelete(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	r.onFault = func(point string) {
		if point == "step:1:done" {
			damageOneScratch(t, c.Snapshot)
		}
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("deleted over a damaged archive")
	}
	assertKept(t, r, p)
}

func TestAnInboxChangedAfterTheSnapshotStopsTheDelete(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	r.onFault = func(point string) {
		if point == "step:1:done" {
			if err := os.WriteFile(filepath.Join(p.Inbox, "late"), []byte("x"), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("deleted an inbox the archive does not hold")
	}
	assertKept(t, r, p)
}

func TestAFullSnapshotCapRefusesTheDelete(t *testing.T) {
	r, _ := undoable(t, ops.Retention{Cap: 1})
	p, start, e, done := deleted(t, r)
	defer done()
	op := drive(t, e, control(t, start, route.VerbDelete, 2).Spec)
	if op.State == ops.OpDone || !strings.Contains(op.Reason, "cap") {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	assertKept(t, r, p)
}

// Undo cannot restore a snapshot it has no record of, whatever the folder holds.
func TestASnapshotUndoDoesNotKnowIsNotVerified(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	p, _, _, done := deleted(t, r)
	defer done()
	err := r.recovery.Verify(context.Background(), filepath.Join(r.repo, "unrecorded"), []route.SnapshotTarget{{Path: p.Folder}})
	if err == nil || !strings.Contains(err.Error(), "no record") {
		t.Fatalf("got %v", err)
	}
}

// A crash during the capture leaves no snapshot; the rerun takes it again.
func TestACrashedCaptureIsTakenAgain(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	p, start, _, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	q := route.SnapshotRequest{Route: "harbor", Repo: r.repo, Operation: "01CRASHED", Dest: c.Snapshot, Targets: []string{p.Folder, p.Inbox}, Remove: []string{p.Folder, p.Inbox}}
	if err := os.MkdirAll(c.Snapshot+".partial", 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := r.recovery.Capture(ctx, q); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(c.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := r.recovery.Capture(ctx, q); err != nil {
		t.Fatalf("the second capture: %v", err)
	}
	if _, err := os.Stat(c.Snapshot + ".partial"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := r.recovery.Verify(ctx, c.Snapshot, []route.SnapshotTarget{{Path: p.Folder, Live: p.Folder}, {Path: p.Inbox, Live: p.Inbox}}); err != nil {
		t.Fatal(err)
	}
}

// The ref of an interrupted capture goes. A symbolic one is not a capture's, and
// leads to a branch.
func TestACaptureFollowsNoSymbolicRef(t *testing.T) {
	r, _ := undoable(t, ops.Retention{})
	p, start, _, done := deleted(t, r)
	defer done()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", r.repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	c := control(t, start, route.VerbDelete, 2)
	q := route.SnapshotRequest{Route: "harbor", Repo: r.repo, Operation: "01LINKED", Dest: c.Snapshot, Targets: []string{p.Folder, p.Inbox}, Remove: []string{p.Folder, p.Inbox}}
	ref := snapshot.Ref("route-harbor", q.Operation)
	run("branch", "keep")
	heads := run("for-each-ref", "refs/heads")
	run("symbolic-ref", ref, "refs/heads/keep")
	if err := r.recovery.Capture(context.Background(), q); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Errorf("%v", err)
	}
	if got := run("for-each-ref", "refs/heads"); got != heads {
		t.Errorf("the branches changed from\n%s\nto\n%s", heads, got)
	}
	run("update-ref", "--no-deref", ref, "HEAD")
	if err := r.recovery.Capture(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if got := run("for-each-ref", "refs/herdsman/snapshot/route-harbor/"+q.Operation); got != "" {
		t.Errorf("left %s", got)
	}
}
