package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

// A route delete forgets the route's daemon channel once its inbox is gone.
// Undo of that delete puts the inbox back, so it registers the channel again,
// on either backend: the route is then a stopped route whose resume starts its
// agents under fresh launches (its executions ended with the delete and are
// never restored).

// undone are the snapshots an undo restored. A route delete's snapshot is
// named by the delete's operation id, so a delete that undo reversed leaves
// the route stopped, not deleted.
func (s *routeService) undone() map[string]bool {
	all, err := s.d.ops.List()
	if err != nil {
		return nil
	}
	return ops.UndoneSnapshots(all)
}

// restoreDeletedRoute registers again the channel of the route whose delete
// took the snapshot that undo just restored, and returns what the caller has to
// know when that failed. After any other snapshot nothing is left to do.
func (d *Daemon) restoreDeletedRoute(ctx context.Context, snapshot string) (notes []string) {
	del, err := d.ops.Get(snapshot)
	if err != nil || del.Kind != route.KindDelete {
		d.undoFinished(snapshot)
		return nil
	}
	if err := d.finishRouteUndo(ctx, del); err != nil {
		d.logf("undo: the channel of the route of %s was not registered again: %v", snapshot, err)
		return []string{channelNote(del, err)}
	}
	return nil
}

// undoFinished drops the mark of an undo with nothing left to do. A mark that
// stays can only make a later undo look at the same again.
func (d *Daemon) undoFinished(snapshot string) {
	if err := d.recovery.Finish(snapshot); err != nil {
		d.logf("undo: the mark of an unfinished undo of %s stays: %v", snapshot, err)
	}
}

// finishRouteUndo registers the channel that a delete forgot, once after its
// files are back. It changes the registry and the inbox, so it holds the gate
// that keeps both out of an export's copy, and takes it before regMu as every
// other request does. That cannot lock up: the undo's operation has ended, so
// while this waits for the gate it holds no lock of the journal that an export
// needs, and whoever has regMu never waits for the gate. Both looks, at what is
// left to do and at the inbox, are under regMu, since somebody can have changed
// either during the wait.
func (d *Daemon) finishRouteUndo(ctx context.Context, del *ops.Operation) error {
	if !d.exportGate.TryRLock() { // a caller that left counts only once there is a wait
		release, e := d.enterMutation(ctx)
		if e != nil {
			return e
		}
		defer release()
	} else {
		defer d.exportGate.RUnlock()
	}
	d.regMu.Lock()
	defer d.regMu.Unlock()
	left, err := d.recovery.Unfinished(del.ID)
	if err != nil {
		return err
	}
	if left == nil {
		return d.confirmChannel(del)
	}
	if err := d.restoreChannel(del); err != nil {
		return err
	}
	d.undoFinished(del.ID)
	return nil
}

// errUnconfirmed means that an undo has nothing left to do, and that this
// account's list of routes does not have the channel. Another undo changes
// nothing about that.
var errUnconfirmed = errors.New("could not be confirmed")

// confirmChannel looks for the channel of an undo that somebody else finished. It
// can have been another account with the same repository, which has a list of
// routes of its own, or the channel was removed again since. The two cannot be
// told apart, so nothing is registered here. The caller holds regMu.
func (d *Daemon) confirmChannel(del *ops.Operation) error {
	ch, ok := restorableChannel(del)
	if !ok {
		return nil
	}
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return err
	}
	now, there := rf.Routes[ch.Route]
	if there && filepath.Clean(now.Inbox) == filepath.Clean(ch.Inbox) {
		return nil
	}
	found := "this account has no channel with this name. It was removed again, or another account that uses this repository finished the undo"
	if there {
		found = "the route that has this name now has another inbox, " + now.Inbox
	}
	return fmt.Errorf("the files are back, but the channel of route %s %w: %s", ch.Route, errUnconfirmed, found)
}

// restorableChannel is the channel that a finished delete forgot, when its
// inbox is there and the daemon's.
func restorableChannel(del *ops.Operation) (route.ForgottenChannel, bool) {
	if del.Kind != route.KindDelete || del.State != ops.OpDone {
		return route.ForgottenChannel{}, false
	}
	ch, ok := route.ForgottenChannelOf(del)
	if !ok || !validName(ch.Route) || !filepath.IsAbs(ch.Inbox) {
		return route.ForgottenChannel{}, false
	}
	_, owned := ReadOwner(ch.Inbox)
	return ch, owned
}

// finishUndo repeats only the last part of an earlier undo of the snapshot: the
// tree is back, and its mark says that the route's channel is still to be
// registered. The result is that of the earlier undo, or nil when no tree has
// such a mark; then the snapshot is restored as usual. A tree without the mark
// can be one whose channel somebody removed afterwards.
func (d *Daemon) finishUndo(ctx context.Context, q ops.UndoRequest) (*ops.UndoResult, error) {
	del, err := d.ops.Get(q.Snapshot)
	if err != nil {
		return nil, nil // not an operation's snapshot
	}
	if _, ok := restorableChannel(del); !ok {
		return nil, nil
	}
	earlier, err := d.recovery.Unfinished(q.Snapshot)
	if err != nil || earlier == nil || (q.Target != "" && filepath.Clean(q.Target) != earlier.Target) {
		return nil, err
	}
	return earlier, d.finishRouteUndo(ctx, del)
}

// channelNote tells whoever asked for an undo that a deleted route's channel is
// not registered, although its files are back.
func channelNote(del *ops.Operation, why error) string {
	if errors.Is(why, errUnconfirmed) {
		return why.Error()
	}
	ch, _ := route.ForgottenChannelOf(del)
	reason := why.Error()
	if e, ok := AsAPIError(why); ok {
		reason = e.Message
	}
	return fmt.Sprintf("the files are back, but the channel of route %s was not registered again: %s. Once that is solved, run herdsman undo %s again: it registers the channel and restores nothing twice", ch.Route, reason, del.ID)
}

// restoreChannel registers the channel a finished delete forgot, once undo
// has put its inbox back. Only an inbox the daemon owns comes back as a
// channel: a script-owned TUI inbox was never registered. A name registered
// again since is left alone, and that is an error when it has another inbox. The
// caller holds regMu.
func (d *Daemon) restoreChannel(del *ops.Operation) error {
	ch, ok := restorableChannel(del)
	if !ok {
		return nil
	}
	if e := d.refuseStopping(); e != nil {
		return e
	}
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return err
	}
	if now, taken := rf.Routes[ch.Route]; taken {
		if filepath.Clean(now.Inbox) == filepath.Clean(ch.Inbox) {
			return nil
		}
		return Errf("already_exists", "another route has this name, with the inbox %s", now.Inbox)
	}
	if e := d.nameTaken(rf, ch.Route, ""); e != nil {
		return e
	}
	rf.Routes[ch.Route] = RouteEntry{Inbox: ch.Inbox, Repo: ch.Repo, HerdrSocket: ch.HerdrSocket, Created: d.now().Unix()}
	if e := roomFor(d.withPending(rf)); e != nil {
		return e
	}
	if err := d.writeRoutes(rf); err != nil {
		return err
	}
	d.openRoute(ch.Route, rf.Routes[ch.Route])
	d.logf("route %s: its channel is registered again at %s, which undo restored", ch.Route, ch.Inbox)
	return nil
}
