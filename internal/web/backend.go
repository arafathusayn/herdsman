package web

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

// This file holds the ports of the web app: what it needs from the server whose
// terminals it shows. An adapter lives in a package of its own and imports this
// one, never the other way round; the herdsman web command picks one.

// Backend is that server, in the shape that the browser reads. Everything else
// is optional: a backend that can also be followed or changed implements
// Watcher or controls, and one without controls is read-only. *herdr.Client,
// the classic Herdr server, is an adapter as it is.
type Backend interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
	// ReadPane returns text that the secret filter has cleaned.
	ReadPane(ctx context.Context, paneID string, o herdr.ReadOptions) (herdr.PaneRead, error)
}

// subscriber is a backend that sends its changes to a list of subscriptions, as
// classic Herdr does.
type subscriber interface {
	Subscribe(ctx context.Context, subs []map[string]any, fn func(herdr.Event)) error
}

// Watcher is a backend that follows its own changes. Watch calls changed when
// a snapshot may differ, with an event when the activity stream shows one.
type Watcher interface {
	Watch(ctx context.Context, changed func(*herdr.Event)) error
}

// RouteOwner is a backend that knows which of its terminals work for a route.
// Without one the hub works it out from the panes that the route file names.
type RouteOwner interface {
	RouteTeam(dir string) RouteTeam
	// RouteDirs lists the folders of the routes that run: their agents can
	// work in folders from which no route is found.
	RouteDirs() []string
}

// RouteTeam is the agents of one route that run now.
type RouteTeam struct {
	Members []Member
	// Unknown says that nobody could tell, which is not the same as nobody.
	Unknown bool
}

// Member is one of them, and its terminal.
type Member struct{ PaneID, Agent, Role, Task string }

// placeTeam puts a route's running agents where the app looks for them. The
// panes in the route file are Herdr's own and name nothing on another server.
func placeTeam(r *route.Route, members []Member) {
	r.OrchestratorPane, r.AdjutantPane = "", ""
	r.Tasks = slices.Clone(r.Tasks)
	for i := range r.Tasks {
		r.Tasks[i].Pane = ""
	}
	for _, m := range members {
		switch m.Role {
		case "orchestrator":
			r.OrchestratorPane = m.PaneID
			continue
		case "adjutant":
			r.AdjutantPane = m.PaneID
			continue
		}
		at := slices.IndexFunc(r.Tasks, func(t route.Task) bool { return t.Agent == m.Agent && t.Pane == "" })
		if at < 0 {
			r.Tasks = append(r.Tasks, route.Task{Task: cmp.Or(m.Task, m.Role), Agent: m.Agent, Pane: m.PaneID})
			continue
		}
		r.Tasks[at].Pane = m.PaneID
	}
}

// Named is a backend that says which one it is, a name that the runtime package
// knows. Without it a backend is the Herdr TUI.
type Named interface {
	BackendName() string
}

func backendName(b Backend) string {
	if n, ok := b.(Named); ok {
		return n.BackendName()
	}
	return runtime.BackendTUI
}

// PartialError comes with a snapshot that is current but lacks something: the
// app shows both.
type PartialError struct{ Err error }

func (e *PartialError) Error() string { return e.Err.Error() }
func (e *PartialError) Unwrap() error { return e.Err }

// controls is a backend that the browser may type into, scroll and rearrange,
// and start routes in.
type controls interface {
	Backend
	Call(ctx context.Context, method string, params, out any) error
	Pane(ctx context.Context, paneID string) (herdr.Pane, error)
	TabCreate(ctx context.Context, workspaceID, cwd, label string) (tabID, paneID string, err error)
	AgentStart(ctx context.Context, name, kind, paneID string, args []string, timeoutMS int) (herdr.Agent, error)
	PaneSplit(ctx context.Context, target, direction, cwd string) (string, error)
}

var _ interface {
	subscriber
	controls
} = (*herdr.Client)(nil)

// codeReadOnly answers a change that the backend does not offer.
const codeReadOnly = "read_only"

const readOnlyReason = "this server's terminals are read-only in the web app"

// The app of an earlier release has no word for an agent that reports an error,
// and leaves such an agent out of its lists. It can be the app of this server:
// a hosted copy, or a page that was open before an upgrade. So the status on
// the wire is a word that it knows, and what failed is said beside it.

// takeErrors changes the status of what failed, and returns its ids.
func takeErrors(snap *herdr.Snapshot) (panes, workspaces []string) {
	failed := map[string]bool{}
	take := func(s *herdr.Status) bool {
		if *s != herdr.Status(runtime.ProgramError) {
			return false
		}
		*s = herdr.Status(runtime.ProgramUnknown)
		return true
	}
	for i := range snap.Panes {
		if p := &snap.Panes[i]; take(&p.AgentStatus) {
			failed[p.ID] = true
		}
	}
	for i := range snap.Agents {
		if a := &snap.Agents[i]; take(&a.Status) {
			failed[a.PaneID] = true
		}
	}
	for i := range snap.Tabs {
		take(&snap.Tabs[i].AgentStatus)
	}
	for i := range snap.Workspaces {
		if w := &snap.Workspaces[i]; take(&w.AgentStatus) {
			workspaces = append(workspaces, w.ID)
		}
	}
	return slices.Sorted(maps.Keys(failed)), workspaces
}
