package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/coreconfig"
	"github.com/arafathusayn/herdsman/sdk/config"
)

// A route on herdr-core resolves its endpoint once, from the config in use,
// and keeps it: the launch steps journal the canonical connection, and every
// execution record carries the id of the core it reached. The config's
// timeouts and app are read for each launch. Nothing here reads HC_SOCKET,
// HC_SESSION or HC_TERMINAL_ID: a daemon started under an agent must not
// take that agent's core as a route's authority.

// runtimeConfig is the [runtime] section of the config a run uses, read and
// checked: the backend, the file and the table that set it, the experiment's
// marker and the resolved core and app settings.
type runtimeConfig struct {
	Backend, Path, Section string
	Experimental           bool
	Settings               coreconfig.Settings
	// EndpointOverridden is true when the user's settings for this repository
	// alone name the endpoint, in the table Overrides, or may name it.
	EndpointOverridden bool
	Overrides          string
	// Existing is true for the settings of a route that exists, and Unused is
	// then why the user's settings for this repository alone do not count.
	Existing bool
	Unused   error
}

// readRuntimeConfig loads the config of a run in repo (configPath first), with
// the user's settings for that repository alone, and resolves its runtime keys
// against this daemon's defaults. An unknown key, a duration that does not
// parse, an endpoint that contradicts itself and an enabled TUI view without an
// explicit endpoint stop here.
func (d *Daemon) readRuntimeConfig(repo, configPath string) (runtimeConfig, error) {
	return d.runtimeConfigFrom(repo, configPath, false, d.repositorySettings)
}

// repositorySettings loads the config with the user's settings for one
// repository. An inspect daemon starts no process to name it.
func (d *Daemon) repositorySettings(opts config.Options) (*config.Result, error) {
	c := &configRPC{inspect: d.cfg.Inspect}
	return c.load(c.identified(opts))
}

// existingRuntimeConfig is readRuntimeConfig for a route that has started. Its
// start recorded its backend, endpoint and app, which keptEndpoint and keptApp
// put in place of those here. The user's settings for this repository alone
// change apart from the route and cannot stop it: when the settings in force
// are of no use, those without them count, and stop it if they are of none
// either. A core or an app home that the repository's own file names is left out.
func (d *Daemon) existingRuntimeConfig(repo, configPath string) (runtimeConfig, error) {
	rc, unusable := d.runtimeConfigFrom(repo, configPath, true, d.repositorySettings)
	if unusable != nil {
		var err error
		rc, err = d.runtimeConfigFrom(repo, configPath, true, config.Load)
		if err != nil && err.Error() != unusable.Error() {
			// The view of the general settings may need what cannot be used.
			rc, err = d.runtimeConfigFrom(repo, configPath, true, loadWithoutView)
		}
		if err != nil {
			return rc, unusable
		}
		// They may name the endpoint: nobody can tell.
		rc.EndpointOverridden = true
	}
	rc.Existing, rc.Unused = true, unusable
	if rc.Section != "" {
		if !runtime.Valid(rc.Backend) {
			rc.Unused = fmt.Errorf("runtime.backend in %s %s is %q", rc.Path, rc.Section, rc.Backend)
		}
		rc.Backend, rc.Path, rc.Section = "", "", ""
	}
	return rc, nil
}

// loadWithoutView is config.Load without the optional TUI view, for a reader of
// the general settings alone: their view may be complete only together with the
// settings for one repository.
func loadWithoutView(opts config.Options) (*config.Result, error) {
	result, err := config.Load(opts)
	if err == nil && result.Config.GetRuntime() != nil {
		result.Config.Runtime.TuiView = nil
	}
	return result, err
}

// keptOutBy says what the user's settings for this repository alone, or its own
// file, would have changed for a route that exists on endpoint, or is empty.
func (rc runtimeConfig) keptOutBy(kept coreconfig.Endpoint) string {
	switch {
	case !rc.Existing:
	case rc.Unused != nil:
		return "the settings for this repository alone cannot be used, and would stop a new start: " + rc.Unused.Error()
	case rc.Settings.LeftOut != nil:
		return "the route keeps what its start recorded, and a new start would stop: " + rc.Settings.LeftOut.Error()
	case rc.EndpointOverridden && kept.Socket != "" && filepath.Clean(kept.Socket) != filepath.Clean(rc.Settings.Socket.Value):
		return fmt.Sprintf("the route stays on the core at %s, where it started; %s counts for new routes", kept.Socket, rc.Settings.Socket)
	}
	return ""
}

// How long the name of a repository, or the failure to learn it, is remembered.
const (
	nameKept        = time.Minute
	nameFailureKept = 10 * time.Second
)

// errNamePending says that git still looks for a repository's name.
var errNamePending = errors.New("the repository's name is still being looked up")

// repositoryNames remembers the names of repositories, for what asks again
// every few seconds. Each is looked up on its own, so a git that hangs in one
// repository holds up no other.
type repositoryNames struct {
	ctx   context.Context // The end of it ends every lookup.
	now   func() time.Time
	mu    sync.Mutex
	known map[string]*rememberedName
}

// rememberedName has its other fields once done is closed.
type rememberedName struct {
	done  chan struct{}
	key   string
	err   error
	until time.Time
}

// key is the name of the repository at root. A caller that does not wait gets
// errNamePending until the name is there.
func (n *repositoryNames) key(ctx context.Context, root string, wait bool) (string, error) {
	name := n.lookup(root)
	if !wait {
		select {
		case <-name.done:
			return name.key, name.err
		default:
			return "", errNamePending
		}
	}
	select {
	case <-name.done:
		return name.key, name.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// lookup returns what is known of root, and starts git when that is nothing or
// too old.
func (n *repositoryNames) lookup(root string) *rememberedName {
	n.mu.Lock()
	defer n.mu.Unlock()
	if name := n.known[root]; name != nil {
		select {
		case <-name.done:
			if n.now().Before(name.until) {
				return name
			}
		default:
			return name
		}
	}
	name := &rememberedName{done: make(chan struct{})}
	if n.known == nil {
		n.known = map[string]*rememberedName{}
	}
	n.known[root] = name
	go func() {
		defer close(name.done)
		kept := nameKept
		if name.key, name.err = repoconfig.KeyContext(n.ctx, root); name.err != nil {
			kept = nameFailureKept
		}
		name.until = n.now().Add(kept)
	}()
	return name
}

// runtimeConfigFrom is readRuntimeConfig on the config that load gives. started
// is for the settings of what runs already.
func (d *Daemon) runtimeConfigFrom(repo, configPath string, started bool, load func(config.Options) (*config.Result, error)) (runtimeConfig, error) {
	in := coreconfig.Input{Getenv: d.cfg.Core.Getenv, Started: started}
	if c := d.coreRT(); c != nil {
		in.DefaultSocket, in.DefaultAppHome = c.cfg.Socket, c.cfg.AppHome
	}
	if repo == "" && configPath == "" {
		s, err := coreconfig.Resolve(in)
		return runtimeConfig{Settings: s}, err
	}
	if configPath != "" && !filepath.IsAbs(configPath) && repo != "" {
		configPath = filepath.Join(repo, configPath)
	}
	result, err := load(config.Options{ConfigPath: configPath, RepoRoot: repo})
	if err != nil {
		return runtimeConfig{}, err
	}
	rc := runtimeConfig{Backend: result.Config.GetRuntime().GetBackend(), Experimental: result.Config.GetRuntime().GetCore().GetExperimental(),
		EndpointOverridden: result.Overridden("runtime.core.socket") || result.Overridden("runtime.core.session"), Overrides: repoconfig.Section(result)}
	switch result.Sources["runtime.backend"] {
	case config.SourceProject:
		rc.Path = result.ProjectPath
		if configPath != "" {
			rc.Path = configPath
		}
	case config.SourceUser:
		rc.Path = result.UserPath
		if result.Overridden("runtime.backend") {
			rc.Section = rc.Overrides
		}
	}
	in.Runtime, in.Sources = result.Config.GetRuntime(), result.Sources
	in.ProjectPath, in.UserPath = result.ProjectPath, result.UserPath
	in.Section, in.Overridden = rc.Overrides, result.Overridden
	in.Named = configPath != "" || os.Getenv("HERDSMAN_CONFIG") != ""
	if configPath != "" {
		in.ProjectPath = configPath
	}
	if rc.Settings, err = coreconfig.Resolve(in); err != nil {
		return runtimeConfig{}, &runtime.Error{Code: runtime.CodeInvalidRuntimeConfig, Msg: err.Error()}
	}
	return rc, nil
}

// keptEndpoint is the endpoint a run of a route on core uses: the one its
// latest start persisted, for a route that exists, else the config's. A
// config that names another endpoint for an existing route is refused with
// backend_migration_required: the route never moves to another core. The user's
// settings for this repository alone name one for new routes only, so they
// refuse nothing here, and neither does a config whose own word on the endpoint
// they would replace or that cannot be told because they are unusable.
func keptEndpoint(rc runtimeConfig, latest *ops.Operation, persisted string) (coreconfig.Endpoint, error) {
	want := rc.Settings.Endpoint()
	if latest == nil || persisted != runtime.BackendCore {
		return want, nil
	}
	kept, ok := route.CoreEndpointOf(latest)
	if !ok {
		// Without a record nobody can tell whether the route is on the core that
		// the repository's file names.
		if why := rc.Settings.LeftOut; why != nil {
			return want, &runtime.Error{Code: runtime.CodeInvalidRuntimeConfig, Msg: why.Error()}
		}
		return want, nil
	}
	if rc.Settings.Explicit && !rc.EndpointOverridden && filepath.Clean(kept.Socket) != filepath.Clean(want.Socket) {
		return kept, &runtime.Error{Code: runtime.CodeBackendMigrationRequired, Msg: fmt.Sprintf(
			"the route runs on the core at %s, persisted with its start; the config names %s (%s). Remove socket and session from [runtime.core], or stop the route and start it again under another name to run it there",
			kept.Socket, want.Socket, rc.Settings.Socket.From)}
	}
	if kept.Binary == "" {
		// The start is from before the program was recorded.
		kept.Binary = coreconfig.DefaultBinary
	}
	return kept, nil
}

// keptApp is the settings with the app of a route's latest start in place of
// the config's. A start from before the app was recorded has the daemon's own.
func keptApp(s coreconfig.Settings, latest *ops.Operation) coreconfig.Settings {
	if _, ok := route.CoreEndpointOf(latest); !ok {
		return s
	}
	const from = "the route's app, persisted with its start"
	app := route.CoreAppOf(latest)
	s.AppBinary = coreconfig.Setting{Value: coreconfig.DefaultAppBinary, From: coreconfig.FromDefault}
	if s.AppHome.From != coreconfig.FromDefault {
		s.AppHome = coreconfig.Setting{Value: "the daemon's own", From: coreconfig.FromDefault}
	}
	if app.Binary != "" {
		s.AppBinary = coreconfig.Setting{Value: app.Binary, From: from}
	}
	if app.Home != "" {
		s.AppHome = coreconfig.Setting{Value: app.Home, From: from}
	}
	return s
}

// timeouts are a launch's timeouts: what the config sets, else what the
// daemon was configured with, else the defaults.
func (c *coreRuntime) timeouts(s coreconfig.Settings) core.Timeouts {
	t := c.cfg.Timeouts
	if s.ConnectSet || t.Connect == 0 {
		t.Connect = s.Connect
	}
	if s.ReadySet || t.Ready == 0 {
		t.Ready = s.Ready
	}
	if s.VisibilitySet || t.Visibility == 0 {
		t.Visibility = s.Visibility
	}
	return t
}

// launchFor is the core half of a run with these settings on endpoint.
func (c *coreRuntime) launchFor(s coreconfig.Settings, endpoint coreconfig.Endpoint) *route.CoreLaunch {
	l := c.launch()
	l.Socket, l.Endpoint, l.App, l.Timeouts = endpoint.Socket, endpoint, s.App(), c.timeouts(s)
	return l
}

// appOf is the app of an [runtime.app] choice: its program over the daemon's
// runner and its home, or the daemon's own for what it leaves empty.
func (c *coreRuntime) appOf(a coreconfig.App) *herdrapp.App {
	if a == (coreconfig.App{}) {
		return c.app
	}
	home := a.Home
	if home == "" {
		home = c.cfg.AppHome
	}
	runner := c.cfg.App
	if a.Binary != "" {
		switch r := runner.(type) {
		case herdrapp.ExecRunner:
			r.Binary = a.Binary
			runner = r
		case interface {
			WithBinary(string) herdrapp.Runner
		}:
			runner = r.WithBinary(a.Binary)
		}
	}
	return herdrapp.New(runner, home)
}

// routeCore is what a route on core persisted with its start: its endpoint
// and its app.
type routeCore struct {
	endpoint coreconfig.Endpoint
	app      coreconfig.App
}

// remember records what a route's start persisted, as it is journaled.
func (c *coreRuntime) remember(repo, name string, endpoint coreconfig.Endpoint, app coreconfig.App) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.routes == nil {
		c.routes = map[string]routeCore{}
	}
	c.routes[repo+"\x00"+name] = routeCore{endpoint: endpoint, app: app}
}

// routeOf is what a route on core persisted: from memory, else from its
// latest start in the journal.
func (c *coreRuntime) routeOf(repo, name string) (routeCore, bool) {
	if repo == "" || name == "" {
		return routeCore{}, false
	}
	c.mu.Lock()
	got, ok := c.routes[repo+"\x00"+name]
	c.mu.Unlock()
	if ok {
		return got, true
	}
	starts, err := (&routeService{d: c.d}).starts(route.UpKey(repo, name))
	if err != nil || len(starts) == 0 {
		return routeCore{}, false
	}
	latest := starts[len(starts)-1]
	ep, ok := route.CoreEndpointOf(latest)
	if !ok {
		return routeCore{}, false
	}
	app := route.CoreAppOf(latest)
	c.remember(repo, name, ep, app)
	return routeCore{endpoint: ep, app: app}, true
}

// endpointOf is the socket of the core a route runs on: its persisted
// endpoint, else this daemon's default.
func (c *coreRuntime) endpointOf(repo, name string) string {
	if rc, ok := c.routeOf(repo, name); ok && rc.endpoint.Socket != "" {
		return rc.endpoint.Socket
	}
	return c.cfg.Socket
}

// coreApp is the app a herdr-core step of a route shows its agents in; nil
// before the core backend is ready, which leaves the provider's own.
func (d *Daemon) coreApp(a coreconfig.App) *herdrapp.App {
	if c := d.coreRT(); c != nil {
		return c.appOf(a)
	}
	return nil
}

// routeProvider is the core provider of a route: on the endpoint and with the
// app its start persisted.
func (c *coreRuntime) routeProvider(repo, name string) *core.Provider {
	p := c.provider(c.endpointOf(repo, name))
	if rc, ok := c.routeOf(repo, name); ok && rc.app != (coreconfig.App{}) {
		p.App = c.appOf(rc.app)
	}
	return p
}

// appFor is the app an execution's route shows its agents in, as its start
// journaled it; nil for the daemon's own.
func (c *coreRuntime) appFor(e runtime.Execution) *herdrapp.App {
	if e.Route == "" {
		// A task agent has no route start: its record holds the app it was
		// launched with. One from before that was kept has the app of its
		// repository's config, without settings that did not count then.
		if e.App != nil && e.App.Chosen != nil {
			if app := (coreconfig.App{Binary: e.App.Chosen.Binary, Home: e.App.Chosen.Home}); app != (coreconfig.App{}) {
				return c.appOf(app)
			}
			return nil
		}
		if rc, err := c.d.runtimeConfigFrom(e.Repo, "", true, loadWithoutView); err == nil && rc.Settings.App() != (coreconfig.App{}) {
			return c.appOf(rc.Settings.App())
		}
		return nil
	}
	rc, ok := c.routeOf(e.Repo, e.Route)
	if !ok || rc.app == (coreconfig.App{}) {
		return nil
	}
	return c.appOf(rc.app)
}
