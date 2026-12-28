package webcore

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
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/internal/web"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// daemonOf answers with what the function gives, and has started each route on
// two days, of which the second counts.
type daemonOf func() ([]*daemonv1.Execution, error)

func (d daemonOf) Executions(context.Context) ([]*daemonv1.Execution, error) { return d() }

func (d daemonOf) Starts(context.Context) ([]*daemonv1.RouteStart, error) {
	list, err := d()
	var starts []*daemonv1.RouteStart
	for _, e := range list {
		for _, date := range []string{"2026-04-02", "2026-04-01"} {
			starts = append(starts, &daemonv1.RouteStart{Route: e.GetRoute(), Folder: routeDir(e.GetRepo(), e.GetRoute().GetValue(), date), Control: "running"})
		}
	}
	return starts, err
}

// routeDir is the folder that herdsman up makes.
func routeDir(repo, name, date string) string {
	return filepath.Join(repo, ".herdsman", name+"-"+date)
}

func noDaemon() ([]*daemonv1.Execution, error) { return nil, nil }

func connectCore(t *testing.T, fake *hctest.Core, daemon daemonOf) *Core {
	t.Helper()
	return connectTo(t, fake, daemon)
}

func connectTo(t *testing.T, fake *hctest.Core, daemon Daemon) *Core {
	t.Helper()
	c, err := Connect(t.Context(), fake.Socket, daemon)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func labels(space, tab, where string) map[string]string {
	return map[string]string{"herdr.space": space, "herdr.tab": tab, "where": where}
}

func TestCoreTerminalsHaveTheShapeOfAHerdrSession(t *testing.T) {
	fake := hctest.Start(t)
	first := fake.Add(labels("s1", "a", "my / app / 1"))
	second := fake.Add(labels("s1", "b", "my / app / 2"))
	bare := fake.Add(nil)
	remote := fake.AddRemote("box", nil, 0)
	ended := fake.Add(nil)
	fake.Mutate(ended, func(m map[string]any) { m["state"] = "finished" })
	fake.Mutate(bare, func(m map[string]any) {
		m["foreground"] = map[string]any{"pid": 7, "name": "zsh", "argv": []string{"zsh"}, "cwd": "/elsewhere"}
	})
	fake.SetStatus(first, "error")
	fake.SetStatus(second, "a_later_word")

	snap, err := connectCore(t, fake, noDaemon).Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var panes []string
	for _, p := range snap.Panes {
		panes = append(panes, p.ID)
	}
	if want := []string{first, second, bare}; !slices.Equal(panes, want) {
		t.Fatalf("panes %v, want %v and neither %s nor %s", panes, want, remote, ended)
	}
	if len(snap.Workspaces) != 2 || snap.Workspaces[0].Label != "my / app" || snap.Workspaces[0].AgentStatus != "error" || snap.Workspaces[1].Label != "Other terminals" {
		t.Errorf("workspaces %+v", snap.Workspaces)
	}
	if len(snap.Tabs) != 3 || snap.Tabs[0].Label != "1" || snap.Tabs[1].Label != "2" || snap.Tabs[1].Number != 2 || snap.Tabs[2].WorkspaceID != snap.Workspaces[1].ID {
		t.Errorf("tabs %+v", snap.Tabs)
	}
	if len(snap.Agents) != 3 || snap.Agents[0].Status != "error" || *snap.Agents[0].Agent != "fake" || snap.Agents[1].Status != "unknown" || *snap.Agents[2].Agent != "zsh" || snap.Agents[2].Status != "unknown" {
		t.Errorf("agents %+v", snap.Agents)
	}
	if b, _ := json.Marshal(snap); strings.Contains(string(b), `"layouts":null`) {
		t.Error("the app reads a list without a check")
	}
}

func execution(core, address, agent, repo, name string, created int64) *daemonv1.Execution {
	return &daemonv1.Execution{
		Ref:   &corev1.RuntimeRef{Backend: "herdr-core", EndpointId: core, TerminalAddress: address},
		Route: &corev1.RouteId{Value: name}, Repo: repo, Agent: agent, Created: created,
		ObservedPid: testPID, Observation: &daemonv1.ExecutionObservation{Process: "live"},
	}
}

// testPID is the process that runs in every terminal of these tests.
const testPID = 4242

func runs(fake *hctest.Core, address string, pid int) {
	fake.Mutate(address, func(m map[string]any) { m["pid"] = pid })
}

// Any program can label its terminal, so a name comes from the daemon.
func TestAnAgentsNameComesFromTheDaemon(t *testing.T) {
	fake := hctest.Start(t)
	real := fake.Add(nil)
	fraud := fake.Add(map[string]string{"herdsman.agent": "orchestrator", "herdsman.role": "orchestrator"})
	runs(fake, real, testPID)
	runs(fake, fraud, testPID)
	repo := t.TempDir()
	dir, idle := routeDir(repo, "r1", "2026-04-02"), routeDir(repo, "r1", "2026-04-01")
	for _, d := range []string{dir, idle} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	var core string
	c := connectCore(t, fake, func() ([]*daemonv1.Execution, error) {
		return []*daemonv1.Execution{
			execution(core, real, "new-name", link, "r1", 2),
			execution(core, real, "old-name", repo, "r2", 1),
			execution("another-core", fraud, "elsewhere", repo, "r2", 3),
			execution(core, "t999", "gone", repo, "r2", 3),
		}, nil
	})
	core = c.opts.ExpectCore
	snap, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n := snap.Agents[0].Name; n == nil || *n != "new-name" {
		t.Errorf("name %v", n)
	}
	if n := snap.Agents[1].Name; n != nil {
		t.Errorf("a label named an agent %q", *n)
	}
	if got := c.RouteTeam(dir); got.Unknown || len(got.Members) != 1 || got.Members[0].PaneID != real || got.Members[0].Agent != "new-name" {
		t.Errorf("the route: %+v", got)
	}
	if got := c.RouteTeam(idle); got.Unknown || len(got.Members) != 0 {
		t.Errorf("its earlier folder: %+v", got)
	}
}

// Core gives a lost program's terminal to a shell, and the daemon keeps the
// records of agents that ended: neither is an agent.
func TestAnAddressAloneNamesNobody(t *testing.T) {
	for name, change := range map[string]func(*hctest.Core, *daemonv1.Execution){
		"before the daemon noticed":  func(f *hctest.Core, e *daemonv1.Execution) { runs(f, e.GetRef().GetTerminalAddress(), testPID+1) },
		"after the daemon noticed":   func(_ *hctest.Core, e *daemonv1.Execution) { e.Observation.Process = "lost" },
		"an agent that ended":        func(_ *hctest.Core, e *daemonv1.Execution) { e.Observation.Process = "finished" },
		"an agent that was replaced": func(_ *hctest.Core, e *daemonv1.Execution) { e.Observation.Process = "replaced" },
		"one that never registered":  func(_ *hctest.Core, e *daemonv1.Execution) { e.ObservedPid = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			fake := hctest.Start(t)
			address := fake.Add(nil)
			runs(fake, address, testPID)
			var one *daemonv1.Execution
			c := connectCore(t, fake, func() ([]*daemonv1.Execution, error) { return []*daemonv1.Execution{one}, nil })
			repo := t.TempDir()
			dir := routeDir(repo, "r1", "2026-04-02")
			one = execution(c.opts.ExpectCore, address, "lead", repo, "r1", 1)
			if snap, err := c.Snapshot(t.Context()); err != nil || snap.Agents[0].Name == nil || len(c.RouteTeam(dir).Members) != 1 {
				t.Fatalf("while it runs: %+v %v", snap.Agents, err)
			}
			change(fake, one)
			snap, err := c.Snapshot(t.Context())
			if err != nil || len(snap.Agents) != 1 || snap.Agents[0].Name != nil || len(c.RouteTeam(dir).Members) != 0 {
				t.Errorf("then: %+v %v, team %+v", snap.Agents, err, c.RouteTeam(dir))
			}
		})
	}
}

// A daemon that stops takes nobody's name away while the same process runs, and
// one that never answered leaves a route unknown and not stopped.
func TestADaemonThatStopsDoesNotStopTheRoutes(t *testing.T) {
	fake := hctest.Start(t)
	address := fake.Add(nil)
	runs(fake, address, testPID)
	repo := t.TempDir()
	dir := routeDir(repo, "r1", "2026-04-02")
	var list []*daemonv1.Execution
	down := errors.New("no daemon")
	c := connectCore(t, fake, func() ([]*daemonv1.Execution, error) { return list, down })
	look := func() web.RouteTeam {
		t.Helper()
		_, err := c.Snapshot(t.Context())
		if _, partial := errors.AsType[*web.PartialError](err); partial != (down != nil) {
			t.Fatalf("snapshot: %v", err)
		}
		return c.RouteTeam(dir)
	}
	if got := look(); !got.Unknown || len(got.Members) != 0 {
		t.Errorf("never asked: %+v", got)
	}
	list, down = []*daemonv1.Execution{execution(c.opts.ExpectCore, address, "lead", repo, "r1", 1)}, nil
	if got := look(); got.Unknown || len(got.Members) != 1 {
		t.Errorf("answering: %+v", got)
	}
	list, down = nil, errors.New("no daemon")
	if got := look(); got.Unknown || len(got.Members) != 1 {
		t.Errorf("stopped while the agent runs: %+v", got)
	}
	runs(fake, address, testPID+1)
	if got := look(); got.Unknown || len(got.Members) != 0 {
		t.Errorf("stopped and the agent ended: %+v", got)
	}
}

func TestWithoutTheDaemonTheTerminalsStillShow(t *testing.T) {
	fake := hctest.Start(t)
	fake.Add(nil)
	c := connectCore(t, fake, func() ([]*daemonv1.Execution, error) { return nil, errors.New("no daemon") })
	snap, err := c.Snapshot(t.Context())
	if _, ok := errors.AsType[*web.PartialError](err); !ok || !strings.Contains(err.Error(), "no daemon") || len(snap.Panes) != 1 {
		t.Errorf("snapshot %+v, %v", snap, err)
	}
}

const testSecret = "s3cret-value-on-the-screen"

// pairedBrowser serves c as herdsman web does, and returns a call that a paired
// browser makes.
func pairedBrowser(t *testing.T, c *Core, cfg web.Config) func(method, path, body string) (int, string) {
	t.Helper()
	code := ""
	cfg.Token, cfg.OnPair = "token", func(n web.PairNotice) { code = n.Code }
	hub := web.NewHub(c, c.Pong(), nil)
	queue := web.NewQueue(c, hub)
	h := web.NewServer(c, hub, queue, cfg).Handler()
	go queue.Run(t.Context())
	call := func(method, path, body, header, value string) (int, string) {
		req := httptest.NewRequestWithContext(t.Context(), method, "http://127.0.0.1"+path, strings.NewReader(body))
		req.Header.Set(header, value)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	var state struct{ Pair, Device string }
	_, body := call(http.MethodPost, "/api/session", "", "X-Herdsman-Token", "token")
	if err := json.Unmarshal([]byte(body), &state); err != nil || state.Pair == "" {
		t.Fatalf("session: %s %v", body, err)
	}
	_, body = call(http.MethodPost, "/api/pair", `{"code":"`+code+`"}`, "X-Herdsman-Pair", state.Pair)
	if err := json.Unmarshal([]byte(body), &state); err != nil || state.Device == "" {
		t.Fatalf("pair: %s %v", body, err)
	}
	return func(method, path, body string) (int, string) {
		return call(method, path, body, "Authorization", "Bearer "+state.Device)
	}
}

func TestACoreScreenIsReadThroughTheSecretFilter(t *testing.T) {
	fake := hctest.Start(t)
	addr, remote, ended := fake.Add(nil), fake.AddRemote("box", nil, 0), fake.Add(nil)
	fake.Mutate(addr, func(m map[string]any) { m["test_screen"] = "before " + testSecret + " after"; m["name"] = "by-name" })
	fake.Mutate(ended, func(m map[string]any) { m["state"] = "finished" })
	r := secrets.NewRedactor(testSecret)
	herdr.SetPaneFilter(r.String)
	t.Cleanup(func() { herdr.SetPaneFilter(nil) })
	c := connectCore(t, fake, noDaemon)

	got, err := c.ReadPane(t.Context(), addr, herdr.ReadOptions{Lines: 50, ANSI: true})
	if err != nil || strings.Contains(got.Text, testSecret) || !strings.Contains(got.Text, "before") || got.PaneID != addr {
		t.Errorf("read %+v %v", got, err)
	}
	// The server's own filter stands behind it.
	herdr.SetPaneFilter(nil)
	browser := pairedBrowser(t, c, web.Config{Redactor: r})
	if code, body := browser(http.MethodGet, "/api/pane/"+addr, ""); code != http.StatusOK || strings.Contains(body, testSecret) || !strings.Contains(body, "before") {
		t.Errorf("answer %d %s", code, body)
	}

	for _, id := range []string{remote, ended, "by-name", "t999"} {
		if _, err := c.ReadPane(t.Context(), id, herdr.ReadOptions{Lines: 5}); err == nil {
			t.Errorf("read %q, which the app does not list", id)
		}
	}
}

// An old app could still ask, so the server refuses by itself.
func TestACoreTakesNoChange(t *testing.T) {
	fake := hctest.Start(t)
	addr := fake.Add(nil)
	browser := pairedBrowser(t, connectCore(t, fake, daemonOf(noDaemon)), web.Config{})
	for _, action := range []string{
		`"type":"prompt","text":"x"`, `"type":"text","text":"x"`, `"type":"input","text":"x"`, `"type":"keys","keys":["enter"]`,
		`"type":"scroll","lines":3`, `"type":"split","direction":"right"`, `"type":"rename_pane","label":"x"`,
		`"type":"start","name":"x","kind":"claude"`, `"type":"focus"`, `"type":"close","force":true`,
	} {
		if code, body := browser(http.MethodPost, "/api/actions", `{"pane":"`+addr+`",`+action+`}`); code != http.StatusForbidden || !strings.Contains(body, "read_only") {
			t.Errorf("%s: %d %s", action, code, body)
		}
	}
	if code, body := browser(http.MethodPost, "/api/routes", `{"role":"orchestrator"}`); code != http.StatusForbidden || !strings.Contains(body, "read_only") {
		t.Errorf("new route: %d %s", code, body)
	}
	reads := []string{"hello", "terminal.list", "terminal.get", "terminal.read", "events.subscribe"}
	for _, r := range fake.Requests() {
		if !slices.Contains(reads, r.Method) {
			t.Errorf("core was asked to %s", r.Method)
		}
	}
}

func TestWatchReportsWhatChanged(t *testing.T) {
	fake := hctest.Start(t)
	addr, ended := fake.Add(nil), fake.Add(nil)
	fake.Mutate(ended, func(m map[string]any) { m["state"] = "finished" })
	c := connectCore(t, fake, noDaemon)
	events := make(chan string, 100)
	done := make(chan error, 1)
	go func() {
		done <- c.Watch(t.Context(), func(ev *herdr.Event) {
			if ev == nil {
				events <- "changed"
				return
			}
			events <- ev.Event + " " + string(ev.Data)
		})
	}()
	next := func(want string) {
		t.Helper()
		end := time.After(15 * time.Second)
		for {
			select {
			case got := <-events:
				if got == want {
					return
				}
				if strings.Contains(got, ended) && strings.Contains(got, "exited") {
					t.Fatalf("%s, which the app never showed", got)
				}
			case <-end:
				t.Fatalf("no event %q", want)
			}
		}
	}
	next("changed")
	fake.SetStatus(addr, "working")
	next(`pane.agent_status_changed {"pane_id":"` + addr + `","agent_status":"working"}`)
	added := fake.Add(nil)
	next(`pane.created {"pane_id":"` + added + `"}`)
	fake.Emit(ended, hc.EventRemoved, nil)
	// One that comes without its record still leaves.
	fake.Emit("t777", hc.EventCreated, nil)
	next(`pane.created {"pane_id":"t777"}`)
	fake.Emit("t777", hc.EventFinished, nil)
	next(`pane.exited {"pane_id":"t777"}`)
	fake.Restart()
	next("changed") // subscribed again

	// Another core's addresses name other terminals.
	fake.Wipe("another-core")
	fake.Restart()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "restart herdsman web") {
			t.Errorf("watch: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("still follows another core")
	}
	if _, err := c.Snapshot(t.Context()); err == nil || !strings.Contains(err.Error(), "restart herdsman web") {
		t.Errorf("snapshot: %v", err)
	}
	_, err := c.ReadPane(t.Context(), addr, herdr.ReadOptions{})
	if _, ok := errors.AsType[*hc.CoreChangedError](err); !ok {
		t.Errorf("read: %v", err)
	}
}

func TestRunningCountsWhatTheAppShows(t *testing.T) {
	fake := hctest.Start(t)
	fake.Add(nil)
	fake.AddRemote("box", nil, 0)
	if n, err := Running(t.Context(), fake.Socket); n != 1 || err != nil {
		t.Errorf("%d %v", n, err)
	}
}

func TestConnectingToNoCoreIsAnError(t *testing.T) {
	if _, err := Connect(t.Context(), filepath.Join(t.TempDir(), "none.sock"), daemonOf(noDaemon)); err == nil {
		t.Error("connected to nothing")
	}
}

// scripted is a daemon whose two answers fail one by one.
type scripted struct {
	executions []*daemonv1.Execution
	starts     []*daemonv1.RouteStart
	noStarts   error
	asked      int
}

func (s *scripted) Executions(context.Context) ([]*daemonv1.Execution, error) {
	return s.executions, nil
}

func (s *scripted) Starts(context.Context) ([]*daemonv1.RouteStart, error) {
	s.asked++
	return s.starts, s.noStarts
}

// The folder is that of the agent's own start. Without the daemon's answer the
// route is not known, and never the one that had the name before.
func TestANewAgentIsNotPutOnAnEarlierRoute(t *testing.T) {
	fake := hctest.Start(t)
	address := fake.Add(nil)
	runs(fake, address, testPID)
	repo := t.TempDir()
	first, second := routeDir(repo, "r1", "2026-04-01"), routeDir(repo, "r1", "2026-04-02")
	start := func(dir, control string) *daemonv1.RouteStart {
		return &daemonv1.RouteStart{Route: &corev1.RouteId{Value: "r1"}, Folder: dir, Control: control}
	}
	d := &scripted{noStarts: errors.New("timed out")}
	c := connectTo(t, fake, d)
	// The daemon keeps the path as it was given.
	d.executions = []*daemonv1.Execution{execution(c.opts.ExpectCore, address, "lead", repo+"/", "r1", 1)}
	look := func(partial bool) (web.RouteTeam, web.RouteTeam) {
		t.Helper()
		snap, err := c.Snapshot(t.Context())
		if _, is := errors.AsType[*web.PartialError](err); is != partial || snap.Agents[0].Name == nil {
			t.Fatalf("%+v %v", snap.Agents, err)
		}
		return c.RouteTeam(first), c.RouteTeam(second)
	}
	if a, b := look(true); !a.Unknown || !b.Unknown || len(c.RouteDirs()) != 0 {
		t.Errorf("no folder yet: %+v %+v", a, b)
	}

	d.noStarts = nil
	if a, _ := look(false); len(a.Members) != 0 || !a.Unknown {
		t.Errorf("a daemon that lists no start: %+v", a)
	}
	d.starts = []*daemonv1.RouteStart{start(first, "running"), start("", "running")}
	if a, b := look(false); len(a.Members) != 1 || b.Unknown || len(b.Members) != 0 || !slices.Equal(c.RouteDirs(), []string{first}) {
		t.Errorf("the first start: %+v %+v %q", a, b, c.RouteDirs())
	}
	d.asked = 0
	if look(false); d.asked != 0 {
		t.Error("the daemon was asked again about the same agent")
	}

	// The route is deleted and started again under its name on the next day.
	runs(fake, address, testPID+1)
	next := execution(c.opts.ExpectCore, address, "lead", repo, "r1", 2)
	next.ObservedPid = testPID + 1
	d.executions, d.noStarts = append(d.executions, next), errors.New("timed out")
	if a, b := look(true); !a.Unknown || len(a.Members) != 0 || !b.Unknown {
		t.Errorf("the second start, unanswered: %+v %+v", a, b)
	}
	d.starts, d.noStarts = []*daemonv1.RouteStart{start(second, "running"), start(first, "deleted")}, nil
	if a, b := look(false); a.Unknown || len(a.Members) != 0 || len(b.Members) != 1 {
		t.Errorf("the second start: %+v %+v", a, b)
	}
}
