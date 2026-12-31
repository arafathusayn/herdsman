package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs/oldgittest"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/secrets"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// Each task with a worktree or a branch gets its own diff, once; the project
// checkout comes last.
func TestRouteDiffs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	proj := t.TempDir()
	gitIn(t, proj, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(proj, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, proj, "add", ".")
	gitIn(t, proj, "commit", "-q", "-m", "base")
	gitIn(t, proj, "worktree", "add", "-q", "-b", "feat/auth", ".herdsman/worktrees/auth")
	gitIn(t, proj, "branch", "feat/docs")
	if err := os.WriteFile(filepath.Join(proj, ".herdsman/worktrees/auth/a.txt"), []byte("a\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &route.Route{Dir: filepath.Join(proj, ".herdsman", "r-2026-10-24"), Tasks: []route.Task{
		{Task: "auth", Agent: "im-auth", Branch: "feat/auth", Worktree: "<repo>/.herdsman/worktrees/auth"},
		{Task: "auth again", Worktree: ".herdsman/worktrees/auth"},
		{Task: "docs", Branch: "feat/docs"},
		{Task: "review", Agent: "rv-codex"},
		{Task: "lost", Worktree: "../nowhere"},
	}}
	got := routeDiffs(context.Background(), r, nil)
	var ids []string
	for _, s := range got {
		ids = append(ids, s.ID)
	}
	if len(got) != 4 || ids[0] != "task:auth" || ids[1] != "task:docs" || ids[2] != "task:lost" || ids[3] != "project" {
		t.Fatalf("sources = %v", ids)
	}
	auth := got[0]
	if auth.Error != "" || auth.Diff == nil || auth.Diff.Head != "feat/auth" || len(auth.Diff.Files) != 1 || auth.Diff.Files[0].Add != 1 {
		t.Fatalf("auth = %+v %+v", auth, auth.Diff)
	}
	if got[1].Error != "" || got[1].Diff == nil || len(got[1].Diff.Files) != 0 {
		t.Fatalf("docs = %+v", got[1])
	}
	if got[2].Error == "" {
		t.Fatal("a missing worktree reported no error")
	}
}

// A worktree the task table does not name shows when an agent works in it;
// each agent counts for the deepest work tree holding its folder.
func TestRouteDiffsFindActiveWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	proj := t.TempDir()
	gitIn(t, proj, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(proj, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, proj, "add", ".")
	gitIn(t, proj, "commit", "-q", "-m", "base")
	nested := filepath.Join(proj, ".claude", "worktrees", "fix")
	gitIn(t, proj, "worktree", "add", "-q", "-b", "fix/bug", nested)
	idle := filepath.Join(t.TempDir(), "idle")
	gitIn(t, proj, "worktree", "add", "-q", "-b", "idle", idle)
	if err := os.WriteFile(filepath.Join(nested, "a.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &route.Route{Dir: filepath.Join(proj, ".herdsman", "r-2026-10-24")}
	got := routeDiffs(context.Background(), r, []worker{
		{name: "im-fix", dir: filepath.Join(nested, "sub")},
		{name: "orchestrator", dir: proj},
		{name: "elsewhere", dir: t.TempDir()},
	})
	if len(got) != 2 {
		t.Fatalf("sources = %+v", got)
	}
	wt, co := got[0], got[1]
	if wt.Kind != "worktree" || wt.Label != "fix/bug" || !slices.Equal(wt.Agents, []string{"im-fix"}) || wt.Diff == nil || len(wt.Diff.Files) != 1 {
		t.Fatalf("worktree = %+v %+v", wt, wt.Diff)
	}
	if co.Kind != "checkout" || !slices.Equal(co.Agents, []string{"orchestrator"}) {
		t.Fatalf("checkout = %+v", co)
	}
}

// A worktree whose place git's list does not tell spoils no other. An agent in
// it is not one of the checkout around it: it has a source that says why it has
// no diff. The reason is in the log, once for as long as it stays the same.
func TestRouteDiffsNameAnUnresolvedWorktree(t *testing.T) {
	proj := t.TempDir()
	gitIn(t, proj, "init", "-q", "-b", "main")
	gitIn(t, proj, "commit", "-q", "--allow-empty", "-m", "base")
	nested := func(name string) string { return filepath.Join(proj, ".claude", "worktrees", name) }
	unresolved := map[string]string{nested("one"): "tree", nested("two"): "tree", nested("fine"): ""}
	for tree := range unresolved {
		gitIn(t, proj, "worktree", "add", "-q", "-b", filepath.Base(tree), tree)
	}
	oldgittest.List(t, proj, unresolved)
	for _, name := range []string{"one", "two"} {
		stand := filepath.Join(proj, ".git", "worktrees", name, "tree")
		if err := os.MkdirAll(filepath.Join(stand, ".git"), 0o755); err != nil { // for git, a worktree stands there
			t.Fatal(err)
		}
	}
	// A worktree of another repository is no matter of this project's list.
	other := t.TempDir()
	gitIn(t, other, "init", "-q", "-b", "main")
	gitIn(t, other, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, other, "worktree", "add", "-q", "--detach", nested("foreign"))
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	r := &route.Route{Dir: filepath.Join(proj, ".herdsman", "r-2026-10-24")}
	at := []worker{
		{name: "im-one", dir: filepath.Join(nested("one"), "sub")},
		{name: "rv-one", dir: nested("one")},
		{name: "im-fine", dir: nested("fine")},
		{name: "guest", dir: nested("foreign")},
		{name: "orchestrator", dir: proj},
	}
	if err := os.Mkdir(at[0].dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var got []DiffSource
	for range 3 {
		got = routeDiffs(context.Background(), r, at)
	}
	want := []struct {
		kind, label string
		agents      []string
		diff        bool
	}{
		{"worktree", "fine", []string{"im-fine"}, true},
		{"worktree", "one", []string{"im-one", "rv-one"}, false},
		{"checkout", "Project checkout", []string{"guest", "orchestrator"}, true},
	}
	if len(got) != len(want) {
		t.Fatalf("sources = %+v", got)
	}
	for i, w := range want {
		g := got[i]
		if g.Kind != w.kind || g.Label != w.label || !slices.Equal(g.Agents, w.agents) || (g.Diff != nil) != w.diff || (g.Error == "") != w.diff {
			t.Errorf("source %d = %+v, want %+v", i, g, w)
		}
	}
	if n := strings.Count(logged.String(), "can be"); n != 2 {
		t.Errorf("the log names %d reasons:\n%s", n, logged.String())
	}
}

// Whether a checkout is a linked worktree is what git's own file says, and not the name of a
// folder above it: a project can be in a folder with the name worktrees.
func TestLinkedTreesAreNotToldByAFoldersName(t *testing.T) {
	repo := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitIn(t, dir, "init", "-q", "-b", "main")
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
		return dir
	}
	home := realPath(t.TempDir())
	proj := repo(filepath.Join(home, "worktrees"))
	linked := filepath.Join(proj, "trees", "one")
	gitIn(t, proj, "worktree", "add", "-q", "--detach", linked)
	own := repo(filepath.Join(proj, "vendor", "worktrees")) // another repository inside the project
	outer := repo(filepath.Join(home, "outer"))
	inner := repo(filepath.Join(outer, "worktrees"))
	// The project is a linked worktree, and the main checkout is inside it.
	main, around := repo(filepath.Join(home, "main")), filepath.Join(home, "around")
	gitIn(t, main, "worktree", "add", "-q", "--detach", around)
	moved := filepath.Join(around, "main")
	if err := os.Rename(main, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(around, ".git"), []byte("gitdir: "+filepath.Join(moved, ".git", "worktrees", "around")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]struct{ dir, root, common, tree string }{
		"the project":                        {proj, proj, filepath.Join(proj, ".git"), ""},
		"a linked worktree of it":            {filepath.Join(linked, "sub"), proj, filepath.Join(proj, ".git"), linked},
		"another repository in it":           {own, proj, filepath.Join(own, ".git"), ""},
		"another repository named worktrees": {inner, outer, filepath.Join(inner, ".git"), ""},
		"the main checkout in a linked one":  {moved, around, filepath.Join(moved, ".git"), ""},
	} {
		if got := commonGitDir(k.dir); got != k.common {
			t.Errorf("%s: the common folder is %q, want %q", name, got, k.common)
		}
		if got := linkedTreeBetween(k.dir, k.root); got != k.tree {
			t.Errorf("%s: the linked worktree is %q, want %q", name, got, k.tree)
		}
	}
}

func TestWorkersPreferTheRouteName(t *testing.T) {
	str := func(s string) *string { return &s }
	snap := herdr.Snapshot{
		Panes: []herdr.Pane{{ID: "w1:p2", Cwd: str("/a"), ForegroundCwd: str("/a/sub")}, {ID: "w1:p3", Cwd: str("/b")}},
		Agents: []herdr.Agent{
			{PaneID: "w1:p2", Name: str("herdr-name")},
			{PaneID: "w1:p3", Agent: str("codex")},
			{PaneID: "w1:p4"}, // no folder known: left out
		},
	}
	r := &route.Route{Tasks: []route.Task{{Task: "auth", Agent: "im-auth", Pane: "w1:p2"}}}
	got := workers(snap, r)
	if !slices.Equal(got, []worker{{"im-auth", "/a/sub"}, {"codex", "/b"}}) {
		t.Fatalf("workers = %+v", got)
	}
}

func TestWorktreeDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	for cell, want := range map[string]string{
		"../wt-auth":               "/p/wt-auth",
		"/abs/wt":                  "/abs/wt",
		"<repo>/.herdsman/wt/x":    "/p/proj/.herdsman/wt/x",
		"~/wt":                     filepath.Join(home, "wt"),
		".claude/worktrees/x/../y": "/p/proj/.claude/worktrees/y",
	} {
		if got := worktreeDir("/p/proj", cell); got != want {
			t.Errorf("worktreeDir(%q) = %q, want %q", cell, got, want)
		}
	}
}

func TestRouteDiffEndpoint(t *testing.T) {
	f := newFixture(t)
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+routeID(f.routeDir, "t-2026-10-24"), "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unpaired: %d", res.StatusCode)
	}
	if res := f.request(t, http.MethodGet, "/api/route/diff?route=nope", "", f.authed); res.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route: %d", res.StatusCode)
	}
	res := f.request(t, http.MethodGet, "/api/route/diff?route="+routeID(f.routeDir, "t-2026-10-24"), "", f.authed)
	var body struct{ Sources []DiffSource }
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil || res.StatusCode != 200 {
		t.Fatalf("status %d: %v", res.StatusCode, err)
	}
	// The fixture's project is not a git repository: one source, with the error.
	if len(body.Sources) != 1 || body.Sources[0].ID != "project" || body.Sources[0].Error == "" {
		t.Fatalf("sources = %+v", body.Sources)
	}
	hdr := map[string]string{"Authorization": f.authed["Authorization"], "If-None-Match": res.Header.Get("ETag")}
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+routeID(f.routeDir, "t-2026-10-24"), "", hdr); res.StatusCode != http.StatusNotModified {
		t.Fatalf("repeat: %d, want 304", res.StatusCode)
	}
}

// /api/route/diff revalidates on an ETag over the redacted bytes: two diffs
// that differ only inside a hidden value get the same ETag, a visible change
// gets a new one, and a repeat read is a bodyless 304.
func TestRouteDiffETagOverRedactedText(t *testing.T) {
	f := newFixture(t)
	const otherSecret = "sk-other-Secret-value-97"
	f.setRedactor(t, secrets.NewRedactor(testSecret, otherSecret))
	f.srv.diffTTL = 0
	var body []byte
	prev := diffCompute
	diffCompute = func(context.Context, *RouteView, func() State) ([]byte, error) {
		return body, nil
	}
	t.Cleanup(func() { diffCompute = prev })
	diffBody := func(patch string) []byte {
		b, err := json.Marshal(map[string]any{"sources": []map[string]any{{
			"id": "project", "kind": "checkout", "label": "Project checkout",
			"diff": map[string]any{
				"base": "main", "head": "main",
				"files": []map[string]any{{"path": "a.txt", "status": "M", "add": 1}},
				"patch": patch,
			},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	q := "/api/route/diff?route=" + routeID(f.routeDir, "t-2026-10-24")
	body = diffBody("@@ -1 +1,2 @@\n base\n+key " + testSecret + "\n")
	res := f.request(t, http.MethodGet, q, "", f.authed)
	got, _ := io.ReadAll(res.Body)
	etag := res.Header.Get("ETag")
	if res.StatusCode != http.StatusOK || etag == "" || bytes.Contains(got, []byte(testSecret)) || !bytes.Contains(got, []byte(secrets.Marker)) {
		t.Fatalf("status %d etag %q body %s", res.StatusCode, etag, got)
	}
	if res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("cache-control = %q", res.Header.Get("Cache-Control"))
	}
	res = f.request(t, http.MethodGet, q, "", map[string]string{"Authorization": f.authed["Authorization"], "If-None-Match": etag})
	if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusNotModified || len(b) != 0 {
		t.Fatalf("repeat: %d, %d bytes", res.StatusCode, len(b))
	}
	// Only the hidden value changes: the browser gets the same bytes, so the tag stays.
	body = diffBody("@@ -1 +1,2 @@\n base\n+key " + otherSecret + "\n")
	res = f.request(t, http.MethodGet, q, "", f.authed)
	got, _ = io.ReadAll(res.Body)
	if gotTag := res.Header.Get("ETag"); gotTag != etag {
		t.Fatalf("ETag over raw bytes differs: %q vs %q (body %s)", gotTag, etag, got)
	}
	if bytes.Contains(got, []byte(otherSecret)) || !bytes.Contains(got, []byte(secrets.Marker)) {
		t.Fatalf("body = %s", got)
	}
	// A visible change gets a new tag.
	body = diffBody("@@ -1 +1,2 @@\n base\n+key " + otherSecret + " more\n")
	res = f.request(t, http.MethodGet, q, "", f.authed)
	if gotTag := res.Header.Get("ETag"); gotTag == etag {
		t.Fatal("a visible change kept the ETag")
	}
}
