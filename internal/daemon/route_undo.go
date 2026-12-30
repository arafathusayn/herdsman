package daemon

import (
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
// took the snapshot undo just restored, and returns what the caller has to know
// when that failed. Any other snapshot changes nothing.
func (d *Daemon) restoreDeletedRoute(snapshot string) (notes []string) {
	del, err := d.ops.Get(snapshot)
	if err != nil {
		return nil // not an operation's snapshot
	}
	if err := d.restoreChannel(del); err != nil {
		d.logf("undo: the channel of the route of %s was not registered again: %v", snapshot, err)
		return []string{channelNote(del, err)}
	}
	return nil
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
// tree is back, and the channel of its route could not be registered. The
// result is that of the earlier undo, or nil when nothing like that is left
// over; then the snapshot is restored as usual.
func (d *Daemon) finishUndo(q ops.UndoRequest) (*ops.UndoResult, error) {
	del, err := d.ops.Get(q.Snapshot)
	if err != nil {
		return nil, nil // not an operation's snapshot
	}
	ch, ok := restorableChannel(del)
	if !ok {
		return nil, nil
	}
	if _, registered := d.routeEntry(ch.Route); registered {
		return nil, nil
	}
	earlier, err := d.recovery.Restored(q.Snapshot)
	if err != nil || earlier == nil || !exists(earlier.Target) || (q.Target != "" && filepath.Clean(q.Target) != earlier.Target) {
		return nil, err
	}
	return earlier, d.restoreChannel(del)
}

// channelNote tells whoever asked for an undo that a deleted route's channel is
// not registered, although its files are back.
func channelNote(del *ops.Operation, why error) string {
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
// again since, at any inbox, is left alone.
func (d *Daemon) restoreChannel(del *ops.Operation) error {
	ch, ok := restorableChannel(del)
	if !ok {
		return nil
	}
	d.regMu.Lock()
	if e := d.refuseStopping(); e != nil {
		d.regMu.Unlock()
		return e
	}
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		d.regMu.Unlock()
		return err
	}
	if _, taken := rf.Routes[ch.Route]; taken {
		d.regMu.Unlock()
		return nil
	}
	if e := d.nameTaken(rf, ch.Route, ""); e != nil {
		d.regMu.Unlock()
		return e
	}
	rf.Routes[ch.Route] = RouteEntry{Inbox: ch.Inbox, Repo: ch.Repo, HerdrSocket: ch.HerdrSocket, Created: d.now().Unix()}
	if e := roomFor(d.withPending(rf)); e != nil {
		d.regMu.Unlock()
		return e
	}
	if err := d.writeRoutes(rf); err != nil {
		d.regMu.Unlock()
		return err
	}
	d.openRoute(ch.Route, rf.Routes[ch.Route])
	d.regMu.Unlock()
	d.logf("route %s: its channel is registered again at %s, which undo restored", ch.Route, ch.Inbox)
	return nil
}
