package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/routedb"
	"github.com/arafathusayn/herdsman/internal/routesfile"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func routesPath(h *harness) string { return filepath.Join(h.ph, "daemon", "routes.json") }

// fillRoutes makes routes.json so long that it has exactly size bytes once
// the routes of with are in it too. One route, filler, takes the space.
func fillRoutes(t *testing.T, h *harness, with map[string]RouteEntry, size int) {
	t.Helper()
	rf, err := ReadRoutes(h.ph)
	if err != nil {
		t.Fatal(err)
	}
	length := func() int {
		all := RoutesFile{Version: 1, Routes: map[string]RouteEntry{}}
		for n, e := range rf.Routes {
			all.Routes[n] = e
		}
		for n, e := range with {
			all.Routes[n] = e
		}
		b, _ := encode(all)
		return len(b) + 1
	}
	rf.Routes["filler"] = RouteEntry{Inbox: filepath.Join(h.ph, "filler")}
	rf.Routes["filler"] = RouteEntry{Inbox: filepath.Join(h.ph, "filler"), Repo: strings.Repeat("x", size-length())}
	if got := length(); got != size {
		t.Fatalf("%d bytes, want %d", got, size)
	}
	b, _ := encode(rf)
	if err := os.WriteFile(routesPath(h), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// readAsBefore reads routes.json as 0.8.0 and every version up to 1.0.0-rc.5
// do: at most 1 MiB, strictly.
func readAsBefore(t *testing.T, h *harness) RoutesFile {
	t.Helper()
	var rf RoutesFile
	b, err := readSmall(routesPath(h), 1<<20)
	if err == nil {
		err = strictDecode(b, &rf)
	}
	if err != nil || rf.Version != 1 {
		t.Fatalf("an older version cannot read the file: %v", err)
	}
	return rf
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}

// tree lists every path under dir with its size.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var all []string
	if err := filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		all = append(all, fmt.Sprintf("%s %d", p, info.Size()))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

func wantFull(t *testing.T, what string, err error) {
	t.Helper()
	if code(err) != "failed_precondition" || !strings.Contains(err.Error(), "routes.json") {
		t.Fatalf("%s: %v, want a refusal that names routes.json", what, err)
	}
}

// A route is created as long as routes.json has at most 1 MiB with it. One
// byte more is refused before the inbox is made, and a preview says so too.
func TestCreateRefusesARouteThatDoesNotFit(t *testing.T) {
	h := newHarness(t)
	ctx, c, q := context.Background(), h.client(), CreateRequest{Repo: "repo", Route: "r"}
	inbox := filepath.Join(h.ph, "repo-r")
	with := map[string]RouteEntry{"r": {Inbox: inbox, Repo: "repo", Created: h.clock.Now().Unix()}}
	service := &messageService{d: h.d}

	fillRoutes(t, h, with, routesfile.MaxWrite+1)
	before := fileSize(t, routesPath(h))
	_, err := service.previewCreateRoute(ctx, q)
	wantFull(t, "preview", callError(err))
	_, err = c.CreateRoute(ctx, q)
	wantFull(t, "create", err)
	if exists(inbox) || fileSize(t, routesPath(h)) != before {
		t.Fatal("the refused create left something behind")
	}

	fillRoutes(t, h, with, routesfile.MaxWrite)
	if _, err := service.previewCreateRoute(ctx, q); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateRoute(ctx, q); err != nil {
		t.Fatal(err)
	}
	if got := fileSize(t, routesPath(h)); got != routesfile.MaxWrite {
		t.Fatalf("%d bytes", got)
	}
	if rf := readAsBefore(t, h); rf.Routes["r"] != with["r"] {
		t.Fatalf("%+v", rf.Routes["r"])
	}
}

// A core route's channel is refused before any folder is made.
func TestACoreChannelThatDoesNotFitIsRefused(t *testing.T) {
	h := newHarness(t)
	q := route.ChannelOpen{Route: "harbor", Repo: filepath.Join(h.ph, "proj"), Inbox: filepath.Join(h.ph, "inboxes", "harbor"), PolicyFiles: []string{h.rules}}
	with := map[string]RouteEntry{"harbor": {Inbox: q.Inbox, Repo: q.Repo, Created: h.clock.Now().Unix()}}
	fillRoutes(t, h, with, routesfile.MaxWrite+1)
	wantFull(t, "open", (coreChannel{h.d}).Open(context.Background(), q))
	if exists(filepath.Dir(q.Inbox)) {
		t.Fatal("the refused channel left a folder behind")
	}
	fillRoutes(t, h, with, routesfile.MaxWrite)
	if err := (coreChannel{h.d}).Open(context.Background(), q); err != nil {
		t.Fatal(err)
	}
}

// oldEntry is what the adoption of fileInbox registers.
func oldEntry(h *harness, dir string) map[string]RouteEntry {
	return map[string]RouteEntry{"old": {Inbox: dir, Repo: "repo", HerdrSocket: h.cfg.HerdrSocket, Created: h.clock.Now().Unix()}}
}

// An adoption that does not fit is refused before anything of the inbox is
// marked or moved, and can be asked for again once there is room.
func TestAnAdoptionThatDoesNotFitChangesNothing(t *testing.T) {
	h := newHarness(t)
	dir, sum := fileInbox(t, h)
	fillRoutes(t, h, oldEntry(h, dir), routesfile.MaxWrite+1)
	before := tree(t, dir)
	_, err := (&messageService{d: h.d}).previewAdoptRoute(context.Background(), "old", AdoptRequest{Inbox: dir, ConfirmPairSHA256: sum})
	wantFull(t, "preview", callError(err))
	wantFull(t, "adopt", adoptErr(h, "old", dir, sum))
	if after := tree(t, dir); !slices.Equal(before, after) || len(h.d.readPending().Inboxes) != 0 {
		t.Fatalf("the refused adoption changed the inbox:\n%s\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	fillRoutes(t, h, oldEntry(h, dir), routesfile.MaxWrite)
	if err := adoptErr(h, "old", dir, sum); err != nil {
		t.Fatal(err)
	}
}

// An adoption that waits keeps its room in the file: another route cannot
// take it. The room of a second one that waits does not stop the first.
func TestAPendingAdoptionKeepsItsRoom(t *testing.T) {
	h := newHarness(t)
	dir, sum, busy := busyAdoption(t, h)
	pl := h.d.readPending()
	pl.Inboxes = append(pl.Inboxes, pendingEntry{Inbox: filepath.Join(h.ph, "repo-later"), Route: "later"})
	if err := h.d.writePending(pl); err != nil {
		t.Fatal(err)
	}
	fillRoutes(t, h, oldEntry(h, dir), routesfile.MaxWrite)
	_, err := h.client().CreateRoute(context.Background(), CreateRequest{Repo: "a", Route: "a"})
	wantFull(t, "create", err)
	busy.Store(false)
	if err := adoptErr(h, "old", dir, sum); err != nil {
		t.Fatalf("the adoption that had its room: %v", err)
	}
}

// A pending adoption that has no room any more moves nothing, stays pending,
// and is finished by the scheduler once there is room.
func TestAPendingAdoptionWithoutRoomWaits(t *testing.T) {
	h := newHarness(t)
	h.stop()
	dir, sum := fileInbox(t, h)
	h.cfg.Log = func(string) {}
	h.cfg.Crash = func(p string) {
		if p == "adopt.marker" {
			panic(crashSignal{p})
		}
	}
	h.start()
	if err := adoptErr(h, "old", dir, sum); err == nil {
		t.Fatal("the adoption was not interrupted")
	}
	h.stop()
	h.cfg.Crash = nil
	fillRoutes(t, h, oldEntry(h, dir), routesfile.MaxWrite+1)
	h.start()
	if !exists(filepath.Join(dir, "setup.json")) {
		t.Fatal("the resume moved files although the route does not fit")
	}
	stillPending(t, h, dir)
	wantFull(t, "again", adoptErr(h, "old", dir, sum))
	fillRoutes(t, h, oldEntry(h, dir), routesfile.MaxWrite)
	h.d.retryHeld()
	if _, e := h.d.route("old"); e != nil {
		t.Fatalf("not finished once there was room: %v", e)
	}
}

// longRoutes writes n routes whose compact file has more than 1.2 MiB.
func longRoutes(t *testing.T, h *harness, n int) {
	t.Helper()
	rf := RoutesFile{Version: 1, Routes: map[string]RouteEntry{}}
	for i := range n {
		name := fmt.Sprintf("long%02d", i)
		rf.Routes[name] = RouteEntry{Inbox: filepath.Join(h.ph, name), Repo: strings.Repeat("x", 6*routesfile.MaxWrite/5/n)}
	}
	b, _ := encode(rf)
	if err := os.WriteFile(routesPath(h), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// With a file that is already too long the daemon starts, the offline reader
// reads it, nothing is added, and somebody can remove one route after another
// until an older version can read it too.
func TestAFileThatIsTooLongIsShrunkStepByStep(t *testing.T) {
	h := newHarness(t)
	h.stop()
	const n = 12
	longRoutes(t, h, n)
	h.start()
	ctx, c := context.Background(), h.client()
	if got, err := routedb.InboxRoute(h.ph, filepath.Join(h.ph, "long03")); err != nil || got != "long03" {
		t.Fatalf("offline: %q %v", got, err)
	}
	between := 0
	for i := range n / 2 {
		if size := fileSize(t, routesPath(h)); size > routesfile.MaxWrite {
			_, err := c.CreateRoute(ctx, CreateRequest{Repo: "repo", Route: "r"})
			wantFull(t, "create", err)
			if i > 0 {
				between++
			}
		}
		if err := c.RemoveRoute(ctx, fmt.Sprintf("long%02d", i)); err != nil {
			t.Fatalf("removal %d: %v", i, err)
		}
	}
	if between == 0 {
		t.Fatal("no removal left a file that was still too long")
	}
	if rf := readAsBefore(t, h); len(rf.Routes) != n/2 {
		t.Fatalf("%d routes", len(rf.Routes))
	}
	if _, err := c.CreateRoute(ctx, CreateRequest{Repo: "repo", Route: "r"}); err != nil {
		t.Fatal(err)
	}
}

// A removal whose file would be too long and not even shorter is refused, and
// the file stays. JSON written by another program can have bytes that this one
// escapes, so its file can grow.
func TestARemovalNeverMakesATooLongFileLonger(t *testing.T) {
	h := newHarness(t)
	text := func(pad int) string {
		return `{"version":1,"routes":{"a":{"inbox":"/a","repo":"` + strings.Repeat("x", pad) + `","herdr_socket":"","created":1},"b":{"inbox":"/b","repo":"` +
			strings.Repeat("\u2028", 300_000) + `","herdr_socket":"","created":1}}}`
	}
	rest, err := routesfile.Encode(RoutesFile{Version: 1, Routes: map[string]RouteEntry{"b": {Inbox: "/b", Repo: strings.Repeat("\u2028", 300_000), Created: 1}}}, routesfile.MaxRead)
	if err != nil {
		t.Fatal(err)
	}
	same := len(rest) - len(text(0)) // as long before the removal as after it
	for _, pad := range []int{0, same} {
		if err := os.WriteFile(routesPath(h), []byte(text(pad)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := h.client().RemoveRoute(context.Background(), "a"); err == nil || !strings.Contains(err.Error(), "routes.json") {
			t.Fatalf("pad %d: got %v", pad, err)
		}
		if b, err := os.ReadFile(routesPath(h)); err != nil || string(b) != text(pad) {
			t.Fatalf("pad %d: the file changed: %d bytes, %v", pad, len(b), err)
		}
	}
	if err := os.WriteFile(routesPath(h), []byte(text(same+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.client().RemoveRoute(context.Background(), "a"); err != nil {
		t.Fatalf("one byte shorter: %v", err)
	}
}

// An indented file over 1 MiB, as an import wrote it, is read as it is and
// becomes short with the next change.
func TestALongIndentedFileBecomesCompactWithTheNextChange(t *testing.T) {
	h := newHarness(t)
	h.stop()
	rf := RoutesFile{Version: 1, Routes: map[string]RouteEntry{}}
	for i := range 6400 {
		name := fmt.Sprintf("route-%04d", i)
		rf.Routes[name] = RouteEntry{Inbox: "/state/daemon/inboxes/of/the/account/repo-" + name, Repo: "repo", Created: 1_800_000_000}
	}
	b := prettyJSON(rf)
	if len(b) <= routesfile.MaxWrite {
		t.Fatalf("only %d bytes", len(b))
	}
	if err := os.WriteFile(routesPath(h), b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRoutes(h.ph)
	if err != nil || len(got.Routes) != len(rf.Routes) {
		t.Fatalf("%d routes, %v", len(got.Routes), err)
	}
	if fileSize(t, routesPath(h)) != int64(len(b)) {
		t.Fatal("a read rewrote the file")
	}
	got.Routes["r"] = RouteEntry{Inbox: "/r", Repo: "repo"}
	if err := h.d.writeRoutes(got); err != nil {
		t.Fatal(err)
	}
	if again := readAsBefore(t, h); len(again.Routes) != len(rf.Routes)+1 {
		t.Fatalf("%d routes", len(again.Routes))
	}
}

// An undo that puts a deleted route's files back and cannot register its
// channel says so. The same undo again registers it, and restores no second
// tree.
func TestAnUndoWithoutRoomForTheChannelSaysSoAndCanBeRepeated(t *testing.T) {
	h, snapshot, folder := deletedCoreRoute(t)
	const name = "harbor"
	ctx, sdk := context.Background(), dialOps(t, h.ph)
	fillRoutes(t, h, nil, routesfile.MaxWrite)
	first, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	told := slices.ContainsFunc(first.GetNotes(), func(n string) bool {
		return strings.Contains(n, "route "+name) && strings.Contains(n, "daemon route remove") && strings.Contains(n, "herdsman undo "+snapshot)
	})
	if !told || !exists(first.GetTarget()) {
		t.Fatalf("%+v", first)
	}
	_, err = sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	wantFull(t, "again without room", callError(err))
	if e, ok := AsAPIError(callError(err)); !ok || !strings.HasPrefix(e.Message, "the list of routes") {
		t.Fatalf("again without room: %v", err)
	}
	// An undo to another place wants a second tree, so it is an ordinary one.
	if res, err := h.d.finishUndo(ctx, ops.UndoRequest{Snapshot: snapshot, Target: filepath.Join(h.ph, "elsewhere")}); res != nil || err != nil {
		t.Fatalf("to another place: %+v %v", res, err)
	}
	if err := h.client().RemoveRoute(ctx, "filler"); err != nil {
		t.Fatal(err)
	}
	before := siblings(t, folder)
	again, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if again.GetTarget() != first.GetTarget() || again.GetOperationId() != first.GetOperationId() || again.GetOriginal() != first.GetOriginal() || len(again.GetNotes()) != 0 {
		t.Fatalf("again: %+v, first: %+v", again, first)
	}
	if after := siblings(t, folder); !slices.Equal(before, after) {
		t.Fatalf("a second tree was restored: %v, before %v", after, before)
	}
	if _, e := h.d.route(name); e != nil {
		t.Fatalf("the route is not served: %v", e)
	}
	// With the channel back, an undo of the snapshot is an ordinary one again.
	if res, err := h.d.finishUndo(ctx, ops.UndoRequest{Snapshot: snapshot}); res != nil || err != nil {
		t.Fatalf("%+v %v", res, err)
	}
}

// deletedCoreRoute is a daemon whose route harbor, with a channel, was deleted:
// the snapshot that undoes it, and where the route's folder was.
func deletedCoreRoute(t *testing.T) (h *harness, snapshot, folder string) {
	t.Helper()
	h, _ = newCoreHarness(t)
	c, repo, ctx := routeClient(t, h), coreRepo(t, h), context.Background()
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	if _, err := c.Route.Up(ctx, coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	folder = waitHalt(t, c, repo).GetFolder()
	if _, ok := h.d.routeEntry("harbor"); !ok {
		t.Fatal("the route registered no channel")
	}
	res, err := c.Route.Delete(ctx, &daemonv1.RouteServiceDeleteRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo, Force: true, KeepWorktrees: true})
	if err != nil || res.GetResult().GetState() != "done" {
		t.Fatalf("%v %v", res, err)
	}
	if entry, ok := h.d.routeEntry("harbor"); ok {
		t.Fatalf("the delete left the channel: %+v", entry)
	}
	return h, res.GetResult().GetOperation(), folder
}

func siblings(t *testing.T, path string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}
