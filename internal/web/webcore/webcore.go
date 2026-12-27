// Package webcore is the web app's adapter for herdr-core. It only reads: core
// has no port here through which the browser could change a terminal.
package webcore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/web"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// The group of terminals that carry no space or no tab label. A core id never
// contains a slash, so the ids cannot meet a real one.
const (
	otherID   = "other/"
	otherName = "Other terminals"
)

// daemonTimeout bounds the daemon's answer, so a hung daemon costs a
// snapshot its agent names and not its terminals.
const daemonTimeout = 2 * time.Second

// Daemon is what the adapter asks herdsman's daemon: core knows terminals, and
// only the daemon knows which of them are agents, and of which route.
type Daemon interface {
	Executions(ctx context.Context) ([]*daemonv1.Execution, error)
	Starts(ctx context.Context) ([]*daemonv1.RouteStart, error)
}

// Core shows the terminals of a herdr-core. It has no controls, so the server
// refuses every change to them.
type Core struct {
	socket string
	opts   hc.Options
	pong   herdr.Pong
	daemon Daemon

	mu sync.Mutex
	// known is the daemon's last answer, and asked says that there was one. It
	// outlives a daemon that stops: each entry still has to match a process
	// that runs.
	known []*daemonv1.Execution
	asked bool
	// folders holds the route folder of each agent of the last snapshot, and
	// unplaced says that the daemon did not give one of them.
	folders  map[agentKey]string
	unplaced bool
	// teams holds the agents of the last snapshot by their route's folder.
	teams map[string][]web.Member
}

// agentKey names one run of an agent: another one gets a new record, and a new
// process.
type agentKey struct {
	address, repo, route string
	created, pid         int64
}

// Connect finds out which core answers at socket and stays with that one:
// a later answer from another core is an error, because the addresses that the
// browser holds would name other terminals. It never starts a core.
func Connect(ctx context.Context, socket string, daemon Daemon) (*Core, error) {
	c, err := hc.Dial(ctx, socket, hc.Options{})
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	hello := c.Hello()
	return &Core{
		socket: socket, opts: hc.Options{ExpectCore: hello.Core.ID}, daemon: daemon,
		pong: herdr.Pong{Version: hello.Version, Protocol: int(hello.Generation)},
	}, nil
}

// BackendName implements web.Named.
func (c *Core) BackendName() string { return runtime.BackendCore }

// Running counts the terminals that the app would show. It starts no core.
func Running(ctx context.Context, socket string) (int, error) {
	client, err := hc.Dial(ctx, socket, hc.Options{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = client.Close() }()
	list, err := client.List(ctx, nil, false)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range list.Terminals {
		if shown(t) {
			n++
		}
	}
	return n, nil
}

// Pong is the core's version, as a Hub shows it.
func (c *Core) Pong() herdr.Pong { return c.pong }

func (c *Core) dial(ctx context.Context) (*hc.Client, error) {
	client, err := hc.Dial(ctx, c.socket, c.opts)
	return client, c.explain(err)
}

func (c *Core) explain(err error) error {
	if _, ok := errors.AsType[*hc.CoreChangedError](err); ok {
		return fmt.Errorf("another herdr-core answers now, so these terminals are out of date: restart herdsman web (%w)", err)
	}
	return err
}

// shown says whether the web app shows a terminal: one that runs, on this
// machine.
func shown(t hc.Terminal) bool { return t.Live() && t.Local() }

// Snapshot lists the terminals that run on this machine. When the daemon does
// not answer they still come, without the names it knows, and with a
// *web.PartialError that says so.
func (c *Core) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	client, err := c.dial(ctx)
	if err != nil {
		return herdr.Snapshot{}, err
	}
	defer func() { _ = client.Close() }()
	list, err := client.List(ctx, nil, false)
	if err != nil {
		return herdr.Snapshot{}, err
	}
	ectx, cancel := context.WithTimeout(ctx, daemonTimeout)
	defer cancel()
	executions, daemonErr := c.daemon.Executions(ectx)
	c.mu.Lock()
	if daemonErr == nil {
		c.known, c.asked = executions, true
	}
	executions = c.known
	c.mu.Unlock()

	terminals := slices.DeleteFunc(list.Terminals, func(t hc.Terminal) bool { return !shown(t) })
	slices.SortStableFunc(terminals, func(a, b hc.Terminal) int {
		return cmp.Or(cmp.Compare(a.CreatedMS, b.CreatedMS), strings.Compare(a.Address, b.Address))
	})
	at := map[string]*daemonv1.Execution{}
	for _, t := range terminals {
		if e := runningIn(t, client.Core().ID, executions); e != nil {
			at[t.Address] = e
		}
	}
	folders, foldersErr := c.routeFolders(ctx, at, daemonErr == nil)
	daemonErr = cmp.Or(daemonErr, foldersErr)
	teams := map[string][]web.Member{}
	for _, t := range terminals {
		e := at[t.Address]
		if dir := folders[keyOf(t.Address, e)]; dir != "" {
			teams[dir] = append(teams[dir], web.Member{PaneID: t.Address, Agent: e.GetAgent(), Role: e.GetRole(), Task: e.GetTaskId()})
		}
	}
	c.mu.Lock()
	c.teams = teams
	c.mu.Unlock()

	snap := coreSnapshot(terminals, at)
	snap.Version, snap.Protocol = c.pong.Version, c.pong.Protocol
	if daemonErr != nil {
		return snap, &web.PartialError{Err: fmt.Errorf("names and roles of herdsman's agents can be missing, because its daemon does not answer: %w", daemonErr)}
	}
	return snap, nil
}

func keyOf(address string, e *daemonv1.Execution) agentKey {
	return agentKey{address, e.GetRepo(), e.GetRoute().GetValue(), e.GetCreated(), e.GetObservedPid()}
}

// routeFolders gives the route folder of each agent that works for a route. A
// start never changes its folder, so the daemon is asked about new agents only.
// One that it says nothing about gets none: the folder of an earlier start of
// that name is another route.
func (c *Core) routeFolders(ctx context.Context, at map[string]*daemonv1.Execution, answers bool) (map[agentKey]string, error) {
	c.mu.Lock()
	before := c.folders
	c.mu.Unlock()
	folders := map[agentKey]string{}
	var fresh []agentKey
	for address, e := range at {
		key := keyOf(address, e)
		dir, known := before[key]
		switch {
		case key.repo == "" || key.route == "":
		case known:
			folders[key] = dir
		default:
			fresh = append(fresh, key)
		}
	}
	var err error
	if len(fresh) > 0 && answers {
		ctx, cancel := context.WithTimeout(ctx, daemonTimeout)
		defer cancel()
		var starts []*daemonv1.RouteStart
		if starts, err = c.daemon.Starts(ctx); err == nil {
			for _, key := range fresh {
				// One without a start is looked up again next time.
				if dir := folderOf(key, starts); dir != "" {
					folders[key] = dir
				}
			}
			fresh = slices.DeleteFunc(fresh, func(key agentKey) bool { return folders[key] != "" })
		}
	}
	c.mu.Lock()
	c.folders, c.unplaced = folders, len(fresh) > 0
	c.mu.Unlock()
	return folders, err
}

// folderOf is the folder of the agent's route, which is
// <repository>/.herdsman/<route>-<date>. A route that was deleted and started
// again has two starts, and the newer date is the one that runs.
func folderOf(key agentKey, starts []*daemonv1.RouteStart) string {
	found := ""
	for _, s := range starts {
		dir := s.GetFolder()
		if s.GetRoute().GetValue() == key.route && filepath.Dir(filepath.Dir(dir)) == filepath.Clean(key.repo) && s.GetControl() != "deleted" {
			found = max(found, dir)
		}
	}
	return found
}

// runningIn is the newest execution whose own process still runs in the
// terminal. The daemon keeps the records of agents that ended, and core gives a
// lost program's terminal to a shell, so an address alone names nobody.
func runningIn(t hc.Terminal, core string, executions []*daemonv1.Execution) *daemonv1.Execution {
	var found *daemonv1.Execution
	for _, e := range executions {
		ref, process := e.GetRef(), runtime.Process(e.GetObservation().GetProcess())
		switch {
		case ref.GetBackend() != runtime.BackendCore || ref.GetEndpointId() != core || ref.GetTerminalAddress() != t.Address:
		case t.PID == nil || e.GetObservedPid() == 0 || int64(*t.PID) != e.GetObservedPid():
		case process == runtime.ProcessLost || process == runtime.ProcessFinished || process == runtime.ProcessReplaced:
		case found == nil || found.GetCreated() < e.GetCreated():
			found = e
		}
	}
	return found
}

// RouteTeam lists the agents of the route in dir that ran at the last snapshot.
func (c *Core) RouteTeam(dir string) web.RouteTeam {
	c.mu.Lock()
	teams, unknown := c.teams, !c.asked || c.unplaced
	c.mu.Unlock()
	members := teams[dir]
	if len(members) == 0 {
		info, err := os.Stat(dir)
		for d, m := range teams {
			if other, oerr := os.Stat(d); err == nil && oerr == nil && os.SameFile(info, other) {
				members = m
			}
		}
	}
	return web.RouteTeam{Members: members, Unknown: unknown && len(members) == 0}
}

// RouteDirs lists the folders of the routes that ran at the last snapshot.
func (c *Core) RouteDirs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.teams))
}

// coreSnapshot puts core's terminals, in their order, in the shape that the app reads. The
// agent's name comes from at, the daemon's executions by address: any program
// can write a label.
func coreSnapshot(terminals []hc.Terminal, at map[string]*daemonv1.Execution) herdr.Snapshot {
	// Lists that are empty but there: the app reads them without a check.
	snap := herdr.Snapshot{Workspaces: []herdr.Workspace{}, Tabs: []herdr.Tab{}, Panes: []herdr.Pane{}, Agents: []herdr.Agent{}, Layouts: []herdr.Layout{}}
	spaces, tabs := map[string]int{}, map[string]int{}
	perSpace := map[string]int{}
	for _, t := range terminals {
		space, tab := t.Labels[herdrapp.LabelSpace], t.Labels[herdrapp.LabelTab]
		spaceName, tabName := whereNames(t.Labels["where"])
		if space == "" || tab == "" {
			space, tab, spaceName, tabName = otherID, otherID, otherName, otherName
		}
		status := herdr.Status(runtime.ProgramUnknown)
		if t.Status != nil {
			status = herdr.Status(runtime.ProgramOf(t.Status.State))
		}

		// A tab is a label too, so two spaces may carry the same one.
		tabID := otherID
		if space != otherID {
			tabID = space + "/" + tab
		}

		w, ok := spaces[space]
		if !ok {
			w = len(snap.Workspaces)
			spaces[space] = w
			snap.Workspaces = append(snap.Workspaces, herdr.Workspace{ID: space, Number: w + 1, ActiveTabID: tabID, AgentStatus: status})
		}
		ws := &snap.Workspaces[w]
		ws.Label = cmp.Or(ws.Label, spaceName)
		ws.AgentStatus = moreUrgent(ws.AgentStatus, status)

		n, ok := tabs[tabID]
		if !ok {
			n = len(snap.Tabs)
			tabs[tabID] = n
			perSpace[space]++
			snap.Tabs = append(snap.Tabs, herdr.Tab{ID: tabID, WorkspaceID: space, Number: perSpace[space], AgentStatus: status})
		}
		tb := &snap.Tabs[n]
		tb.Label = cmp.Or(tb.Label, tabName)
		tb.PaneCount++
		tb.AgentStatus = moreUrgent(tb.AgentStatus, status)

		kind, cwd := "", t.Cwd
		if t.Foreground != nil {
			kind, cwd = t.Foreground.Name, cmp.Or(t.Foreground.Cwd, cwd)
		}
		if t.Status != nil {
			kind = cmp.Or(t.Status.App, kind)
		}
		name := at[t.Address].GetAgent()
		snap.Panes = append(snap.Panes, herdr.Pane{
			TerminalID: t.Address, ID: t.Address, WorkspaceID: space, TabID: tabID, Label: optional(t.Name),
			Cwd: optional(t.Cwd), ForegroundCwd: optional(cwd), Title: optional(t.Title), Agent: optional(kind),
			AgentStatus: status, Revision: t.Turn,
		})
		// Every terminal is listed as an agent, as hc ls does: the app shows
		// no pane beside an agent's otherwise.
		snap.Agents = append(snap.Agents, herdr.Agent{
			PaneID: t.Address, TabID: tabID, WorkspaceID: space, Name: optional(name), Agent: optional(kind),
			DisplayAgent: optional(kind), Status: status, Cwd: optional(cwd), Title: optional(t.Title), StateChangeSeq: t.Turn,
		})
	}
	for i := range snap.Workspaces {
		snap.Workspaces[i].Label = cmp.Or(snap.Workspaces[i].Label, snap.Workspaces[i].ID)
	}
	return snap
}

// whereNames splits the app's display label, such as "herdsman / 2", into the
// space's and the tab's names. They are for show only.
func whereNames(where string) (space, tab string) {
	const sep = " / "
	if i := strings.LastIndex(where, sep); i >= 0 {
		return where[:i], where[i+len(sep):]
	}
	return where, ""
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// urgency orders the status that a group of terminals shows: what waits for a
// person first.
var urgency = []herdr.Status{"unknown", "idle", "done", "working", "error", "blocked"}

func moreUrgent(a, b herdr.Status) herdr.Status {
	if slices.Index(urgency, b) > slices.Index(urgency, a) {
		return b
	}
	return a
}

// ReadPane reads a terminal's text through the same secret filter as a classic
// pane. Core sends plain text, so the options for colours and for the view's
// scroll position change nothing but the number of lines.
func (c *Core) ReadPane(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.PaneRead, error) {
	client, err := c.dial(ctx)
	if err != nil {
		return herdr.PaneRead{}, err
	}
	defer func() { _ = client.Close() }()
	// Core also takes a name, or an address on another machine. Only what the
	// app lists may be read.
	t, err := client.Get(ctx, paneID)
	if err != nil {
		return herdr.PaneRead{}, err
	}
	if t.Address != paneID || !shown(t) {
		return herdr.PaneRead{}, fmt.Errorf("%q is not a running terminal of this machine", paneID)
	}
	lines := uint(0)
	if !o.Visible && o.Lines > 0 {
		lines = uint(o.Lines)
	}
	read, err := client.Read(ctx, t.Address, lines)
	if err != nil {
		return herdr.PaneRead{}, err
	}
	return herdr.PaneRead{PaneID: t.Address, Text: herdr.FilterPane(read.Text), Revision: t.Turn, Truncated: !read.Complete}, nil
}

// Watch follows core's events until ctx ends or another core answers. It calls
// changed for each one that can change a snapshot, with an event for the
// activity stream when a terminal came, ended or changed its status.
func (c *Core) Watch(ctx context.Context, changed func(*herdr.Event)) error {
	last := map[string]string{}
	return c.explain(hc.Watch(ctx, c.socket, hc.Filter{}, c.opts, func(u hc.Update) error {
		if u.Kind != hc.UpdateEvent {
			clear(last)
			for _, t := range u.Terminals {
				if shown(t) {
					last[t.Address] = statusWord(t)
				}
			}
			changed(nil)
			return nil
		}
		addr := u.Event.Terminal
		if addr != "" && hc.MachineOf(addr) != "" {
			return nil
		}
		switch u.Event.Type {
		case hc.EventTitle, hc.EventSize, hc.EventDoc:
			// A title can change many times a second; the regular refresh
			// picks it up.
			return nil
		case hc.EventCreated:
			// The event can come without the terminal's record.
			last[addr] = string(runtime.ProgramUnknown)
			changed(coreEvent("pane.created", addr, ""))
		case hc.EventFinished, hc.EventLost, hc.EventRemoved:
			_, known := last[addr]
			delete(last, addr)
			if known {
				changed(coreEvent("pane.exited", addr, ""))
			} else {
				changed(nil)
			}
			return nil
		default:
			changed(nil)
		}
		for _, t := range u.Terminals {
			if t.Address != addr || !shown(t) {
				continue
			}
			before, known := last[addr]
			now := statusWord(t)
			last[addr] = now
			if known && before != now {
				changed(coreEvent("pane.agent_status_changed", addr, now))
			}
		}
		return nil
	}))
}

func statusWord(t hc.Terminal) string {
	if t.Status == nil {
		return string(runtime.ProgramUnknown)
	}
	return string(runtime.ProgramOf(t.Status.State))
}

func coreEvent(kind, pane, status string) *herdr.Event {
	data, _ := json.Marshal(struct {
		PaneID string `json:"pane_id"`
		Status string `json:"agent_status,omitempty"`
	}{pane, status})
	return &herdr.Event{Event: kind, Data: data}
}

var (
	_ web.Backend    = (*Core)(nil)
	_ web.Watcher    = (*Core)(nil)
	_ web.RouteOwner = (*Core)(nil)
	_ web.Named      = (*Core)(nil)
)
