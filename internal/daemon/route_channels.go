package daemon

import (
	"context"
	"path/filepath"
)

// routeChannels is the route package's view of routes.json: a deleted
// route's channel is forgotten once its inbox is gone, on either backend, so
// no entry outlives the files it names.
type routeChannels struct{ d *Daemon }

// Registered implements route.ChannelRegistry.
func (r routeChannels) Registered(name, inbox string) bool {
	e, ok := r.d.routeEntry(name)
	return ok && filepath.Clean(e.Inbox) == filepath.Clean(inbox)
}

// Forget implements route.ChannelRegistry: a route registered at another
// inbox is someone else's and is left alone.
func (r routeChannels) Forget(_ context.Context, name, inbox string) error {
	if !r.Registered(name, inbox) {
		return nil
	}
	r.d.regMu.Lock()
	e := r.d.forgetRoute(name, inbox)
	r.d.regMu.Unlock()
	if e != nil {
		if e.Code == "unknown_route" { // it went, or another has the name, since the look above
			return nil
		}
		return e
	}
	r.d.logf("route %s: its channel was forgotten with its deleted inbox", name)
	return nil
}
