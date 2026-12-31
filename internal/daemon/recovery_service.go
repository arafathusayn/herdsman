package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/statedir"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// sweepEvery is how often expired snapshots are pruned.
var sweepEvery = time.Hour

// mutationPoll is how often a mutating request retries the export gate.
const mutationPoll = 10 * time.Millisecond

// messageCallsOutsideTheGate are the MessageService calls an export does not
// hold: reads, the long-lived Wait, Shutdown, and ResolveOperation, which the
// journal's account lock already holds, and ResumeGoal, which only raises an
// event. Any other call of the service is held,
// so a new writer is covered without being listed. A held call must not wait
// on a journal lock, or it and the export wait for each other.
var messageCallsOutsideTheGate = map[string]bool{
	"Hello": true, "Health": true, "Shutdown": true, "ListRoutes": true, "Status": true, "GetSetup": true,
	"Authority": true, "DaemonStatus": true, "ListOperations": true, "GetOperation": true,
	"ResolveOperation": true, "Wait": true, "ResumeGoal": true,
}

// heldDuringExport reports whether an RPC path changes route or registry
// state outside the journal.
func heldDuringExport(rpcPath string) bool {
	name, ok := strings.CutPrefix(rpcPath, rpc.BasePath+daemonv1.MessageServiceName+"/")
	return ok && !messageCallsOutsideTheGate[name]
}

// enterMutation admits a request that changes route or registry state, or
// gives up with the caller or when the daemon stops. A waiting export takes the
// gate ahead of new requests.
func (d *Daemon) enterMutation(ctx context.Context) (func(), *APIError) {
	gaveUp := Errf("busy", "an export is running and this request gave up waiting; retry")
	for !d.exportGate.TryRLock() {
		select {
		case <-ctx.Done():
			return nil, gaveUp
		case <-d.stopping:
			return nil, d.refuseStopping()
		case <-time.After(mutationPoll):
		}
	}
	if ctx.Err() != nil {
		d.exportGate.RUnlock()
		return nil, gaveUp
	}
	return d.exportGate.RUnlock, nil
}

// quiesce holds back every writer outside the journal for an export.
func (d *Daemon) quiesce() func() {
	d.exportGate.Lock()
	d.waitingGate.Lock()
	return func() {
		d.waitingGate.Unlock()
		d.exportGate.Unlock()
	}
}

// recoveryContext outlives the request: a client that goes away must not stop
// an undo or an export halfway. The daemon keeps its database open until done
// is called.
func (d *Daemon) recoveryContext() (ctx context.Context, done func(), e *APIError) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.opsCtx == nil || d.upgrading {
		return nil, nil, Errf("failed_precondition", "the daemon is not accepting operations now")
	}
	d.bg.Add(1)
	return d.opsCtx, d.bg.Done, nil
}

func recoveryError(err error) *APIError {
	if errors.Is(err, ops.ErrNotFound) {
		return Errf("not_found", "%v", err)
	}
	if e, ok := AsAPIError(err); ok {
		return e
	}
	return Errf("failed_precondition", "%v", err)
}

// opsService is the daemon's OpsService.
type opsService struct{ d *Daemon }

// admit refuses a change in inspect mode and gives the change a context that
// outlives the call. The change calls done when it ends.
func (s *opsService) admit(ctx context.Context) (run context.Context, done func(), err error) {
	if s.d.cfg.Inspect {
		return nil, nil, rpcFailure(ctx, Errf("failed_precondition", "this daemon runs in inspect mode and changes nothing"))
	}
	run, done, e := s.d.recoveryContext()
	if e != nil {
		return nil, nil, rpcFailure(ctx, e)
	}
	return run, done, nil
}

// untilEither returns the caller's context, which also ends with the daemon's
// work. A change that is not in the journal yet runs on it: nobody expects it
// once the caller has gone, and a daemon that stops must not wait for its turn.
func untilEither(caller, run context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(caller)
	stop := context.AfterFunc(run, cancel)
	return ctx, func() { stop(); cancel() }
}

// Undo restores a snapshot.
func (s *opsService) Undo(ctx context.Context, q *daemonv1.UndoRequest) (*daemonv1.UndoResponse, error) {
	run, done, err := s.admit(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	request := ops.UndoRequest{Snapshot: q.GetSnapshot(), Target: q.GetTarget()}
	res, err := s.d.finishUndo(ctx, request)
	if err != nil {
		return nil, rpcFailure(ctx, recoveryError(err))
	}
	if res != nil {
		return s.undone(q.GetSnapshot(), res), nil
	}
	caller, stop := untilEither(ctx, run)
	defer stop()
	if res, err = s.d.recovery.UndoFor(caller, run, request); err != nil {
		return nil, rpcFailure(ctx, recoveryError(err))
	}
	// The tree is back whatever this says, so a failure here is not the undo's.
	if err := RecordRestoredTree(run, s.d.recovery, q.GetSnapshot(), res); err != nil && s.d.cfg.Log != nil {
		s.d.cfg.Log("undo: the task record of " + res.Target + " was not written back: " + err.Error())
	}
	s.d.crash("undo.restored")
	// The undo of a route delete brings the route back stopped, with the
	// daemon channel its delete forgot.
	res.Notes = append(res.Notes, s.d.restoreDeletedRoute(ctx, q.GetSnapshot())...)
	return s.undone(q.GetSnapshot(), res), nil
}

// undone is the answer of an undo. It names the route of a delete only when the route is stopped
// now: after a later delete, the undo of an earlier one brings files back and not the route.
func (s *opsService) undone(snapshot string, res *ops.UndoResult) *daemonv1.UndoResponse {
	answer := undoResponse(res)
	del, err := s.d.ops.Get(snapshot)
	if err != nil {
		return answer
	}
	r, ok := route.DeletedRouteOf(del)
	if !ok {
		return answer
	}
	routes := &routeService{d: s.d}
	starts, err := routes.starts(route.UpKey(r.Repo, r.Name))
	if err != nil || len(starts) == 0 || starts[len(starts)-1].ID != r.Start {
		return answer
	}
	verbs, err := routes.controlOps(r.Repo, r.Name, r.Start)
	if err == nil && route.ControlStateUndone(verbs, routes.undone()) == route.ControlStopped {
		answer.Route = &daemonv1.RestoredRoute{Name: r.Name, Folder: r.Folder, Inbox: r.Inbox}
	}
	return answer
}

func undoResponse(res *ops.UndoResult) *daemonv1.UndoResponse {
	return &daemonv1.UndoResponse{OperationId: res.Op.ID, Target: res.Target, Original: res.Original, Notes: res.Notes}
}

// Export copies the account to a new folder.
func (s *opsService) Export(ctx context.Context, q *daemonv1.ExportRequest) (*daemonv1.ExportResponse, error) {
	run, done, err := s.admit(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	caller, stop := untilEither(ctx, run)
	defer stop()
	op, err := s.d.recovery.ExportFor(caller, run, q.GetDest(), q.GetLeaveOut()...)
	if err != nil {
		return nil, rpcFailure(ctx, recoveryError(err))
	}
	lost, err := ops.ExportLost(q.GetDest())
	var not []ops.NotExported
	if err == nil {
		not, err = ops.ExportNotExported(q.GetDest())
	}
	if err != nil {
		return nil, rpcFailure(ctx, recoveryError(fmt.Errorf("the account was exported, but the export cannot be read back: %w", err)))
	}
	resp := &daemonv1.ExportResponse{OperationId: op.ID, Dest: q.GetDest(), RepositoriesChecked: true}
	for _, s := range lost {
		resp.LostSnapshots = append(resp.LostSnapshots, &daemonv1.LostSnapshot{Id: s.ID, Task: s.Task, Folder: s.Folder})
	}
	for _, r := range not {
		resp.RepositoriesNotExported = append(resp.RepositoriesNotExported, &daemonv1.RepositoryNotExported{Snapshot: r.Snapshot, Task: r.Task, Folder: r.Folder, Problem: r.Problem})
	}
	return resp, nil
}

// Import rebuilds an account in another state directory: this daemon's own
// is in use by this daemon.
func (s *opsService) Import(ctx context.Context, q *daemonv1.ImportRequest) (*daemonv1.ImportResponse, error) {
	run, done, err := s.admit(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	target := q.GetStateDir()
	if target == "" {
		return nil, rpc.Errorf(rpc.InvalidArgument, "the request names no state directory")
	}
	if rel, err := filepath.Rel(s.d.cfg.PrivateHome, target); err == nil && filepath.IsLocal(rel) {
		return nil, rpc.Errorf(rpc.InvalidArgument, "%s is inside this daemon's own state directory", target)
	}
	if err := ops.Import(run, q.GetSource(), target); err != nil {
		return nil, rpcFailure(ctx, recoveryError(err))
	}
	return &daemonv1.ImportResponse{StateDir: target}, nil
}

// Records lists the account's records and snapshots.
func (s *opsService) Records(ctx context.Context, _ *daemonv1.RecordsRequest) (*daemonv1.RecordsResponse, error) {
	var recs []store.Record
	err := s.d.ops.Read(func(c store.Conn) error {
		var err error
		recs, err = store.AccountRecords(c)
		return err
	})
	if err != nil {
		return nil, rpcFailure(ctx, Errf("internal", "records: %v", err))
	}
	list, err := s.d.recovery.Snapshots()
	if err != nil {
		return nil, rpcFailure(ctx, Errf("internal", "snapshots: %v", err))
	}
	res := &daemonv1.RecordsResponse{Digest: store.Digest(recs)}
	for _, r := range recs {
		res.Records = append(res.Records, &daemonv1.AccountRecord{Kind: r.Kind, Id: r.ID, Fields: r.Fields})
	}
	for _, snap := range list {
		res.Snapshots = append(res.Snapshots, &daemonv1.SnapshotInfo{Id: snap.ID, Task: snap.Task, Size: snap.Size, Created: snap.Created})
	}
	return res, nil
}

// configuredRetention reads [retention] from the user file. The daemon serves
// the whole account, so a repository's own file has no say. An empty userDir is
// the standard folder.
func configuredRetention(userDir string, environ []string) func() (ops.Retention, error) {
	return func() (ops.Retention, error) {
		result, err := config.Load(config.Options{UserDir: userDir, Environ: environ})
		if err != nil {
			return ops.Retention{}, err
		}
		section := result.Config.GetRetention()
		return ops.ParseRetention(section.GetUndo(), section.GetCap())
	}
}

// sweep prunes expired snapshots; a failure waits for the next round.
func (d *Daemon) sweep(ctx context.Context) {
	if _, err := d.recovery.Sweep(ctx); err != nil && !errors.Is(err, context.Canceled) {
		d.logf("retention: %v", err)
	}
}

// sweepLater arms the next sweep. A timer rather than a loop, so no goroutine
// waits between rounds.
func (d *Daemon) sweepLater(ctx context.Context) {
	time.AfterFunc(sweepEvery, func() {
		d.mu.Lock()
		if d.upgrading || ctx.Err() != nil {
			d.mu.Unlock()
			return
		}
		d.bg.Add(1)
		d.mu.Unlock()
		defer d.bg.Done()
		d.sweep(ctx)
		d.sweepLater(ctx)
	})
}

// ImportAccount rebuilds an account in this process, for `herdsman import`:
// its state directory must not have a daemon yet, so nothing can serve it.
// An empty state means the one this account would use.
func ImportAccount(ctx context.Context, source, state string) (string, error) {
	if state == "" {
		dir, err := statedir.Resolve("", os.Getenv)
		if err != nil {
			return "", err
		}
		state = dir.Root
	}
	if err := ops.Import(ctx, source, state); err != nil {
		return "", err
	}
	return state, nil
}
