package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// A route on herdr-core carries its pair through the daemon's channel: the
// route is registered as a daemon-owned inbox, so the pair's messages flow
// through the approved-pair channel and the durable outbox as they do on the
// TUI's daemon path. What changes is who a caller is: a party is the
// execution its process belongs to (spec section 6), and its registry
// identity is that execution's. A replaced execution is another identity, so
// its stale binding fails; a change of view moves nothing in it.

// channelOnCore reports whether a route's channel serves herdr-core
// executions: its recorded executions are on core.
func (d *Daemon) channelOnCore(name string) bool {
	e, ok := d.routeEntry(name)
	return ok && d.routeOnCore(e.Repo, name)
}

// coreCaller is the registry identity of the caller of a core route's channel:
// the execution of this route its process belongs to, walked by process
// evidence. Anything the request carries is a hint for messages only.
func (d *Daemon) coreCaller(ctx context.Context, rt *Route) (inbox.Identity, *APIError) {
	c := d.coreRT()
	if c == nil {
		return inbox.Identity{}, Errf("identity_unavailable", "this daemon runs no herdr-core backend")
	}
	conn, ok := ctx.Value(connKey{}).(syscall.Conn)
	if !ok {
		return inbox.Identity{}, Errf("unauthorized", "the request's connection has no peer to identify")
	}
	peer, err := sys.PeerCredentials(conn)
	if err != nil {
		return inbox.Identity{}, Errf("unauthorized", "read the caller's credentials: %v", err)
	}
	return d.coreCallerOf(ctx, rt.name, peer.PID)
}

// coreCallerOf is coreCaller for a known peer process.
func (d *Daemon) coreCallerOf(ctx context.Context, name string, pid int) (inbox.Identity, *APIError) {
	c := d.coreRT()
	if c == nil {
		return inbox.Identity{}, Errf("identity_unavailable", "this daemon runs no herdr-core backend")
	}
	entry, _ := d.routeEntry(name)
	e, ok := c.callerExecution(ctx, pid)
	if !ok {
		return inbox.Identity{}, Errf("unauthorized", "the caller's process belongs to no registered execution; a shell at an agent's address is not the agent")
	}
	if e.Repo != entry.Repo || e.Route != name {
		return inbox.Identity{}, Errf("wrong_route", "the caller is an execution of route %s, not of %s", e.Route, name)
	}
	return inbox.ExecutionIdentity(e.HarnessKind, e.ID), nil
}

// executionReplaced reports whether an execution no longer runs: its record
// says it was stopped, replaced, lost or finished, or it is unknown.
func (d *Daemon) executionReplaced(id string) bool {
	ended, unknown := d.executionEnded(id)
	return ended || unknown
}

// executionEnded reports whether the record of an execution says that it no
// longer runs, and whether it has none. Both are false when the records cannot
// be read.
func (d *Daemon) executionEnded(id string) (ended, unknown bool) {
	c := d.coreRT()
	if c == nil {
		return false, false
	}
	all, err := c.records.List(context.Background(), "", "")
	if err != nil {
		return false, false
	}
	for _, e := range all {
		if e.ID != id {
			continue
		}
		if e.Desired != runtime.DesiredRunning {
			return true, false
		}
		switch e.Observation.Process {
		case runtime.ProcessLost, runtime.ProcessReplaced, runtime.ProcessFinished:
			return true, false
		}
		return false, false
	}
	return false, true
}

// enrollExecution enrolls an execution under a party name. The name stays the
// agent's across its executions: when the execution bound to it was replaced,
// the new one is the name's next generation, or the given one if that is later,
// and the pair waits for approval again; a name bound to a running execution is
// never taken. The enrollments before it stay.
func (r *Route) enrollExecution(name, role string, id inbox.Identity, generation int, state func(string) (ended, unknown bool)) (string, *APIError) {
	if _, ok := inbox.ExecutionOf(id); !ok {
		return "", Errf("bad_request", "not an execution's identity")
	}
	all, err := r.root().Enrollments(name)
	if err != nil {
		return "", Errf("internal", "the enrollments of %s: %v", name, err)
	}
	replaced := func(old string) bool {
		ended, unknown := state(old)
		return ended || unknown
	}
	q := newParty{name: name, role: role, id: id, generation: generation, ended: func(o inbox.Identity) bool {
		old, ok := inbox.ExecutionOf(o)
		return ok && replaced(old)
	}}
	if n := len(all); n > 0 {
		newest := all[n-1]
		if newest.Identity.Same(id) {
			q.generation = 0
		} else {
			old, ok := inbox.ExecutionOf(newest.Identity)
			if !ok || !replaced(old) {
				return "", Errf("name_retired", "name %s is bound to execution %s, which still runs", name, old)
			}
			q.generation = max(generation, newest.Generation+1)
			if e := r.dropEndedClaim(name, id); e != nil {
				return "", e
			}
		}
	} else if old, ok := r.approvedExecution(name); ok {
		// A version without generations removed the record before it wrote the
		// next one. The approved pair still tells whose claim is left; no
		// enrollment vouches for it, so its execution must be known to have
		// ended.
		if ended, _ := state(old); ended {
			if e := r.dropEndedClaim(name, id); e != nil {
				return "", e
			}
		}
	}
	return r.enrollParty(q)
}

// approvedExecution is the execution that the approved pair binds to a name.
func (r *Route) approvedExecution(name string) (string, bool) {
	b, _ := r.registryBytes("peers.approved")
	for _, e := range rawRegistry(b) {
		if e.K == name {
			return inbox.ExecutionOf(entryIdentity(e))
		}
	}
	return "", false
}

// dropEndedClaim releases the reader claim that an ended execution left on the
// mailbox of its name: its token ended with it. The new execution has none
// before its pair is approved, so the claim is not its own unless it is already
// in the pending pair.
func (r *Route) dropEndedClaim(name string, id inbox.Identity) *APIError {
	token := r.activeToken(name)
	if token == "" {
		return nil
	}
	pb, _ := r.registryBytes("peers")
	for _, e := range rawRegistry(pb) {
		if e.K == name && entryIdentity(e).Same(id) {
			return nil
		}
	}
	return r.releaseClaim(name, token)
}

// coreBoundary is the boundary of a core route's setup proof: up's attested
// caller stands in for the human check of the TUI's setup, the inventory is
// the shared-core one of section 6, and no courier pane or lower-trust launch
// exists on core.
func coreBoundary() json.RawMessage {
	return json.RawMessage(`{"version":1,"inventory_current":true,"private_home":true,"human_checked":true,"protected_domain":true,"launch_admission":true,"courier_panes":[],"lower_trust":[]}`)
}

// coreChannel is the route package's view of the daemon's channel for core
// routes.
type coreChannel struct{ d *Daemon }

// Open implements route.CoreChannel: it registers the route's daemon-owned
// channel at inbox once, and writes its setup proof.
func (ch coreChannel) Open(ctx context.Context, q route.ChannelOpen) error {
	d := ch.d
	if !validName(q.Route) || !filepath.IsAbs(q.Inbox) || !filepath.IsAbs(q.Repo) {
		return fmt.Errorf("a core channel needs a route name and absolute inbox and repository paths")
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
	if e, ok := rf.Routes[q.Route]; ok {
		d.regMu.Unlock()
		if e.Inbox != q.Inbox || e.Repo != q.Repo {
			return fmt.Errorf("route %s is already registered at %s for %s", q.Route, e.Inbox, e.Repo)
		}
	} else {
		if e := d.nameTaken(rf, q.Route, ""); e != nil {
			d.regMu.Unlock()
			return e
		}
		rf.Routes[q.Route] = RouteEntry{Inbox: q.Inbox, Repo: q.Repo, Created: d.now().Unix()}
		if e := roomFor(d.withPending(rf)); e != nil {
			d.regMu.Unlock()
			return e
		}
		if err := os.MkdirAll(filepath.Dir(q.Inbox), 0o700); err != nil {
			d.regMu.Unlock()
			return err
		}
		if err := os.Mkdir(q.Inbox, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			d.regMu.Unlock()
			return err
		}
		if err := mkdirs(q.Inbox, "state", "ids", "enrolled", "alerts"); err != nil {
			d.regMu.Unlock()
			return err
		}
		if _, owned := ReadOwner(q.Inbox); !owned {
			b, _ := encode(d.newOwner(false))
			if err := writeDurable(filepath.Join(q.Inbox, "state", "owner.json"), append(b, '\n'), 0o600); err != nil {
				d.regMu.Unlock()
				return err
			}
		}
		if err := d.writeRoutes(rf); err != nil {
			d.regMu.Unlock()
			return err
		}
		d.openRoute(q.Route, rf.Routes[q.Route])
		d.regMu.Unlock()
	}
	rt, e := d.route(q.Route)
	if e != nil {
		return e
	}
	if rt.proofValid() {
		return nil
	}
	return errOf(rt.do(ctx, func() *APIError {
		_, e := rt.setup(SetupRequest{Rules: q.PolicyFiles, PolicyVerified: true, Boundary: coreBoundary()})
		return e
	}))
}

// Enroll implements route.CoreChannel: the execution is proposed as a party,
// with its execution's identity.
func (ch coreChannel) Enroll(ctx context.Context, name, party, role string, e runtime.Execution, generation int) error {
	rt, ae := ch.d.route(name)
	if ae != nil {
		return ae
	}
	id := inbox.ExecutionIdentity(e.HarnessKind, e.ID)
	return errOf(rt.do(ctx, func() *APIError {
		_, e := rt.enrollExecution(party, role, id, generation, ch.d.executionEnded)
		return e
	}))
}

// Approve implements route.CoreChannel: the pending pair, attested by up's
// caller, is approved with the identity credential option, since a core
// party is proven by its process and needs no bearer value.
func (ch coreChannel) Approve(ctx context.Context, name string, pair []runtime.Execution) error {
	rt, ae := ch.d.route(name)
	if ae != nil {
		return ae
	}
	return errOf(rt.do(ctx, func() *APIError {
		pb, ok := rt.registryBytes("peers")
		if !ok {
			return Errf("internal", "invalid pending registry")
		}
		peers, _ := inbox.ValidRegistry(pb)
		// The attested pair is exactly these executions under their
		// agents' names: a registry an agent changed is never approved.
		want := map[string]inbox.Identity{}
		for _, e := range pair {
			want[e.Agent] = inbox.ExecutionIdentity(e.HarnessKind, e.ID)
		}
		if len(peers) != len(want) {
			return Errf("pair_changed", "the pending pair is not the one up attested")
		}
		for _, p := range peers {
			if id, ok := want[p.Name]; !ok || !id.Same(p.Identity) {
				return Errf("pair_changed", "the pending pair is not the one up attested: %s", p.Name)
			}
		}
		if ab, ok := rt.registryBytes("peers.approved"); ok && string(ab) == string(pb) && len(rt.creds) > 0 {
			return nil
		}
		creds := map[string]string{}
		for _, p := range peers {
			creds[p.Name] = "identity"
		}
		_, e := rt.approveAsked(ApproveRequest{SHA256: sha256Hex(pb), Credentials: creds}, false)
		if e == nil {
			ch.d.logf("route %s: pair approved (herdsman up, herdr-core)", rt.name)
		}
		return e
	}))
}

// Approved implements route.CoreChannel.
func (ch coreChannel) Approved(name string) bool {
	rt, e := ch.d.route(name)
	if e != nil {
		return false
	}
	ok := false
	_ = rt.do(context.Background(), func() *APIError {
		pb, okP := rt.registryBytes("peers")
		ab, okA := rt.registryBytes("peers.approved")
		ok = okP && okA && string(pb) == string(ab) && len(rt.creds) > 0
		return nil
	})
	return ok
}

// Handshake implements route.CoreChannel: the pair's first message, from the
// adjutant to the orchestrator, keyed by the route so a retry is the same one.
func (ch coreChannel) Handshake(ctx context.Context, name, from, to, body string) error {
	rt, e := ch.d.route(name)
	if e != nil {
		return e
	}
	key := "handshake\x00" + name + "\x00" + body
	all, err := rt.root().Enrollments(to)
	if err != nil {
		return err
	}
	if n := len(all); n > 0 && all[n-1].Generation > 1 {
		key += "\x00" + strconv.Itoa(all[n-1].Generation) // the pair before it had its own
	}
	return errOf(rt.do(ctx, func() *APIError {
		_, e := rt.send(from, SendRequest{To: to, Kind: "observation", Body: body, Key: sha256Hex([]byte(key))[:32]})
		return e
	}))
}

// Hold implements route.CoreChannel: a pause holds a party's channel, a
// resume lifts it.
func (ch coreChannel) Hold(ctx context.Context, name, party string, held bool) error {
	rt, e := ch.d.route(name)
	if e != nil {
		return e
	}
	if !held && !ch.Held(name, party) {
		return nil
	}
	unlock, e := rt.inputLock()
	if e != nil {
		return e
	}
	defer unlock()
	return errOf(rt.do(ctx, func() *APIError {
		var e *APIError
		if held {
			reason := route.PauseReason
			// A party joins the channel when its pair is approved. Before
			// that there is nothing to hold, and up, which would approve
			// it, is refused while the route is paused.
			if _, e = rt.hold(party, party, &reason); e != nil && e.Code == "unknown_target" {
				return nil
			}
		} else {
			_, e = rt.hold(party, party, nil)
		}
		return e
	}))
}

// Held implements route.CoreChannel.
func (ch coreChannel) Held(name, party string) bool {
	rt, e := ch.d.route(name)
	if e != nil {
		return false
	}
	owners, ok := rt.holdOwners(party)
	return ok && slices.ContainsFunc(owners, func(o kvPair) bool {
		own, _ := holdOwner(o.V.(json.RawMessage))
		return o.K == party && own.Reason == route.PauseReason
	})
}

// errOf turns a route call's result into an error, so a nil *APIError is a
// nil error and never a non-nil interface holding nil.
func errOf(e *APIError) error {
	if e == nil {
		return nil
	}
	return e
}
