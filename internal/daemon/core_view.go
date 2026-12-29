package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/coreconfig"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// executionEndpoint also resolves standalone tasks, which have no route journal.
func (c *coreRuntime) executionEndpoint(e runtime.Execution) coreconfig.Endpoint {
	if e.App != nil && e.App.Socket != "" {
		return coreconfig.Endpoint{Socket: e.App.Socket, Binary: e.App.Binary}
	}
	if rc, ok := c.routeOf(e.Repo, e.Route); ok {
		return rc.endpoint
	}
	// A record without its core is from before settings for one repository
	// counted here, so they do not say where it runs.
	if rc, err := c.d.runtimeConfigFrom(e.Repo, "", true, loadWithoutView); err == nil {
		return rc.Settings.Endpoint()
	}
	return coreconfig.Endpoint{Socket: c.cfg.Socket}
}

// viewSettingsError is a view that is not there because its settings cannot be
// used, as opposed to one that failed.
type viewSettingsError struct{ error }

// ensureView follows the settings in force now, unlike what the agent runs on:
// the view only displays it. The view loop asks every few seconds, so the
// repository's name is remembered between, and only a person, who asked to be
// shown the agent, waits for it: the loop gets errNamePending.
func (c *coreRuntime) ensureView(ctx context.Context, e runtime.Execution, show bool) error {
	rc, err := c.d.runtimeConfigFrom(e.Repo, "", true, func(opts config.Options) (*config.Result, error) {
		settings := &configRPC{inspect: c.d.cfg.Inspect}
		return settings.loadNamed(settings.identified(opts), func(root string) (string, error) { return c.names.key(ctx, root, show) })
	})
	if errors.Is(err, errNamePending) {
		return err
	}
	if err != nil {
		return viewSettingsError{err}
	}
	if rc.Settings.TUIView.Value != "on" {
		return nil
	}
	ep := c.executionEndpoint(e)
	if _, err = c.views.Ensure(ctx, e, rc.Settings.TUIViewSocket.Value, ep.Socket, ep.Binary, show); err != nil {
		return viewError{err, []string{rc.Settings.TUIViewSocket.Value, ep.Socket, ep.Binary}}
	}
	return nil
}

// Optional views have their own loop and failures. Neither their availability
// nor their metadata can authorize core dispatch or native-app visibility.
func (c *coreRuntime) runViews(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	faults := map[string]string{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		rows, err := c.records.List(ctx, "", "")
		if err != nil {
			continue
		}
		for _, e := range rows {
			if e.Backend != runtime.BackendCore || e.Desired != runtime.DesiredRunning || e.Evidence.PID == 0 {
				continue
			}
			step, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := c.ensureView(step, e, false)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, errNamePending) {
				continue // The next round has it.
			}
			message := ""
			if err != nil {
				message = viewProblem(err)
			}
			if message != faults[e.ID] {
				faults[e.ID] = message
				if message != "" {
					c.d.publishRuntime(&daemonv1.RuntimeEvent{Kind: "needs_attention", ExecutionId: e.ID, Reason: "tui_view", Detail: message})
				}
			}
		}
	}
}

// viewExecution finds the current persisted execution, never an RPC-supplied
// address or a pane label.
func (c *coreRuntime) viewExecution(ctx context.Context, id string) (runtime.Execution, bool) {
	rows, err := c.records.List(ctx, "", "")
	if err != nil {
		return runtime.Execution{}, false
	}
	for _, e := range rows {
		if e.ID == id {
			return e, true
		}
	}
	return runtime.Execution{}, false
}
