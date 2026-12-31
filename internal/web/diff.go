package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitdiff"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/route"
)

// DiffSource is the code change of one task of a route, of a worktree an
// agent works in, or of the project checkout the route lives in.
type DiffSource struct {
	ID     string        `json:"id"`
	Kind   string        `json:"kind"` // "task", "worktree" or "checkout"
	Label  string        `json:"label"`
	Task   string        `json:"task,omitempty"`
	Agent  string        `json:"agent,omitempty"`
	Branch string        `json:"branch,omitempty"`
	Dir    string        `json:"dir,omitempty"`
	Agents []string      `json:"agents,omitempty"` // agent panes working in this folder now
	Diff   *gitdiff.Diff `json:"diff,omitempty"`
	Error  string        `json:"error,omitempty"`
}

// worker is an agent pane and the folder it works in.
type worker struct {
	name, dir string
}

// workers names every agent pane and its folder: the route's name for it if
// the task table has one, else herdr's.
func workers(snap herdr.Snapshot, r *route.Route) []worker {
	byPane := map[string]string{}
	for _, t := range r.Tasks {
		if t.Agent != "" && t.Pane != "" {
			byPane[t.Pane] = t.Agent
		}
	}
	panes := map[string]herdr.Pane{}
	for _, p := range snap.Panes {
		panes[p.ID] = p
	}
	var out []worker
	for _, a := range snap.Agents {
		w := worker{name: byPane[a.PaneID]}
		for _, n := range []*string{a.Name, a.DisplayAgent, a.Agent} {
			if w.name == "" && n != nil {
				w.name = *n
			}
		}
		if w.name == "" {
			w.name = a.PaneID
		}
		p := panes[a.PaneID]
		for _, d := range []*string{p.ForegroundCwd, p.Cwd, a.Cwd} {
			if w.dir == "" && d != nil {
				w.dir = *d
			}
		}
		if w.dir != "" {
			out = append(out, w)
		}
	}
	return out
}

// realPath resolves symlinks (macOS /tmp is /private/tmp) so folders compare.
// A folder that does not exist (yet) resolves through its nearest parent that does.
func realPath(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

func within(dir, root string) bool {
	return dir == root || strings.HasPrefix(dir, root+string(filepath.Separator))
}

// errUnlisted is the reason that a worktree has no diff.
var errUnlisted = errors.New("git's list of worktrees does not say where this one is; the log of herdsman web has the reason")

// commonGitDir is the git directory that the checkout around dir shares with its
// linked worktrees, or "" when there is no checkout.
func commonGitDir(dir string) string {
	for {
		if gitDir, ok := gitrefs.FindGitDir(dir); ok {
			if filepath.Base(filepath.Dir(gitDir)) == "worktrees" {
				gitDir = filepath.Dir(filepath.Dir(gitDir))
			}
			return realPath(gitDir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// linkedTreeBetween is the linked worktree that holds dir, is inside root and is
// of the same repository, or "" when there is none.
func linkedTreeBetween(dir, root string) string {
	for ; dir != root && within(dir, root); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
			continue
		}
		gitDir, ok := gitrefs.FindGitDir(dir)
		if ok && filepath.Base(filepath.Dir(gitDir)) == "worktrees" && commonGitDir(dir) == commonGitDir(root) {
			return dir
		}
	}
	return ""
}

// unresolvedLogged has, for each project, the reasons that were logged last: the
// page asks every few seconds.
var unresolvedLogged sync.Map

// logUnresolved writes down why worktrees are missing from a project's diffs,
// again only when that changed.
func logUnresolved(project string, reasons []error) {
	text := ""
	if len(reasons) > 0 {
		text = errors.Join(reasons...).Error()
	}
	if before, _ := unresolvedLogged.Swap(project, text); text != "" && before != text {
		log.Printf("herdsman web: worktrees of %s without a diff: %s", project, text)
	}
}

// routeDiffs reads, for each task with a worktree or a branch, what it
// changed against the base branch; then each other worktree of the project
// that an agent works in; then the project checkout itself.
func routeDiffs(ctx context.Context, r *route.Route, ws []worker) []DiffSource {
	project := filepath.Dir(filepath.Dir(r.Dir))            // <project>/.herdsman/<route>
	trees, unresolved, _ := gitdiff.Worktrees(ctx, project) // none when the project is not a repository
	logUnresolved(project, unresolved)
	roots := []string{realPath(project)}
	for _, t := range trees {
		if !t.Prunable {
			roots = append(roots, realPath(t.Path))
		}
	}
	// Each agent belongs to the deepest work tree holding its folder, so one
	// in a worktree nested inside the checkout is not counted for both.
	agentsIn := map[string][]string{}
	var unlisted []string // worktrees with an agent that the list does not place
	for _, w := range ws {
		dir, best := realPath(w.dir), ""
		for _, root := range roots {
			if within(dir, root) && len(root) > len(best) {
				best = root
			}
		}
		if best != "" && len(unresolved) > 0 {
			if tree := linkedTreeBetween(dir, best); tree != "" {
				best = tree
				if !slices.Contains(unlisted, tree) {
					unlisted = append(unlisted, tree)
				}
			}
		}
		if best != "" && !slices.Contains(agentsIn[best], w.name) {
			agentsIn[best] = append(agentsIn[best], w.name)
		}
	}

	var out []DiffSource
	seen := map[string]bool{}
	add := func(src DiffSource, d *gitdiff.Diff, err error) {
		src.Diff = d
		if err != nil {
			src.Error = err.Error()
		}
		out = append(out, src)
	}
	for _, t := range r.Tasks {
		src := DiffSource{ID: "task:" + t.Task, Kind: "task", Label: t.Task, Task: t.Task, Agent: t.Agent, Branch: t.Branch}
		switch {
		case t.Worktree != "":
			src.Dir = worktreeDir(project, t.Worktree)
			key := realPath(src.Dir)
			if seen[key] {
				continue
			}
			seen[key] = true
			src.Agents = agentsIn[key]
			d, err := gitdiff.Worktree(ctx, src.Dir, "")
			add(src, d, err)
		case t.Branch != "":
			if seen["branch:"+t.Branch] {
				continue
			}
			seen["branch:"+t.Branch] = true
			src.Dir = project
			d, err := gitdiff.Branch(ctx, project, t.Branch, "")
			add(src, d, err)
		}
	}
	main := realPath(project)
	for _, t := range trees {
		key := realPath(t.Path)
		if t.Prunable || key == main || seen[key] || len(agentsIn[key]) == 0 {
			continue
		}
		seen[key] = true
		label := t.Branch
		if label == "" {
			label = filepath.Base(t.Path)
		}
		src := DiffSource{ID: "worktree:" + t.Path, Kind: "worktree", Label: label, Branch: t.Branch, Dir: t.Path, Agents: agentsIn[key]}
		d, err := gitdiff.Worktree(ctx, t.Path, "")
		add(src, d, err)
	}
	for _, tree := range unlisted {
		if !seen[tree] {
			add(DiffSource{ID: "worktree:" + tree, Kind: "worktree", Label: filepath.Base(tree), Dir: tree, Agents: agentsIn[tree]}, nil, errUnlisted)
		}
	}
	if !seen[main] {
		src := DiffSource{ID: "project", Kind: "checkout", Label: "Project checkout", Dir: project, Agents: agentsIn[main]}
		d, err := gitdiff.Worktree(ctx, project, "")
		add(src, d, err)
	}
	return out
}

// worktreeDir resolves a task table's worktree cell: absolute, under the
// home folder, under the project (`<repo>/…`), or relative to the project.
func worktreeDir(project, cell string) string {
	cell = strings.TrimSpace(cell)
	switch {
	case strings.HasPrefix(cell, "~/"):
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, cell[2:])
		}
	case strings.HasPrefix(cell, "<repo>/"):
		return filepath.Join(project, cell[len("<repo>/"):])
	case filepath.IsAbs(cell):
		return filepath.Clean(cell)
	}
	return filepath.Join(project, cell)
}

// diffTTL bounds how long one route's diff answer is shared: a browser
// polls every few seconds and a second tab asks at the same time, and the
// git run costs tens of milliseconds each.
const diffTTL = 3 * time.Second

// diffTimeout bounds one run of the shared git reads, whatever the request
// that started it does.
const diffTimeout = 20 * time.Second

// diffCacheBytes bounds the serialized diff bodies kept across every route.
// One source carries up to gitdiff.MaxPatch of patch text, so a route whose
// tasks span worktrees can reach several MiB; the cap keeps a folder of
// such routes from pinning all of them.
const diffCacheBytes = 32 << 20

// diffCompute runs the git reads for one route view; tests watch it.
var diffCompute = computeRouteDiff

// computeRouteDiff marshals a route's diff sources.
func computeRouteDiff(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
	rt := rv.Route
	st := snap()
	sources := routeDiffs(ctx, rt, workers(st.Snapshot, rt))
	// A git failure is carried in its source, so the marshal would succeed
	// after the run's context ended and hand back an incomplete answer with
	// a nil error. A result whose context ended is an error instead, which
	// the caller neither stores nor serves as a read.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"sources": sources})
}

// flight is one run of a route's diff. Its result is written once, before
// done is closed, so a waiter reads the run it waited on and never a later
// one that started while it was still reading.
type flight struct {
	b    []byte
	err  error
	done chan struct{}
}

// diffAnswer is one route's diff: the run in flight behind it, if any, and
// the last answer read, with when it was read.
type diffAnswer struct {
	run *flight
	b   []byte
	at  time.Time
}

// diffFor returns the route's diff, shared with the callers that ask while
// one is computed and reused for the ttl: it bounds how stale the answer
// may be, not whether git runs again. Within the ttl the answer keeps
// exact git truth, which no file time can promise.
func (s *Server) diffFor(ctx context.Context, rv *RouteView) (b []byte, err error) {
	s.diffMu.Lock()
	a := s.diffs[rv.ID]
	if a == nil {
		a = &diffAnswer{}
		if s.diffs == nil {
			s.diffs = map[string]*diffAnswer{}
		}
		s.diffs[rv.ID] = a
	}
	if run := a.run; run != nil {
		s.diffMu.Unlock()
		select {
		case <-run.done:
			return run.b, run.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if a.b != nil && time.Since(a.at) < s.diffTTL {
		b := a.b
		s.diffMu.Unlock()
		return b, nil
	}
	// A miss releases the bodies past their ttl: the ttl bounds how long
	// the bytes are kept, not only how long they are reused. A hit returns
	// above, so a poll of a reused answer pays one map read and one clock
	// check, not a sweep over every route.
	s.dropExpiredLocked(time.Now())
	run := &flight{done: make(chan struct{})}
	a.run = run
	s.diffMu.Unlock()

	// The run is shared, so it may not end because the request that started
	// it did: a closed tab would hand every other caller an empty diff and
	// cache it. It gets its own deadline instead.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diffTimeout)
	defer cancel()
	// The flight is closed in a defer, so it ends however the run does: a
	// panic, which net/http recovers on the leader's own connection, would
	// otherwise leave it open, and every later caller for the route would
	// wait out its deadline on a run that already ended. The panic becomes
	// the run's answer, which is an error, so it is not cached either.
	defer func() {
		if p := recover(); p != nil {
			b, err = nil, fmt.Errorf("diff run panicked: %v", p)
		}
		s.diffMu.Lock()
		run.b, run.err = b, err
		a.run = nil
		if err == nil {
			// A failed run is the caller's answer, not the next one's: only a
			// diff that was read is reused. A body larger than the whole cap
			// is served to the callers waiting on it and dropped here.
			a.b, a.at = nil, time.Time{}
			if len(b) <= diffCacheBytes {
				a.b, a.at = b, time.Now()
				s.fitDiffsLocked()
			}
		}
		close(run.done)
		s.diffMu.Unlock()
	}()
	return s.computeShared(cctx, rv)
}

// dropExpiredLocked releases the answers older than the ttl. The bytes go
// with the reuse; an answer in flight keeps its own bytes in the flight, so
// dropping its previous one loses nothing. s.diffMu must be held.
func (s *Server) dropExpiredLocked(now time.Time) {
	for _, a := range s.diffs {
		if a.b != nil && now.Sub(a.at) >= s.diffTTL {
			a.b, a.at = nil, time.Time{}
		}
	}
}

// fitDiffsLocked drops the oldest answers until the bodies kept fit
// diffCacheBytes. The answer just stored is the newest, so it is evicted
// only when nothing older is left. s.diffMu must be held.
func (s *Server) fitDiffsLocked() {
	total := 0
	for _, a := range s.diffs {
		total += len(a.b)
	}
	for total > diffCacheBytes {
		var old *diffAnswer
		for _, a := range s.diffs {
			if a.b != nil && (old == nil || a.at.Before(old.at)) {
				old = a
			}
		}
		if old == nil {
			return
		}
		total -= len(old.b)
		old.b, old.at = nil, time.Time{}
	}
}

// computeShared runs the git reads for a shared flight, taking one of the
// diff slots for as long as it runs: callers that only wait on it hold none,
// so a second route's polls are not queued behind the first tab's.
func (s *Server) computeShared(ctx context.Context, rv *RouteView) ([]byte, error) {
	select {
	case s.diffSlots <- struct{}{}:
		defer func() { <-s.diffSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	b, err := diffCompute(ctx, rv, s.hub.Current)
	if err != nil {
		return nil, err
	}
	// The answer is redacted once with the shared read, so the ETag covers
	// the bytes the browser gets and a poll does not redact a large diff again.
	if s.cfg.Redactor.Active() {
		return []byte(s.cfg.Redactor.JSON().String(string(b))), nil
	}
	return b, nil
}

// pruneDiffs drops the answers of routes the hub no longer holds.
func (s *Server) pruneDiffs(routes []RouteView) {
	s.diffMu.Lock()
	defer s.diffMu.Unlock()
	if len(s.diffs) == 0 {
		return
	}
	live := make(map[string]bool, len(routes))
	for _, rv := range routes {
		live[rv.ID] = true
	}
	for id, a := range s.diffs {
		if !live[id] && a.run == nil {
			delete(s.diffs, id)
		}
	}
}

// routeDiff serves the code diffs of one route. Reading them runs git a few
// times per task, so one run serves every caller and the read stands for
// the ttl; the ETag is over the redacted bytes and lets a polling browser
// get a bodyless 304 while nothing changes.
func (s *Server) routeDiff(w http.ResponseWriter, r *http.Request) {
	routes := s.hub.Current().Routes
	s.pruneDiffs(routes)
	rv := findRoute(routes, r.URL.Query().Get("route"))
	if rv == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown route"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), diffTimeout)
	defer cancel()
	b, err := s.diffFor(ctx, rv)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if IfNoneMatch(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}
