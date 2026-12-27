package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

// maxRoutes bounds how many route folders are read on each refresh.
const maxRoutes = 8

// eventLog is how many recent events a new browser gets on connect.
const eventLog = 200

// structural lists the herdr events that need no pane id; any of them
// triggers a fresh snapshot.
var structural = []string{
	"workspace.created", "workspace.closed", "workspace.renamed",
	"tab.created", "tab.closed", "tab.renamed", "tab.focused",
	"pane.created", "pane.closed", "pane.updated", "pane.focused", "pane.moved",
	"pane.exited", "pane.agent_detected", "layout.updated",
}

// Entry is one line of the activity stream: a herdr event or a web action.
type Entry struct {
	At     time.Time       `json:"at"`
	Source string          `json:"source"` // "herdr" or "web"
	Kind   string          `json:"kind"`
	PaneID string          `json:"pane_id,omitempty"`
	Status string          `json:"status,omitempty"` // the agent status a status event moved to
	Failed bool            `json:"failed,omitempty"` // it moved to an error; see takeErrors
	Text   string          `json:"text,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// RouteView is a route as the browser sees it.
type RouteView struct {
	*route.Route
	// ID names the route in links and requests: its folder name and a short
	// hash of its full path. It depends on nothing else, so it stays the same
	// when another project's route of the same name comes or goes.
	ID   string `json:"id"`
	Live bool   `json:"live"`
	// LiveUnknown says that Live is false only because nobody could tell.
	LiveUnknown bool `json:"live_unknown,omitempty"`
	// OlderRunState counts the run-state lines before RunState, which keeps
	// the newest runStateKept only; GET /api/route/runstate pages them (A24).
	OlderRunState int `json:"older_run_state,omitempty"`
	// RunStateFrom is the index of the oldest record the view pages to: the
	// view holds the newest route.Window records; older ones are read in
	// the route file.
	RunStateFrom int `json:"run_state_from,omitempty"`
	// History names the run state's history (route.Tail.History): the
	// browser keeps older lines it paged only while it stays the same.
	History string `json:"history"`
	// tail is the parse this view was made from: older lines are paged from
	// that snapshot of the file, and refused once the file changed.
	tail *route.Tail
}

// runStateKept bounds the run-state lines the hub holds per route.
const runStateKept = 100

// routeID is the ID of the route in folder dir.
func routeID(dir, name string) string {
	sum := sha256.Sum256([]byte(dir))
	return name + "~" + hex.EncodeToString(sum[:3])
}

// findRoute is the route with this ID, or nil.
func findRoute(rs []RouteView, id string) *RouteView {
	for i := range rs {
		if rs[i].ID == id {
			return &rs[i]
		}
	}
	return nil
}

// State is everything the browser renders, sent whole on every change.
type State struct {
	Herdr    herdr.Pong     `json:"herdr"`
	Snapshot herdr.Snapshot `json:"snapshot"`
	Routes   []RouteView    `json:"routes"`
	Error    string         `json:"error,omitempty"`
	// Notice says what a current snapshot lacks; Error is for one that is old.
	Notice string `json:"notice,omitempty"`
	// Backend names the server, and Actions what the app may offer for its
	// terminals. This server refuses the rest itself.
	Backend string   `json:"backend"`
	Actions []string `json:"actions"`
	// The panes and workspaces whose agent reports an error; see takeErrors.
	FailedPanes      []string `json:"failed_panes,omitempty"`
	FailedWorkspaces []string `json:"failed_workspaces,omitempty"`
}

// refreshEvery is how often the hub reads herdr and the route folders
// while a browser watches, so a route file's change shows within seconds.
const refreshEvery = 3 * time.Second

type Hub struct {
	client     Backend
	events     subscriber // client itself, or nil when it sends none
	pong       herdr.Pong
	routeDirs  []string // from --route; searched before pane folders
	refreshReq chan struct{}
	// panesChanged wakes statusLoop when the set of agent panes changes.
	panesChanged chan struct{}
	every        time.Duration // refreshEvery; tests shorten it
	// The event stream's retry: retryBase doubling up to retryMax, waited
	// through retryWait (time.After); tests shorten and watch them.
	retryBase, retryMax time.Duration
	retryWait           func(time.Duration) <-chan time.Time

	// refreshMu serializes refreshes; last is when the latest one ended, as
	// UnixNano so a fresh check reads it without taking refreshMu, which a
	// slow snapshot may hold for seconds.
	refreshMu sync.Mutex
	last      atomic.Int64
	// loaded says whether a snapshot has ever been written: until it has,
	// every read is stale, so the first read blocks for the first snapshot
	// instead of serving the zero State.
	loaded    atomic.Bool
	lastPanes []string
	// routes caches each route folder's parsed file by its size and time,
	// so an unchanged route is not read again (A24); refreshMu guards it.
	routes map[string]cachedRoute

	mu      sync.Mutex
	state   State
	encoded []byte
	entries []Entry
	// entryEnc is entries as the stream sends them, built when a browser
	// connects and dropped when an entry is logged, so the hot path only
	// appends and connect is the one that pays for the frame.
	entryEnc []byte
	subs     map[chan message]struct{}
}

type message struct {
	event string
	data  []byte
}

func NewHub(b Backend, pong herdr.Pong, routeDirs []string) *Hub {
	ev, _ := b.(subscriber)
	return &Hub{
		client: b, events: ev, pong: pong, routeDirs: routeDirs,
		refreshReq:   make(chan struct{}, 1),
		panesChanged: make(chan struct{}, 1),
		every:        refreshEvery,
		retryBase:    time.Second,
		retryMax:     30 * time.Second,
		retryWait:    time.After,
		subs:         map[chan message]struct{}{},
	}
}

// Run keeps the state current until ctx ends.
func (h *Hub) Run(ctx context.Context) {
	h.refresh(ctx)
	if h.events != nil {
		go h.subscribeLoop(ctx, func(context.Context) []map[string]any {
			subs := make([]map[string]any, len(structural))
			for i, t := range structural {
				subs[i] = map[string]any{"type": t}
			}
			return subs
		}, nil)
		go h.statusLoop(ctx)
	} else if w, ok := h.client.(Watcher); ok {
		go h.watchLoop(ctx, w)
	}
	tick := time.NewTicker(h.every)
	defer tick.Stop()
	// debounce coalesces a burst of refresh requests (a split fires created,
	// updated and layout at once) into one refresh, on a timer that is
	// reached for again instead of one allocated per burst.
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	defer debounce.Stop()
	debounced := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.refreshReq:
			if !debounced {
				debounced = true
				debounce.Reset(100 * time.Millisecond)
			}
		case <-debounce.C:
			debounced = false
			h.refresh(ctx)
		case <-tick.C:
			// Nobody watches: skip the herdr call and the route folder walk.
			// herdr's events still refresh, and the next browser or request
			// reads a fresh state (see fresh).
			if h.watched() {
				h.refresh(ctx)
			}
		}
	}
}

// watched says whether a browser follows the live stream.
func (h *Hub) watched() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs) > 0
}

// fresh refreshes the state when no refresh ran for one period, which
// happens only while no browser watched, and once before the first snapshot
// is in: it never touches refreshMu unless the state is stale, so a routine
// request does not wait behind a refresh.
func (h *Hub) fresh() {
	if h.loaded.Load() && time.Since(time.Unix(0, h.last.Load())) < h.every {
		return
	}
	staleBarrier()
	h.refreshIfStale(context.Background())
}

// refreshIfStale refreshes when no refresh ended since it was found stale:
// callers that all found it stale queue here, and only the first runs the
// snapshot; the others find it fresh and read the state it wrote.
func (h *Hub) refreshIfStale(ctx context.Context) {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	if h.loaded.Load() && time.Since(time.Unix(0, h.last.Load())) < h.every {
		return
	}
	h.refreshLocked(ctx)
}

// staleBarrier runs between finding the state stale and refreshing it; tests
// hold every caller there to prove they share one refresh.
var staleBarrier = func() {}

// Refresh asks for a new snapshot soon.
func (h *Hub) Refresh() {
	select {
	case h.refreshReq <- struct{}{}:
	default:
	}
}

// watchLoop follows a backend that keeps its own connection, so an error is one
// that reconnecting did not help. The next snapshot shows it, and it is tried
// again slowly.
func (h *Hub) watchLoop(ctx context.Context, w Watcher) {
	said := ""
	for ctx.Err() == nil {
		err := w.Watch(ctx, func(ev *herdr.Event) {
			if ev != nil {
				h.record(*ev)
			}
			h.Refresh()
		})
		if ctx.Err() != nil {
			return
		}
		h.Refresh()
		if now := fmt.Sprint(err); now != said {
			said = now
			log.Printf("event stream ended: %s; trying again every %s", now, h.retryMax)
		}
		select {
		case <-h.retryWait(h.retryMax):
		case <-ctx.Done():
		}
	}
}

func (h *Hub) subscribeLoop(ctx context.Context, subs func(context.Context) []map[string]any, stop <-chan struct{}) {
	backoff := h.retryBase
	for ctx.Err() == nil {
		sctx, cancel := context.WithCancel(ctx)
		if stop != nil {
			go func() {
				select {
				case <-stop:
					cancel()
				case <-sctx.Done():
				}
			}()
		}
		err := h.events.Subscribe(sctx, subs(sctx), func(ev herdr.Event) {
			backoff = h.retryBase
			h.record(ev)
			h.Refresh()
		})
		cancel()
		if stop != nil {
			select {
			case <-stop:
				return
			default:
			}
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("herdr event stream ended: %v; retrying in %s", err, backoff)
		select {
		case <-h.retryWait(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, h.retryMax)
	}
}

// statusLoop keeps one subscription to the status changes of every agent
// pane, and starts a new one when the set of agent panes changes, because
// herdr only offers that event per pane. A refresh that sees the set change
// wakes it; nothing else does.
func (h *Hub) statusLoop(ctx context.Context) {
	var current []string
	var stop chan struct{}
	for {
		panes := h.agentPanes()
		if !slices.Equal(panes, current) {
			if stop != nil {
				close(stop)
				stop = nil
			}
			current = panes
			if len(panes) > 0 {
				stop = make(chan struct{})
				subs := make([]map[string]any, len(panes))
				for i, p := range panes {
					subs[i] = map[string]any{"type": "pane.agent_status_changed", "pane_id": p}
				}
				go h.subscribeLoop(ctx, func(context.Context) []map[string]any { return subs }, stop)
			}
		}
		select {
		case <-ctx.Done():
			if stop != nil {
				close(stop)
			}
			return
		case <-h.panesChanged:
		}
	}
}

func (h *Hub) agentPanes() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return panesOf(h.state.Snapshot)
}

func panesOf(s herdr.Snapshot) []string {
	out := make([]string, 0, len(s.Agents))
	for _, a := range s.Agents {
		out = append(out, a.PaneID)
	}
	sort.Strings(out)
	return out
}

func (h *Hub) record(ev herdr.Event) {
	e := Entry{At: time.Now(), Source: "herdr", Kind: ev.Event, Data: ev.Data}
	var d struct {
		PaneID      string `json:"pane_id"`
		AgentStatus string `json:"agent_status"`
		Pane        struct {
			PaneID string `json:"pane_id"`
		} `json:"pane"`
	}
	if json.Unmarshal(ev.Data, &d) == nil {
		e.PaneID, e.Status = d.PaneID, d.AgentStatus
		if e.Status == string(runtime.ProgramError) {
			e.Status, e.Failed, e.Data = string(runtime.ProgramUnknown), true, nil
		}
		if e.PaneID == "" {
			e.PaneID = d.Pane.PaneID
		}
	}
	h.Log(e)
}

// Log adds an entry to the activity stream and sends it to every browser.
func (h *Hub) Log(e Entry) {
	b, _ := json.Marshal(e)
	h.mu.Lock()
	h.entries = append(h.entries, e)
	if len(h.entries) > eventLog {
		h.entries = h.entries[len(h.entries)-eventLog:]
	}
	// The frame a browser reads on connect is built on that connect: entries
	// come far more often than connections, so this is the hot path.
	h.entryEnc = nil
	h.mu.Unlock()
	h.broadcast(message{"entry", b})
}

func (h *Hub) refresh(ctx context.Context) {
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	h.refreshLocked(ctx)
}

// refreshLocked reads herdr and the route folders; refreshMu must be held.
func (h *Hub) refreshLocked(ctx context.Context) {
	// Closed over, not passed: the time is when the refresh ended, and a
	// defer would otherwise take it before the snapshot runs. loaded is set
	// under the same defer, after the state it promises is written.
	defer func() {
		h.loaded.Store(true)
		h.last.Store(time.Now().UnixNano())
	}()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	snap, err := h.client.Snapshot(cctx)
	name := backendName(h.client)
	st := State{Herdr: h.pong, Backend: name, Actions: runtime.Actions(name)}
	st.FailedPanes, st.FailedWorkspaces = takeErrors(&snap)
	st.Snapshot = snap
	if err != nil {
		if _, ok := errors.AsType[*PartialError](err); ok {
			st.Notice = err.Error()
		} else {
			h.mu.Lock()
			st.Snapshot, st.FailedPanes, st.FailedWorkspaces = h.state.Snapshot, h.state.FailedPanes, h.state.FailedWorkspaces
			h.mu.Unlock()
			st.Error = err.Error()
		}
	}
	st.Routes = h.loadRoutes(st.Snapshot)
	b, _ := json.Marshal(st)
	h.mu.Lock()
	changed := !bytes.Equal(b, h.encoded)
	h.state, h.encoded = st, b
	h.mu.Unlock()
	if changed {
		h.broadcast(message{"state", b})
	}
	if panes := panesOf(st.Snapshot); !slices.Equal(panes, h.lastPanes) {
		h.lastPanes = panes
		select {
		case h.panesChanged <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) loadRoutes(snap herdr.Snapshot) []RouteView {
	starts := slices.Clone(h.routeDirs)
	for _, p := range snap.Panes {
		if p.Cwd != nil {
			starts = append(starts, *p.Cwd)
		}
	}
	owner, owned := h.client.(RouteOwner)
	dirs := slices.Clone(h.routeDirs)
	if owned {
		running := owner.RouteDirs()
		dirs, starts = addDirs(dirs, running), append(starts, running...)
	}
	dirs = addDirs(dirs, route.Find(starts))
	if len(dirs) > maxRoutes {
		dirs = dirs[:maxRoutes]
	}
	panes := map[string]bool{}
	for _, p := range snap.Panes {
		panes[p.ID] = true
	}
	agentAt := map[string]string{}
	for _, a := range snap.Agents {
		if a.Name != nil {
			agentAt[a.PaneID] = *a.Name
		}
	}
	// dirs is newest first, so a pane id that an old route also names (pane
	// ids are reused) counts for the newest route only.
	claimed := map[string]bool{}
	var out []RouteView
	for _, d := range dirs {
		tail, ok := h.loadRoute(d)
		if !ok {
			continue
		}
		// The parsed file is shared between refreshes; the folder's file
		// list is read each time, so a new document shows without a change
		// to the route file. The walk is one: a parse that reread the file
		// left its list empty for this one, and a cached parse holds the
		// list it was read with for this cycle only.
		cp := *tail.Route
		cp.Files = listRouteFiles(d)
		r := &cp
		var live, unknown bool
		if owned {
			team := owner.RouteTeam(r.Dir)
			live, unknown = len(team.Members) > 0, team.Unknown
			placeTeam(r, team.Members)
		} else {
			live = isLive(r, panes, agentAt, claimed)
		}
		out = append(out, RouteView{Route: r, ID: routeID(r.Dir, r.Name), Live: live, LiveUnknown: unknown,
			OlderRunState: tail.Total - len(r.RunState), RunStateFrom: tail.From(), History: tail.History(), tail: tail})
	}
	for d := range h.routes {
		if !slices.Contains(dirs, d) {
			delete(h.routes, d)
		}
	}
	return out
}

// addDirs appends the folders that are not in the list yet, by any path.
func addDirs(dirs, more []string) []string {
	if len(dirs) == 0 {
		return more
	}
	real := func(d string) string {
		if p, err := filepath.EvalSymlinks(d); err == nil {
			return p
		}
		return filepath.Clean(d)
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		seen[real(d)] = true
	}
	for _, d := range more {
		if p := real(d); !seen[p] {
			seen[p] = true
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// listRouteFiles lists a route folder's files for a view; tests count the
// walks through it.
var listRouteFiles = route.ListFiles

// cachedRoute is one parsed route file and the size and time it had.
type cachedRoute struct {
	info os.FileInfo
	tail *route.Tail
}

// loadRoute reads a route folder's file only when its identity, size,
// time or change time changed since the last refresh, or while the parse
// still owes block checks after a change (route.Tail.Unverified); and then
// only what was appended when it grew (route.LoadBounded). The run state
// keeps the newest runStateKept.
func (h *Hub) loadRoute(dir string) (*route.Tail, bool) {
	st, err := os.Stat(filepath.Join(dir, route.RouteFile))
	if err != nil {
		delete(h.routes, dir)
		return nil, false
	}
	c, ok := h.routes[dir]
	if !ok || !route.SameState(c.info, st) || c.tail.Unverified() {
		tail, err := route.LoadBoundedWithoutFiles(dir, runStateKept, c.tail)
		if err != nil {
			delete(h.routes, dir)
			return nil, false
		}
		if h.routes == nil {
			h.routes = map[string]cachedRoute{}
		}
		c = cachedRoute{info: st, tail: tail}
		h.routes[dir] = c
	}
	return c.tail, true
}

// isLive says whether a route's agents run now: a task row whose agent name
// runs in the row's pane, or an orchestrator pane no newer route claimed.
func isLive(r *route.Route, panes map[string]bool, agentAt map[string]string, claimed map[string]bool) bool {
	live := false
	for _, t := range r.Tasks {
		// A newer route that names the same pane owns it, even when the agent's name is reused too.
		if t.Pane != "" && t.Agent != "" && agentAt[t.Pane] == t.Agent && !claimed[t.Pane] {
			live = true
		}
	}
	if !live && r.OrchestratorPane != "" && panes[r.OrchestratorPane] && !claimed[r.OrchestratorPane] {
		live = true
	}
	if live {
		claimed[r.OrchestratorPane] = true
		for _, t := range r.Tasks {
			claimed[t.Pane] = true
		}
	}
	return live
}

// Current returns the latest state.
func (h *Hub) Current() State {
	h.fresh()
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

func (h *Hub) subscribe() (chan message, []byte, []byte) {
	h.fresh()
	ch := make(chan message, 64)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs[ch] = struct{}{}
	// Always a frame, even with no entries: a browser reconnecting to a
	// restarted server clears the log it kept instead of showing it as this
	// run's. An empty list is "[]", which the app reads as no entries.
	if h.entryEnc == nil {
		h.entryEnc = []byte("[]")
		if len(h.entries) > 0 {
			h.entryEnc, _ = json.Marshal(h.entries)
		}
	}
	return ch, h.encoded, h.entryEnc
}

func (h *Hub) unsubscribe(ch chan message) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

func (h *Hub) broadcast(m message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- m:
		default:
			// A stalled browser would miss this state for good if the session
			// then goes quiet, so its stream ends: it reconnects and starts
			// from the current snapshot.
			delete(h.subs, ch)
			close(ch)
		}
	}
}
