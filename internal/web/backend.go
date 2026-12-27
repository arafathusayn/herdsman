package web

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

// Backend is the server whose terminals the app shows, in the shape that the
// browser reads. Everything else is optional: a backend that can also be
// followed or changed implements subscriber or controls, and one that cannot is
// read-only. *herdr.Client, the classic Herdr server, does all of it.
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
