package daemon

import (
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/routesfile"
)

// The size of routes.json. A file that is too long keeps the whole account from
// starting, so whoever adds a route asks for its room before anything else
// changes. The callers hold regMu.

// writeRoutes replaces routes.json, unless it would get longer than an older
// version reads.
func (d *Daemon) writeRoutes(rf RoutesFile) error { return d.writeRoutesUpTo(rf, routesfile.MaxWrite) }

// shrinkRoutes is writeRoutes for a removal. A file that is already too long may
// stay too long as long as it gets shorter, or nobody could remove enough
// routes from it one by one.
func (d *Daemon) shrinkRoutes(rf RoutesFile) error {
	limit := routesfile.MaxWrite
	if st, err := os.Stat(d.routesFile()); err == nil {
		limit = max(limit, int(st.Size())-1)
	}
	return d.writeRoutesUpTo(rf, limit)
}

func (d *Daemon) writeRoutesUpTo(rf RoutesFile, limit int) error {
	b, err := routesfile.Encode(rf, limit)
	if err != nil {
		return err
	}
	return writeDurable(d.routesFile(), b, 0o600)
}

// roomFor refuses a registry that is too long to be written.
func roomFor(rf RoutesFile) *APIError {
	if _, err := routesfile.Encode(rf, routesfile.MaxWrite); err != nil {
		return Errf("failed_precondition", "%v. Remove a route that is no longer needed (herdsman daemon route remove <route> keeps its inbox), then try again", err)
	}
	return nil
}

// withPending is rf with the routes that pending adoptions will register, so
// that no other route takes their room.
func (d *Daemon) withPending(rf RoutesFile) RoutesFile {
	all := RoutesFile{Version: rf.Version, Routes: maps.Clone(rf.Routes)}
	for _, p := range d.readPending().Inboxes {
		if _, ok := all.Routes[p.Route]; !ok {
			all.Routes[p.Route] = d.adoptedEntry(p.Route, p.Inbox)
		}
	}
	return all
}

// adoptedEntry is what the adoption of the inbox dir registers.
func (d *Daemon) adoptedEntry(name, dir string) RouteEntry {
	return RouteEntry{Inbox: dir, Repo: strings.TrimSuffix(filepath.Base(dir), "-"+name), HerdrSocket: d.cfg.HerdrSocket, Created: d.now().Unix()}
}

// roomToAdopt refuses an adoption whose route does not fit. One that is pending
// has its room, so the others that wait do not count for it: each of them
// could keep the other from finishing.
func (d *Daemon) roomToAdopt(name, dir string) *APIError {
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return Errf("internal", "%v", err)
	}
	if _, ok := rf.Routes[name]; ok {
		return nil
	}
	rf.Routes[name] = d.adoptedEntry(name, dir)
	if !pendingAdoption(dir) {
		rf = d.withPending(rf)
	}
	return roomFor(rf)
}
