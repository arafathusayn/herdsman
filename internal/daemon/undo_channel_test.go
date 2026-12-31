package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/routesfile"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// accountFiles is what an export copies of the registry and of the inbox that
// an undo put back: routes.json, and every path of the inbox with its size.
func accountFiles(t *testing.T, h *harness, inbox string) []string {
	t.Helper()
	b, err := os.ReadFile(routesPath(h))
	if err != nil {
		t.Fatal(err)
	}
	return append(tree(t, inbox), string(b))
}

// heldExport starts an export and returns once it stands at its barrier.
// release lets it go on, and waits for it.
func heldExport(t *testing.T, h *harness, entered <-chan struct{}, let chan<- struct{}) (release func()) {
	t.Helper()
	done := make(chan error, 1)
	dest := filepath.Join(t.TempDir(), "export")
	go func() {
		_, err := dialOps(t, h.ph).Export(context.Background(), &daemonv1.ExportRequest{Dest: dest})
		done <- err
	}()
	<-entered
	return func() {
		t.Helper()
		let <- struct{}{}
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

type undone struct {
	res *daemonv1.UndoResponse
	err error
}

func undoLater(ctx context.Context, t *testing.T, h *harness, snapshot string) chan undone {
	sdk, got := dialOps(t, h.ph), make(chan undone, 1)
	go func() {
		res, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
		got <- undone{res, err}
	}()
	return got
}

// waitsForTheExport fails when the undo ends, or the account changes, before
// the export is over.
func waitsForTheExport(t *testing.T, h *harness, inbox string, before []string, got chan undone) {
	t.Helper()
	select {
	case u := <-got:
		t.Errorf("the undo ended during the export: %+v %v", u.res, u.err)
		got <- u // for the caller
	case <-time.After(300 * time.Millisecond):
	}
	if h.d.regMu.TryLock() {
		h.d.regMu.Unlock()
	} else {
		t.Error("the undo holds the registry while it waits for the export")
	}
	if after := accountFiles(t, h, inbox); !slices.Equal(before, after) {
		t.Errorf("the account changed during the export:\n%.600q\nbefore:\n%.600q", after, before)
	}
}

// notRegistered undoes a route delete without room for the channel, frees the
// room, and returns the inbox and the response of the undo.
func notRegistered(t *testing.T, h *harness, snapshot string) (inbox string, first *daemonv1.UndoResponse) {
	t.Helper()
	ctx := context.Background()
	fillRoutes(t, h, nil, routesfile.MaxWrite)
	first, err := dialOps(t, h.ph).Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil || len(first.GetNotes()) == 0 {
		t.Fatalf("%+v %v", first, err)
	}
	if err := h.client().RemoveRoute(ctx, "filler"); err != nil {
		t.Fatal(err)
	}
	return deletedInbox(t, h, snapshot), first
}

func deletedInbox(t *testing.T, h *harness, snapshot string) string {
	t.Helper()
	del, err := h.d.ops.Get(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ch, ok := restorableChannel(del)
	if !ok {
		t.Fatalf("%+v", del)
	}
	return ch.Inbox
}

// A repeated undo changes the registry and the inbox, so it waits for an
// export, as every other change of them does. Then it registers the channel
// once, and restores no second tree.
func TestARepeatedUndoWaitsForAnExport(t *testing.T) {
	h, snapshot, folder := deletedCoreRoute(t)
	entered, let, _ := holdExports(h)
	inbox, first := notRegistered(t, h, snapshot)
	trees, before := siblings(t, folder), accountFiles(t, h, inbox)
	release := heldExport(t, h, entered, let)
	got := undoLater(context.Background(), t, h, snapshot)
	waitsForTheExport(t, h, inbox, before, got)
	release()
	u := <-got
	if u.err != nil || u.res.GetOperationId() != first.GetOperationId() || len(u.res.GetNotes()) != 0 {
		t.Fatalf("%+v %v", u.res, u.err)
	}
	if _, e := h.d.route("harbor"); e != nil {
		t.Fatalf("the route is not served: %v", e)
	}
	if after := siblings(t, folder); !slices.Equal(trees, after) {
		t.Fatalf("a second tree was restored: %v, before %v", after, trees)
	}
}

// An export can begin between the end of a first undo's operation and the
// registration of its channel.
func TestAFirstUndoRegistersNothingDuringAnExport(t *testing.T) {
	h, snapshot, _ := deletedCoreRoute(t)
	entered, let, _ := holdExports(h)
	h.stop()
	inbox := make(chan string, 1)
	var before []string
	var release func()
	h.cfg.Crash = func(p string) {
		if p == "undo.restored" {
			at := deletedInbox(t, h, snapshot)
			before, release = accountFiles(t, h, at), heldExport(t, h, entered, let)
			inbox <- at
		}
	}
	h.start()
	got := undoLater(context.Background(), t, h, snapshot)
	var at string
	select {
	case at = <-inbox:
	case <-time.After(testWait):
		t.Fatal("the undo did not get to the registration")
	}
	waitsForTheExport(t, h, at, before, got)
	release()
	if u := <-got; u.err != nil || len(u.res.GetNotes()) != 0 {
		t.Fatalf("%+v %v", u.res, u.err)
	}
	if _, e := h.d.route("harbor"); e != nil {
		t.Fatalf("the route is not served: %v", e)
	}
}

// Whoever waits for an export to end can leave, and the daemon can stop
// meanwhile. The registration is then still to be done.
func TestAnUndoThatWaitsForAnExportEndsWithItsCallerAndWithAStop(t *testing.T) {
	h, snapshot, _ := deletedCoreRoute(t)
	entered, let, _ := holdExports(h)
	inbox, first := notRegistered(t, h, snapshot)
	before := accountFiles(t, h, inbox)
	_ = heldExport(t, h, entered, let) // the stop can cut its answer off
	gone, leave := context.WithCancel(context.Background())
	leave()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		if _, err := h.d.finishUndo(gone, ops.UndoRequest{Snapshot: snapshot}); err == nil || !strings.Contains(err.Error(), "an export is running") {
			t.Errorf("without its caller: %v", err)
		}
	}()
	endsSoon(t, "the undo without its caller", ended)
	got := undoLater(context.Background(), t, h, snapshot)
	waitsForTheExport(t, h, inbox, before, got)
	stopped := make(chan struct{})
	go func() { defer close(stopped); h.d.Stop("test") }()
	select {
	case u := <-got:
		if u.err == nil || !strings.Contains(u.err.Error(), "the daemon is stopping") {
			t.Errorf("at the stop: %+v %v", u.res, u.err)
		}
	case <-time.After(testWait):
		t.Error("the undo still waits for the export after the stop began")
	}
	let <- struct{}{}
	endsSoon(t, "the stop", stopped)
	h.stop() // it waits for the end of Serve too
	if after := accountFiles(t, h, inbox); !slices.Equal(before, after) {
		t.Fatalf("the account changed: %.600q", after)
	}
	h.start()
	res, err := dialOps(t, h.ph).Undo(context.Background(), &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil || res.GetOperationId() != first.GetOperationId() {
		t.Fatalf("after the next start: %+v %v", res, err)
	}
	if _, e := h.d.route("harbor"); e != nil {
		t.Fatalf("the route is not served: %v", e)
	}
}

// A channel that somebody removed after the undo stays removed: the undo had
// ended, and its tree alone does not say that anything is left to do.
func TestAChannelRemovedAfterItsUndoIsNotRegisteredAgain(t *testing.T) {
	h, snapshot, folder := deletedCoreRoute(t)
	ctx, sdk := context.Background(), dialOps(t, h.ph)
	if _, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot}); err != nil {
		t.Fatal(err)
	}
	if err := h.client().RemoveRoute(ctx, "harbor"); err != nil {
		t.Fatal(err)
	}
	inbox := deletedInbox(t, h, snapshot)
	trees, before := siblings(t, folder), accountFiles(t, h, inbox)
	if res, err := h.d.finishUndo(ctx, ops.UndoRequest{Snapshot: snapshot}); res != nil || err != nil {
		t.Fatalf("%+v %v", res, err)
	}
	// It is an ordinary undo then, and its place beside the first tree is taken.
	if res, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot}); err == nil {
		t.Fatalf("%+v %v", res, err)
	}
	if after := accountFiles(t, h, inbox); !slices.Equal(before, after) {
		t.Fatalf("the account changed: %.600q", after)
	}
	if after := siblings(t, folder); !slices.Equal(trees, after) {
		t.Fatalf("the trees changed: %v, before %v", after, trees)
	}
}

// A daemon that ends between the undo and the registration leaves the mark of
// an unfinished undo in the tree, so the next undo finishes that one.
func TestAnUndoCutOffBeforeItsChannelIsFinishedByTheNext(t *testing.T) {
	h, snapshot, folder := deletedCoreRoute(t)
	ctx := context.Background()
	first, err := h.d.recovery.Undo(ctx, ops.UndoRequest{Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	h.stop()
	h.start()
	trees := siblings(t, folder)
	res, err := dialOps(t, h.ph).Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil || res.GetOperationId() != first.Op.ID {
		t.Fatalf("%+v %v", res, err)
	}
	if _, e := h.d.route("harbor"); e != nil {
		t.Fatalf("the route is not served: %v", e)
	}
	if after := siblings(t, folder); !slices.Equal(trees, after) {
		t.Fatalf("the trees changed: %v, before %v", after, trees)
	}
}

// The channel of a route is one, however many trees an undo made: once it is
// registered, no earlier tree says that it is still to be done.
func TestAnUndoElsewhereFinishesTheEarlierOne(t *testing.T) {
	h, snapshot, _ := deletedCoreRoute(t)
	notRegistered(t, h, snapshot)
	ctx := context.Background()
	if _, err := dialOps(t, h.ph).Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot, Target: filepath.Join(t.TempDir(), "elsewhere")}); err != nil {
		t.Fatal(err)
	}
	if _, e := h.d.route("harbor"); e != nil {
		t.Fatalf("the route is not served: %v", e)
	}
	if undo, err := h.d.recovery.Unfinished(snapshot); undo != nil || err != nil {
		t.Fatalf("%+v %v", undo, err)
	}
}

// Nothing follows the tree of any other snapshot, so its undo leaves no mark.
func TestAnOrdinaryUndoLeavesNothingToFinish(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, worktree := linkedTree(t)
	op, err := h.d.recovery.Snapshot(ctx, ops.SnapshotRequest{Task: "t1", Worktree: worktree})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dialOps(t, h.ph).Undo(ctx, &daemonv1.UndoRequest{Snapshot: op.ID}); err != nil {
		t.Fatal(err)
	}
	if undo, err := h.d.recovery.Unfinished(op.ID); undo != nil || err != nil {
		t.Fatalf("%+v %v", undo, err)
	}
}

// lateRepeat is a repeated undo that has seen the mark of an unfinished one and
// waits for the registry. Before it goes on, other does what somebody else did
// meanwhile, and the mark is gone.
func lateRepeat(t *testing.T, h *harness, snapshot string, other func()) error {
	t.Helper()
	h.d.regMu.Lock()
	late := make(chan error, 1)
	go func() {
		_, err := h.d.finishUndo(context.Background(), ops.UndoRequest{Snapshot: snapshot})
		late <- err
	}()
	time.Sleep(200 * time.Millisecond) // it has looked, and waits for the registry
	undo, err := h.d.recovery.Unfinished(snapshot)
	if err != nil || undo == nil {
		t.Fatalf("%v %v", undo, err)
	}
	other()
	if err := h.d.recovery.Finish(snapshot); err != nil { // as the other repeat does
		t.Fatal(err)
	}
	h.d.regMu.Unlock()
	return <-late
}

// wantUnconfirmed checks what is said when the mark is gone and this account has
// no such channel. Another undo would not help, so the text promises none.
func wantUnconfirmed(t *testing.T, text string) {
	t.Helper()
	for _, part := range []string{"harbor", "the files are back", "could not be confirmed"} {
		if !strings.Contains(text, part) {
			t.Errorf("%q does not say %q", text, part)
		}
	}
	if strings.Contains(text, "herdsman undo") {
		t.Errorf("%q promises something of another undo", text)
	}
}

// Two repeats at once: the later one finds nothing left to do. When somebody has
// removed the channel between them, it says that there is none, and does not
// make it again.
func TestALateRepeatOfAnUndoDoesNotRegisterARemovedChannel(t *testing.T) {
	h, snapshot, _ := deletedCoreRoute(t)
	_, _ = notRegistered(t, h, snapshot)
	err := lateRepeat(t, h, snapshot, func() {})
	if err == nil {
		t.Fatal("the undo says that it worked, and there is no channel")
	}
	wantUnconfirmed(t, err.Error())
	if e, ok := h.d.routeEntry("harbor"); ok {
		t.Fatalf("the removed channel is registered again: %+v", e)
	}
}

// The other repeat has registered the channel, or another route took its name.
func TestALateRepeatOfAnUndoLooksForItsOwnChannel(t *testing.T) {
	for name, own := range map[string]bool{"registered": true, "another inbox": false} {
		t.Run(name, func(t *testing.T) {
			h, snapshot, _ := deletedCoreRoute(t)
			inbox, _ := notRegistered(t, h, snapshot)
			entry := RouteEntry{Inbox: inbox + "/", Repo: "repo"}
			if !own {
				entry.Inbox = inbox + "-other"
			}
			err := lateRepeat(t, h, snapshot, func() {
				rf, err := ReadRoutes(h.ph)
				if err != nil {
					t.Fatal(err)
				}
				rf.Routes["harbor"] = entry
				if err := h.d.writeRoutes(rf); err != nil {
					t.Fatal(err)
				}
			})
			if own {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), entry.Inbox) {
				t.Fatalf("%v does not name the other inbox", err)
			}
			wantUnconfirmed(t, err.Error())
		})
	}
}

// A second account that shares the repository can take the mark of a first undo
// before this one has registered its channel.
func TestAFirstUndoWhoseMarkIsGoneSaysSo(t *testing.T) {
	h, snapshot, _ := deletedCoreRoute(t)
	h.stop()
	h.cfg.Crash = func(p string) {
		if p == "undo.restored" {
			if err := h.d.recovery.Finish(snapshot); err != nil {
				t.Error(err)
			}
		}
	}
	h.start()
	res, err := dialOps(t, h.ph).Undo(context.Background(), &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil || len(res.GetNotes()) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	wantUnconfirmed(t, res.GetNotes()[0])
	if e, ok := h.d.routeEntry("harbor"); ok {
		t.Fatalf("the channel is registered: %+v", e)
	}
}

// A name that another inbox has by now is left alone, and the caller is told.
func TestAnUndoWhoseRouteNameIsTakenSaysSo(t *testing.T) {
	h, snapshot, folder := deletedCoreRoute(t)
	ctx, sdk := context.Background(), dialOps(t, h.ph)
	other, err := h.client().CreateRoute(ctx, CreateRequest{Repo: "repo", Route: "harbor"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil || !slices.ContainsFunc(first.GetNotes(), func(n string) bool {
		return strings.Contains(n, other.Inbox) && strings.Contains(n, "herdsman undo "+snapshot)
	}) {
		t.Fatalf("%+v %v", first, err)
	}
	trees := siblings(t, folder)
	if res, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot}); err == nil || !strings.Contains(err.Error(), other.Inbox) {
		t.Fatalf("again: %+v %v", res, err)
	}
	if e, _ := h.d.routeEntry("harbor"); e.Inbox != other.Inbox {
		t.Fatalf("the other route: %+v", e)
	}
	if err := h.client().RemoveRoute(ctx, "harbor"); err != nil {
		t.Fatal(err)
	}
	last, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if r := last.GetRoute(); first.GetRoute().GetName() == "" || r.GetName() != first.GetRoute().GetName() || r.GetFolder() != first.GetRoute().GetFolder() || r.GetInbox() != deletedInbox(t, h, snapshot) {
		t.Errorf("the undo names %v, and first %v", r, first.GetRoute())
	}
	if e, _ := h.d.routeEntry("harbor"); e.Inbox != deletedInbox(t, h, snapshot) {
		t.Fatalf("%+v", e)
	}
	if after := siblings(t, folder); !slices.Equal(trees, after) {
		t.Fatalf("the trees changed: %v, before %v", after, trees)
	}
}
