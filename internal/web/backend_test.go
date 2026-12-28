package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

// readOnly shows one pane and offers nothing else.
type readOnly struct{}

func (readOnly) Snapshot(context.Context) (herdr.Snapshot, error) {
	return herdr.Snapshot{Panes: []herdr.Pane{{ID: "t81"}}, Agents: []herdr.Agent{{PaneID: "t81"}}}, nil
}

func (readOnly) ReadPane(_ context.Context, id string, _ herdr.ReadOptions) (herdr.PaneRead, error) {
	return herdr.PaneRead{PaneID: id, Text: "hello"}, nil
}

// A backend that can only be read is shown, and every way to change something
// is refused by the server itself: an old app could still ask.
func TestAReadOnlyBackendIsShownAndRefusesChanges(t *testing.T) {
	hub := NewHub(readOnly{}, herdr.Pong{}, nil)
	queue := NewQueue(readOnly{}, hub)
	srv := NewServer(readOnly{}, hub, queue, Config{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go hub.Run(ctx)
	go queue.Run(ctx)
	if st := hub.Current(); len(st.Snapshot.Panes) != 1 || st.Error != "" {
		t.Fatalf("state %+v", st)
	}

	read := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/pane/t81", nil)
	read.SetPathValue("id", "t81")
	w := httptest.NewRecorder()
	srv.pane(w, read)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hello") {
		t.Errorf("read: %d %s", w.Code, w.Body)
	}

	for body, handler := range map[string]http.HandlerFunc{
		`{"type":"prompt","pane":"t81","text":"x"}`:           srv.action,
		`{"type":"input","pane":"t81","text":"x"}`:            srv.action,
		`{"type":"keys","pane":"t81","keys":["enter"]}`:       srv.action,
		`{"type":"scroll","pane":"t81","lines":3}`:            srv.action,
		`{"type":"close","pane":"t81","force":true}`:          srv.action,
		`{"type":"start","pane":"t81","kind":"claude"}`:       srv.action,
		`{"role":"orchestrator","route_name":"r","kind":"x"}`: srv.createRoute,
	} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body)))
		var res struct{ Code, Error string }
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != http.StatusForbidden || res.Code != codeReadOnly || res.Error == "" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

// watched is a backend that says when it changed, and lacks something.
type watched struct {
	readOnly
	changed chan struct{}
	status  atomic.Value
}

func (w *watched) Snapshot(context.Context) (herdr.Snapshot, error) {
	return herdr.Snapshot{Agents: []herdr.Agent{{PaneID: "t81", Status: w.status.Load().(herdr.Status)}}}, &PartialError{errors.New("no names")}
}
func (w *watched) BackendName() string { return "herdr-core" }
func (w *watched) Watch(ctx context.Context, changed func(*herdr.Event)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.changed:
			changed(&herdr.Event{Event: "pane.agent_status_changed", Data: json.RawMessage(`{"pane_id":"t81","agent_status":"working"}`)})
		}
	}
}

func TestAWatchedBackendsChangeShowsWithoutTheRegularRefresh(t *testing.T) {
	w := &watched{changed: make(chan struct{})}
	w.status.Store(herdr.Status("idle"))
	hub := NewHub(w, herdr.Pong{}, nil)
	hub.every = time.Hour
	if st := hub.Current(); len(st.Snapshot.Agents) != 1 || st.Notice != "no names" || st.Error != "" || st.Backend != "herdr-core" || !slices.Equal(st.Actions, []string{"show", "submit"}) {
		t.Errorf("state %+v", st)
	}
	stream, _, _ := hub.subscribe()
	go hub.Run(t.Context())
	w.status.Store(herdr.Status("working"))
	w.changed <- struct{}{}
	for deadline := time.After(10 * time.Second); ; {
		select {
		case m := <-stream:
			if m.event == "state" && strings.Contains(string(m.data), `"agent_status":"working"`) {
				return
			}
		case <-deadline:
			t.Fatal("the change never reached a browser")
		}
	}
}

// owning is a backend that knows its routes' agents.
type owning struct {
	readOnly
	team RouteTeam
	dirs []string
}

func (o owning) RouteTeam(string) RouteTeam { return o.team }
func (o owning) RouteDirs() []string        { return o.dirs }

func TestARoutesTeamComesFromTheBackendThatKnowsIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".herdsman", "r1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := "# R1\n\nOrchestrator: x, pane w1:p1\nAdjutant: y, pane w1:p2\n\n## Task table\n\n| Task | Branch | Worktree | Agent | Pane | Contract |\n|---|---|---|---|---|---|\n| build it | b | w | im-1 | w1:p3 | c |\n| later | b | w | im-2 | w1:p4 | c |\n"
	if err := os.WriteFile(filepath.Join(dir, "00-route.md"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	look := func(b Backend) RouteView {
		t.Helper()
		st := NewHub(b, herdr.Pong{}, []string{dir}).Current()
		if len(st.Routes) != 1 {
			t.Fatalf("routes %+v", st.Routes)
		}
		return st.Routes[0]
	}
	if r := look(readOnly{}); r.OrchestratorPane != "w1:p1" || len(r.Tasks) != 2 || r.Tasks[0].Pane != "w1:p3" {
		t.Fatalf("the route file: %+v", r.Route)
	}

	r := look(owning{team: RouteTeam{Members: []Member{
		{PaneID: "t1", Role: "orchestrator", Agent: "lead"}, {PaneID: "t2", Role: "implementer", Agent: "im-1", Task: "t-9"}, {PaneID: "t3", Role: "reviewer", Agent: "rv-1"},
	}}})
	if !r.Live || r.LiveUnknown || r.OrchestratorPane != "t1" || r.AdjutantPane != "" {
		t.Errorf("route %+v", r.Route)
	}
	var rows []string
	for _, task := range r.Tasks {
		rows = append(rows, task.Task+"/"+task.Agent+"/"+task.Pane)
	}
	if want := []string{"build it/im-1/t2", "later/im-2/", "reviewer/rv-1/t3"}; !slices.Equal(rows, want) {
		t.Errorf("tasks %q, want %q", rows, want)
	}
	if r := look(owning{team: RouteTeam{Unknown: true}}); r.Live || !r.LiveUnknown {
		t.Errorf("unknown: live %v, unknown %v", r.Live, r.LiveUnknown)
	}
}

// broken follows nothing: its Watch ends at once, and its snapshot says why.
type broken struct {
	readOnly
	failed atomic.Bool
}

func (b *broken) Watch(context.Context, func(*herdr.Event)) error {
	b.failed.Store(true)
	return errors.New("another server answers")
}

func (b *broken) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	if b.failed.Load() {
		return herdr.Snapshot{}, errors.New("another server answers")
	}
	return b.readOnly.Snapshot(ctx)
}

// Nobody has to look for the state to stop saying that all is well.
func TestAWatchThatEndsShowsWhy(t *testing.T) {
	hub := NewHub(&broken{}, herdr.Pong{}, nil)
	hub.every = time.Hour
	go hub.Run(t.Context())
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		hub.mu.Lock()
		said := hub.state.Error
		hub.mu.Unlock()
		if said == "another server answers" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the state says %q", said)
		}
	}
}

// An agent can work in a clone from which its route is not found.
func TestARunningRouteIsShownWhereverItsAgentsWork(t *testing.T) {
	repo := t.TempDir()
	for _, name := range []string{"r1", "r2"} {
		dir := filepath.Join(repo, ".herdsman", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "00-route.md"), []byte("# "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	r1 := filepath.Join(repo, ".herdsman", "r1")
	names := func(explicit []string, running ...string) []string {
		t.Helper()
		var got []string
		for _, r := range NewHub(owning{dirs: running}, herdr.Pong{}, explicit).Current().Routes {
			got = append(got, r.Name)
		}
		return got
	}
	if got := names(nil, r1); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Errorf("a running route and its neighbour: %q", got)
	}
	if got := names([]string{filepath.Join(repo, ".herdsman", "r2")}, r1); !slices.Equal(got, []string{"r2", "r1"}) {
		t.Errorf("--route comes first: %q", got)
	}
	if got := names([]string{filepath.Join(link, ".herdsman", "r1")}, r1); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Errorf("one folder by two paths: %q", got)
	}
}

// failing shows one agent that reports an error.
type failing struct{ readOnly }

func (failing) Snapshot(context.Context) (herdr.Snapshot, error) {
	return herdr.Snapshot{
		Workspaces: []herdr.Workspace{{ID: "w1", AgentStatus: "error"}, {ID: "w2", AgentStatus: "idle"}},
		Tabs:       []herdr.Tab{{ID: "w1/a", AgentStatus: "error"}},
		Panes:      []herdr.Pane{{ID: "t1", AgentStatus: "error"}, {ID: "t2", AgentStatus: "idle"}},
		Agents:     []herdr.Agent{{PaneID: "t1", Status: "error"}},
	}, nil
}

// The app of an earlier release leaves out an agent whose status it does not know.
func TestAnErrorReachesTheAppInWordsThatEveryReleaseKnows(t *testing.T) {
	hub := NewHub(failing{}, herdr.Pong{}, nil)
	st := hub.Current()
	b, err := json.Marshal(st.Snapshot)
	if err != nil || strings.Contains(string(b), `"error"`) {
		t.Errorf("%s %v", b, err)
	}
	if !slices.Equal(st.FailedPanes, []string{"t1"}) || !slices.Equal(st.FailedWorkspaces, []string{"w1"}) || st.Snapshot.Panes[1].AgentStatus != "idle" {
		t.Errorf("panes %q, workspaces %q", st.FailedPanes, st.FailedWorkspaces)
	}
	hub.record(herdr.Event{Event: "pane.agent_status_changed", Data: json.RawMessage(`{"pane_id":"t1","agent_status":"error"}`)})
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if e := hub.entries[len(hub.entries)-1]; e.Status != "unknown" || !e.Failed || strings.Contains(string(e.Data), "error") {
		t.Errorf("entry %+v", e)
	}
}
