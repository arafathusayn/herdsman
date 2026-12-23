package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const execOrc2 = "1a2b3c4d-0000-4000-8000-00000000000d"

// Both executions of a pair are replaced. The new pair is approved as a whole,
// the first enrollments and messages stay as they were, and neither an old
// message nor an old claim is in the way of the new agents.
func TestCorePairIsReplacedAsAGeneration(t *testing.T) {
	h, w := newCoreHarness(t)
	ctx := context.Background()
	repo, box := filepath.Join(h.ph, "proj"), filepath.Join(h.ph, "proj-harbor")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	adj := coreParty(t, h, w, repo, execAdj, "proj-harbor-adjutant", "adjutant", 1)
	orc := coreParty(t, h, w, repo, execOrc, "proj-harbor-orchestrator", "orchestrator", 1)
	// The daemon is started again below, so each use takes the one of now.
	ch := func() coreChannel { return coreChannel{h.d} }
	if err := ch().Open(ctx, route.ChannelOpen{Route: "harbor", Repo: repo, Inbox: box, PolicyFiles: []string{h.rules}}); err != nil {
		t.Fatal(err)
	}
	enroll := func(generation int, pair ...runtime.Execution) {
		t.Helper()
		for _, e := range pair {
			if err := ch().Enroll(ctx, "harbor", e.Agent, e.Role, e, generation); err != nil {
				t.Fatal(err)
			}
		}
	}
	enroll(0, adj, orc)
	if err := ch().Approve(ctx, "harbor", []runtime.Execution{adj, orc}); err != nil {
		t.Fatal(err)
	}
	party := func(e runtime.Execution) *Client {
		as(w, e.Evidence.PID)
		c := NewClient(SocketPath(h.ph), testVersion)
		c.Name = e.Agent
		t.Cleanup(func() { c.Close() })
		return c
	}
	keys := 0
	key := func() string {
		keys++
		return fmt.Sprintf("%032x", keys)
	}
	send := func(from, to runtime.Execution, body string) string {
		t.Helper()
		res, err := party(from).Send(ctx, "harbor", SendRequest{To: to.Agent, Kind: "observation", Body: body, Key: key()})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	claimed := send(adj, orc, "one\n")
	if got, err := party(orc).Claim(ctx, "harbor", ClaimRequest{ReadKey: key()}); err != nil || len(got.Manifest) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	ready, queued := send(adj, orc, "two\n"), send(adj, orc, "three\n")
	if _, err := party(adj).Hold(ctx, "harbor", orc.Agent, "the user decides first"); err != nil {
		t.Fatal(err)
	}
	if ch().Held("harbor", orc.Agent) {
		t.Error("another owner's hold stands for the route's pause")
	}
	for _, e := range []runtime.Execution{adj, orc} {
		if err := ch().Hold(ctx, "harbor", e.Agent, true); err != nil || !ch().Held("harbor", e.Agent) {
			t.Fatalf("hold %s: %v", e.Agent, err)
		}
		e.Desired = runtime.DesiredStopped
		if err := h.d.recordExecution(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	root := &inbox.Root{Dir: box}
	firstAdj, _ := os.ReadFile(root.Path("enrolled", adj.Agent+".json"))
	firstOrc, _ := os.ReadFile(root.Path("enrolled", orc.Agent+".json"))

	adj2 := coreParty(t, h, w, repo, execAdj2, adj.Agent, "adjutant", 2)
	orc2 := coreParty(t, h, w, repo, execOrc2, orc.Agent, "orchestrator", 2)
	enroll(2, adj2)
	// The daemon ends after the first of the two.
	h.restart()
	if b, _ := os.ReadFile(root.Path("peers")); strings.Contains(string(b), orc.Agent) {
		t.Fatalf("the ended orchestrator is still pending: %s", b)
	}
	for _, pair := range [][]runtime.Execution{{adj2}, {adj2, orc}, {adj2, orc2}} {
		if err := ch().Approve(ctx, "harbor", pair); err == nil {
			t.Fatalf("half a pair is approved: %+v", pair)
		}
	}
	enroll(2, adj2, orc2)
	if ch().Approved("harbor") {
		t.Fatal("the new pair is approved before up attests it")
	}
	if err := ch().Approve(ctx, "harbor", []runtime.Execution{adj2, orc2}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []runtime.Execution{adj2, orc2} {
		if err := ch().Hold(ctx, "harbor", e.Agent, false); err != nil || ch().Held("harbor", e.Agent) {
			t.Fatalf("the route's hold of %s: %v", e.Agent, err)
		}
		all, err := root.Enrollments(e.Agent)
		if err != nil || len(all) != 2 || all[1].Generation != 2 || !all[1].Identity.Same(inbox.ExecutionIdentity(e.HarnessKind, e.ID)) {
			t.Errorf("the enrollments of %s: %+v %v", e.Agent, all, err)
		}
	}
	rt, e := h.d.route("harbor")
	if e != nil {
		t.Fatal(e)
	}
	if owners, ok := rt.holdOwners(orc.Agent); !ok || len(owners) != 1 || owners[0].K != adj.Agent {
		t.Errorf("the holds of the orchestrator: %+v", owners)
	}
	got, err := party(orc2).Claim(ctx, "harbor", ClaimRequest{ReadKey: key()})
	if err != nil || len(got.Manifest) != 0 {
		t.Fatalf("the new orchestrator reads %+v: %v", got, err)
	}
	// What a retry of the resume does once the new agent is at work.
	enroll(2, adj2, orc2)
	if err := ch().Approve(ctx, "harbor", []runtime.Execution{adj2, orc2}); err != nil {
		t.Fatal(err)
	}
	if err := party(orc2).Release(ctx, "harbor", got.Claim); err != nil {
		t.Fatalf("the messages of the ended agent keep the claim: %v", err)
	}
	fresh := send(adj2, orc2, "four\n")
	// The daemon looks through new/ when it starts.
	if err := os.Rename(root.Path(orc.Agent, "ready", queued+".md"), root.Path(orc.Agent, "new", queued+".md")); err != nil {
		t.Fatal(err)
	}
	// While a record of the name does not read, whose mail it is is not known:
	// none is handed out or moved.
	record := orc.Agent + ".json"
	if err := os.WriteFile(root.Path("enrolled", record), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if got, err := party(orc2).Claim(ctx, "harbor", ClaimRequest{ReadKey: key()}); err == nil || !strings.Contains(err.Error(), "enrolled/"+record) {
		t.Fatalf("a read without the enrollments: %+v %v", got, err)
	}
	for _, p := range []string{root.Path(orc.Agent, "ready", ready+".md"), root.Path(orc.Agent, "ready", fresh+".md"), root.Path(orc.Agent, "new", queued+".md")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("a held message was moved: %v", err)
		}
	}
	if err := os.WriteFile(root.Path("enrolled", record), firstOrc, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = party(orc2).Claim(ctx, "harbor", ClaimRequest{ReadKey: key()})
	if err != nil || len(got.Manifest) != 1 || got.Manifest[0].ID != fresh {
		t.Fatalf("the new orchestrator reads %+v: %v", got, err)
	}
	if left, err := root.LeftBehind(orc.Agent); err != nil || !slices.Equal(left, []string{claimed, ready, queued}) {
		t.Errorf("left behind: %v %v", left, err)
	}
	if b, _ := os.ReadFile(root.Path("enrolled", adj.Agent+".json")); string(b) != string(firstAdj) {
		t.Errorf("the adjutant's first enrollment changed to %s", b)
	}
	if b, _ := os.ReadFile(root.Path("enrolled", orc.Agent+".json")); string(b) != string(firstOrc) {
		t.Errorf("the orchestrator's first enrollment changed to %s", b)
	}
	for _, p := range []string{root.Path(orc.Agent, "cur", claimed+".md"), root.Path(orc.Agent, "ready", ready+".md"), root.Path(orc.Agent, "new", queued+".md")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("a message is gone: %v", err)
		}
	}
	// However much was left, it does not fill the new agent's mailbox.
	old, err := os.ReadFile(root.Path(orc.Agent, "cur", claimed+".md"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range backlogMax {
		id := fmt.Sprintf("m%012d", 1000+i)
		if err := os.WriteFile(root.Path(orc.Agent, "cur", id+".md"), []byte(strings.ReplaceAll(string(old), claimed, id)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	send(adj2, orc2, "five\n")
}

// A start on herdr-core that follows a failed one whose agents have ended
// enrolls its own pair as the next generation, and the new orchestrator gets the
// handshake that went to the ended one.
func TestACoreStartAfterAFailedOneEnrollsItsPair(t *testing.T) {
	r := newSoloRoute(t, true)
	r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
	key := route.UpKey(r.repo, "harbor")
	r.failed(key, "core.handshake")
	entry, ok := r.h.d.routeEntry("harbor")
	if !ok {
		t.Fatal("the route has no channel")
	}
	root, name := &inbox.Root{Dir: entry.Inbox}, "proj-harbor-orchestrator"
	if left := inbox.MdFiles(root.Path(name, "ready")); len(left) != 1 {
		t.Fatalf("the ended orchestrator was sent %v", left)
	}
	execs, err := r.h.d.coreRT().records.List(t.Context(), r.repo, "harbor")
	if err != nil || len(execs) != 2 {
		t.Fatalf("%d executions: %v", len(execs), err)
	}
	for _, e := range execs {
		r.w.Procs.Kill(e.Evidence.PID)
		r.w.Core.Mutate(e.TerminalAddress, func(term map[string]any) { term["state"] = "exited" })
		e.Observation.Process = runtime.ProcessFinished
		if err := r.h.d.recordExecution(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if op := r.start(0); op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	for _, n := range []string{"proj-harbor-adjutant", name} {
		if all, err := root.Enrollments(n); err != nil || len(all) != 2 || all[1].Generation != 2 {
			t.Errorf("the enrollments of %s: %+v %v", n, all, err)
		}
	}
	earlier, err := root.EarlierMail(name)
	if err != nil {
		t.Fatal(err)
	}
	own := 0
	for _, f := range inbox.MdFiles(root.Path(name, "ready")) {
		if !earlier(f) {
			own++
		}
	}
	if own != 1 {
		t.Errorf("the new orchestrator has %d handshakes", own)
	}
}

// A route on herdr-core that is paused and then stopped comes back with a new
// pair and the word of what its agents were sent before.
func TestAPausedAndStoppedCorePairComesBack(t *testing.T) {
	r := newSoloRoute(t, true)
	r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
	r.start(0)
	entry, ok := r.h.d.routeEntry("harbor")
	if !ok {
		t.Fatal("the route has no channel")
	}
	res, err := r.c.Route.Pause(t.Context(), &daemonv1.RouteServicePauseRequest{Route: r.req.Route, Repo: r.repo})
	if err != nil || res.GetResult().GetState() != "done" {
		t.Fatalf("pause: %v %v", res, err)
	}
	ch, root := coreChannel{r.h.d}, &inbox.Root{Dir: entry.Inbox}
	b, _ := os.ReadFile(root.Path("peers.approved"))
	before, _ := inbox.ValidRegistry(b)
	if len(before) != 2 {
		t.Fatalf("the approved pair: %s", b)
	}
	r.stop()
	r.resume()
	if !ch.Approved("harbor") {
		t.Fatal("the new pair is not approved")
	}
	for _, p := range before {
		all, err := root.Enrollments(p.Name)
		if err != nil || len(all) != 2 || all[1].Generation != 2 || !all[0].Identity.Same(p.Identity) || all[1].Identity.Same(p.Identity) {
			t.Errorf("the enrollments of %s: %+v %v", p.Name, all, err)
		}
	}
	var told []string
	for _, n := range r.notices() {
		if n.Kind == notice.KindContinue && strings.Contains(n.Content, "did not acknowledge: m000000000001. ") {
			told = append(told, n.Agent)
		}
	}
	if len(told) != 1 || !strings.HasSuffix(told[0], "orchestrator") {
		t.Errorf("the handshake that was left is named to %v", told)
	}
}
