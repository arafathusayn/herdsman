package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

func TestObserveTurnsKeepsRunningTUIDespiteRoutes(t *testing.T) {
	ctx := context.Background()
	dir := shortDir(t)
	db, err := store.Open(filepath.Join(dir, "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	repo := filepath.Join(dir, "repo")
	insert := func(id, key, kind, state, spec string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO operations(id,key,kind,plan,spec_sha256,preconditions,state,reason,created,updated) VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, key, kind, "plan", "sha-"+id, "[]", state, "", 0, 0); err != nil {
			t.Fatal(err)
		}
		if spec == "" {
			return
		}
		if _, err := db.Exec(`INSERT INTO operation_steps(op_id,ordinal,name,effect,key,spec,retry,events,state) VALUES (?,?,?,?,?,?,?,?,?)`,
			id, 0, "start", "route.folder", "step-"+id, spec, "never", "[]", "done"); err != nil {
			t.Fatal(err)
		}
	}
	startSpec := func(name string) string {
		b, err := json.Marshal(map[string]any{
			"key": route.UpKey(repo, name), "route": name, "repo": repo,
			"folder": filepath.Join(repo, ".herdsman", name), "workspace": "ws-" + name, "socket": srv.Socket,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, name := range []string{"active", "stopped", "paused", "deleted"} {
		id := "op-" + name
		insert(id, route.UpKey(repo, name), route.OperationKind, "done", startSpec(name))
	}
	insert("ctl-stop", route.ControlKeyPrefix("stop", repo, "stopped", "op-stopped")+"1", route.KindStop, "done", "")
	insert("ctl-pause", route.ControlKeyPrefix("pause", repo, "paused", "op-paused")+"1", route.KindPause, "done", "")
	insert("ctl-delete", route.ControlKeyPrefix("delete", repo, "deleted", "op-deleted")+"1", route.KindDelete, "done", "")

	workspace := "ws-active"
	orch := herdrtest.Agent("orch-pane", "orch-session")
	orch["name"], orch["workspace_id"], orch["agent"] = filepath.Base(repo)+"-active-orchestrator", workspace, "claude"
	fx.SetAgent("orch-pane", orch)
	worker := herdrtest.Agent("worker-pane", "worker-session")
	worker["name"], worker["workspace_id"], worker["agent"], worker["agent_status"] = "worker", workspace, "claude", "working"
	fx.SetAgent("worker-pane", worker)

	d := &Daemon{ops: ops.NewEngine(db, ops.Options{})}
	d.routes = map[string]*Route{}
	since := time.Now().UTC().Add(-time.Minute)
	d.turns.working = map[string]observedTurn{
		"op-active\x00worker-pane":   {since: since, name: "worker", agent: "claude", session: json.RawMessage("null")},
		"op-stopped\x00stale-stop":   {since: since, name: "stale"},
		"op-paused\x00stale-pause":   {since: since, name: "stale"},
		"op-deleted\x00stale-delete": {since: since, name: "stale"},
	}
	d.observeTurns(ctx)
	d.turns.mu.Lock()
	defer d.turns.mu.Unlock()
	if _, ok := d.turns.working["op-active\x00worker-pane"]; !ok {
		t.Fatal("the running TUI route absent from d.routes lost its turn")
	}
	for _, key := range []string{"op-stopped\x00stale-stop", "op-paused\x00stale-pause", "op-deleted\x00stale-delete"} {
		if _, ok := d.turns.working[key]; ok {
			t.Fatalf("inactive route turn %q was kept", key)
		}
	}
	if len(d.turns.working) != 1 {
		t.Fatalf("working turns: %+v", d.turns.working)
	}
}

func turnWorkingLen(tw *turnWatch) int {
	tw.mu.Lock()
	defer tw.mu.Unlock()
	return len(tw.working)
}

func TestTurnWatchChurnStaysBounded(t *testing.T) {
	d := &Daemon{}
	agents := []herdr.AgentRecord{
		namedAgent("p0", "o", "w", "idle", "null"),
		namedAgent("p1", "worker", "w", herdrWorking, "null"),
	}
	cycle := func(i int) {
		t.Helper()
		id := fmt.Sprintf("r-%04d", i)
		d.observeRoute(id, "o", "", agents)
		d.turns.retain(map[string]bool{id: true})
		if n := turnWorkingLen(&d.turns); n != 1 {
			t.Fatalf("cycle %d with active route: %d working turns", i, n)
		}
		d.turns.retain(map[string]bool{})
		if n := turnWorkingLen(&d.turns); n != 0 {
			t.Fatalf("cycle %d after stop: %d working turns", i, n)
		}
	}
	for i := range 50 {
		cycle(i)
	}
	goroutines := goruntime.NumGoroutine()
	heap := heapAfterGC()
	for i := 50; i < 1050; i++ {
		cycle(i)
	}
	if grown := int64(heapAfterGC()) - int64(heap); grown > 1<<20 {
		t.Fatalf("live heap grew %d bytes over 1000 route start/stop cycles", grown)
	}
	deadline := time.Now().Add(2 * time.Second)
	for goruntime.NumGoroutine() > goroutines && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := goruntime.NumGoroutine(); got > goroutines {
		t.Fatalf("goroutines grew from %d to %d", goroutines, got)
	}
}
