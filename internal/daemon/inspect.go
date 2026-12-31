package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/routedb"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// heldInspect marks a route that an inspect daemon leaves unstarted.
const heldInspect = "inspect"

func (d *Daemon) accountDBPath() string { return filepath.Join(d.daemonDir(), "account.db") }

// openOps opens the account database, migrating it, and makes the engine.
func (d *Daemon) openOps() error {
	c, err := store.Open(d.accountDBPath(), store.Writer, store.KindAccount)
	if err != nil {
		return fmt.Errorf("account database: %w", err)
	}
	d.mu.Lock()
	shared := newSerialConn(c)
	d.acctDB = shared
	policy := d.cfg.RetentionPolicy
	if policy != nil {
		policy = d.readRetention
	}
	d.recovery = ops.NewRecovery(ops.RecoveryOptions{StateDir: d.cfg.PrivateHome, Retention: d.cfg.Retention, Policy: policy, Quiesce: d.quiesce,
		Log: func(format string, args ...any) { d.logf("retention: "+format, args...) }})
	effects := d.recovery.Effects()
	maps.Copy(effects, d.operationEffects(shared))
	d.ops = ops.NewEngine(shared, ops.Options{Effects: effects, Checks: d.cfg.Checks, Now: d.cfg.Now, Fault: d.cfg.OpsFault})
	d.worktrees.useTeardownOperations(d.teardowns, d.ops)
	d.recovery.Attach(d.ops)
	d.mu.Unlock()
	return nil
}

// closeOps ends the recovery work and closes the account database.
func (d *Daemon) closeOps() {
	d.mu.Lock()
	cancel, c := d.opsCancel, d.acctDB
	d.acctDB = nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.retentionSettings.close() // Whoever still reads them is cancelled anyway.
	d.bg.Wait()
	if c != nil {
		_ = c.Close()
	}
}

// startInspect migrates every database and starts no route: opening one
// takes locks, finishes interrupted changes and delivers.
func (d *Daemon) startInspect(rf RoutesFile) error {
	dbs, err := filepath.Glob(filepath.Join(d.daemonDir(), "routes", "*.db"))
	if err != nil {
		return err
	}
	for _, p := range dbs {
		c, err := store.Open(p, store.Writer, store.KindRoute)
		if err != nil {
			return fmt.Errorf("route database %s: %w", filepath.Base(p), err)
		}
		if err := c.Close(); err != nil {
			return err
		}
	}
	d.mu.Lock()
	for n := range rf.Routes {
		d.held[n] = heldInspect
	}
	d.mu.Unlock()
	return nil
}

// inspectReads are the methods an inspect daemon serves: every other method
// could change something, and a new one is refused until it is listed here.
var inspectReads = map[string]bool{
	"Hello": true, "Health": true, "DaemonStatus": true, "ListOperations": true, "GetOperation": true,
	"ListRoutes": true, "Status": true, "Stream": true,
	"Get": true, "List": true, "Search": true, "Plan": true, "Sources": true, "Records": true, "Evaluate": true,
	"ContextCheck": true, "Log": true, "ListExecutions": true, "GetExecution": true, "Doctor": true, "GetDefault": true,
}

// inspectProcedures are reads whose short name another service uses for a call
// that is refused: OpsService/Export writes the channel secrets, this one only
// returns text, and the daemon's own events need no route.
var inspectProcedures = map[string]bool{
	rpc.Path(configv1.ConfigServiceName, "Export"):   true,
	rpc.Path(configv1.ConfigServiceName, "Show"):     true,
	rpc.Path(configv1.ConfigServiceName, "Validate"): true,
	rpc.Path(daemonv1.EventServiceName, "Wait"):      true,
	rpc.Path(daemonv1.UsageServiceName, "Show"):      true,
}

// inspectNeedsRoute are the reads that only a running route can answer: they
// list its live agents, record what they see, or wait for its events.
var inspectNeedsRoute = map[string]bool{
	rpc.Path(daemonv1.MessageServiceName, "GetSetup"):  true,
	rpc.Path(daemonv1.MessageServiceName, "Authority"): true,
	rpc.Path(daemonv1.MessageServiceName, "Wait"):      true,
}

// refuseInInspect answers every call that could change something or that needs
// a running route. No retry can help, so the answer is not a retryable one.
func (d *Daemon) refuseInInspect(r *http.Request) *APIError {
	if !d.cfg.Inspect || inspectReads[path.Base(r.URL.Path)] || inspectProcedures[r.URL.Path] {
		return nil
	}
	if inspectNeedsRoute[r.URL.Path] {
		return Errf("failed_precondition", "not available in inspect mode: %s needs a running route, and this daemon runs none. "+
			"Ask a daemon started without --inspect; what the route's files hold is in `herdsman message status`", r.URL.Path)
	}
	return Errf("failed_precondition", "this daemon runs in inspect mode and changes nothing; %s %s was refused", r.Method, r.URL.Path)
}

// startOpsRecovery reconciles and resumes the journal in the background.
func (d *Daemon) startOpsRecovery(ctx context.Context) {
	// Its cause is always the stop: a signal ends ctx first, and not by that cause.
	cctx, end := context.WithCancelCause(context.WithoutCancel(ctx))
	cancel := func() { end(ops.ErrShutdown) }
	context.AfterFunc(ctx, cancel)
	d.mu.Lock()
	if d.upgrading {
		d.mu.Unlock()
		cancel()
		return
	}
	d.opsCancel, d.opsCtx = cancel, cctx
	d.bg.Add(1)
	d.mu.Unlock()
	go func() {
		defer d.bg.Done()
		if err := d.ops.Recover(cctx); err != nil && !errors.Is(err, context.Canceled) {
			d.logf("operations: %v", err)
		}
		d.deliverOutbox(cctx)
		d.sweep(cctx)
		d.sweepLater(cctx)
	}()
}

func (d *Daemon) deliverOutbox(ctx context.Context) {
	if d.cfg.Sink == nil {
		return
	}
	if err := d.ops.DeliverOutbox(ctx, d.cfg.Sink); err != nil && !errors.Is(err, context.Canceled) {
		d.logf("outbox: %v", err)
	}
}

// SchemaStatus compares the account database with this binary.
type SchemaStatus struct {
	Current  int `json:"current"`
	Expected int `json:"expected"`
}

// StatusCounts is what the state directory holds. Tasks are the task records of
// all projects, archived ones too; a worktree without a record is not one.
type StatusCounts struct {
	Routes   int `json:"routes"`
	Tasks    int `json:"tasks"`
	Messages int `json:"messages"`
}

// StatusDetail is the state directory and what it holds.
type StatusDetail struct {
	StateDir string       `json:"state_dir"`
	Inspect  bool         `json:"inspect"`
	Schema   SchemaStatus `json:"schema"`
	Counts   StatusCounts `json:"counts"`
	Digest   string       `json:"digest"`
}

func (d *Daemon) collectStatus() (StatusDetail, error) {
	st := StatusDetail{StateDir: d.cfg.PrivateHome, Inspect: d.cfg.Inspect}
	st.Schema.Expected = store.Newest(store.KindAccount)
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return st, err
	}
	names := make([]string, 0, len(rf.Routes))
	var recs []store.Record
	for n, e := range rf.Routes {
		names = append(names, n)
		recs = append(recs, store.RouteRecord(n, e.Inbox, e.Repo, e.HerdrSocket, e.Created))
	}
	sort.Strings(names)
	err = d.ops.Read(func(c store.Conn) error {
		if err := c.Query("PRAGMA user_version", nil, func(r store.Row) error { st.Schema.Current = int(r.Int64(0)); return nil }); err != nil {
			return err
		}
		if err := c.Query("SELECT count(*) FROM tasks", nil, func(r store.Row) error { st.Counts.Tasks = int(r.Int64(0)); return nil }); err != nil {
			return err
		}
		acct, err := store.AccountRecords(c)
		recs = append(recs, acct...)
		return err
	})
	if err != nil {
		return st, err
	}
	for _, n := range names {
		e := rf.Routes[n]
		e.Inbox = d.ownInbox(e.Inbox)
		msgs, err := d.routeMessages(n, e)
		if err != nil {
			return st, err
		}
		recs = append(recs, msgs...)
	}
	st.Counts.Routes, st.Counts.Messages = store.Count(recs, store.RecordRoute), store.Count(recs, store.RecordMessage)
	st.Digest = store.Digest(recs)
	return st, nil
}

// ownInbox is where this state directory has an inbox. In inspect mode the
// directory may be a copy made by hand, whose registry still names the inbox of
// the original; the copy's own, when it has one, is the one to look at.
func (d *Daemon) ownInbox(dir string) string {
	rel, err := filepath.Rel(d.cfg.PrivateHome, dir)
	if !d.cfg.Inspect || err == nil && filepath.IsLocal(rel) {
		return dir
	}
	copied := filepath.Join(d.cfg.PrivateHome, filepath.Base(dir))
	if st, err := os.Lstat(copied); err != nil || !st.IsDir() {
		return dir
	}
	return copied
}

// inspectedReport is a route's status as its files or its database give it. Its
// status and first flag say that an inspecting daemon read it, unless the
// source could not be read.
func (d *Daemon) inspectedReport(name string, e RouteEntry) (StatusReport, routedb.Mode) {
	st, mode, err := offlineStatus(name, d.ownInbox(e.Inbox), d.cfg.PrivateHome)
	if err != nil {
		d.logf("inspect: status of route %s: %v", name, err)
	}
	if st.Status == statusDown {
		st.Status = heldInspect
	}
	for i, flag := range st.Flags {
		if flag == statusDown {
			st.Flags[i] = heldInspect
		}
	}
	return st, mode
}

// inspectedStatus is the route status an inspecting daemon serves. It has no
// party to check: it asks no Herdr, and a caller without a pane reads the same.
func (d *Daemon) inspectedStatus(name string) (RouteStatus, *APIError) {
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return RouteStatus{}, Errf("internal", "%v", err)
	}
	e, ok := rf.Routes[name]
	if !ok {
		return RouteStatus{}, Errf("unknown_route", "route %s is not registered", name)
	}
	rep, mode := d.inspectedReport(name, e)
	st := RouteStatus{Daemon: DaemonState{State: "up", Version: d.cfg.Version}, StatusReport: rep}
	st.Messages, st.Alerts = offlineDetail(rep, mode)
	return st, nil
}

// routeMessages reads a route's messages from its mailbox folders while those
// are what serves it, and from its database otherwise. An adopted route has
// both, and its database is only what the adoption found.
func (d *Daemon) routeMessages(name string, e RouteEntry) ([]store.Record, error) {
	if mode, _, _ := routedb.Classify(e.Inbox, d.cfg.PrivateHome, name); mode == routedb.Files {
		return mailboxRecords(name, e.Inbox)
	}
	p := routedb.Path(d.cfg.PrivateHome, name)
	if _, err := os.Lstat(p); err == nil {
		c, err := store.Open(p, store.Reader, store.KindRoute)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		var recs []store.Record
		err = c.Tx(func(tx store.Conn) error {
			var err error
			recs, err = store.RouteRecords(name, tx)
			return err
		})
		return recs, err
	}
	return mailboxRecords(name, e.Inbox)
}

// mailboxRecords lists every message held in a route's folders. The folder a
// message sits in is its progress, so it is not part of the record.
func mailboxRecords(route, dir string) ([]store.Record, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var recs []store.Record
	for _, box := range ents {
		if !box.IsDir() || !inbox.NameOK(box.Name()) {
			continue
		}
		for _, state := range []string{"new", "ready", "cur", "quarantine"} {
			for _, f := range inbox.MdFiles(filepath.Join(dir, box.Name(), state)) {
				st, err := os.Lstat(f)
				if err != nil || !st.Mode().IsRegular() {
					continue
				}
				b, err := os.ReadFile(f)
				if err != nil {
					return nil, err
				}
				sum := sha256.Sum256(b)
				recs = append(recs, store.Record{Kind: store.RecordMessage, ID: route + "/" + box.Name() + "/" + strings.TrimSuffix(filepath.Base(f), ".md"),
					Fields: []string{hex.EncodeToString(sum[:])}})
			}
		}
	}
	return recs, nil
}
