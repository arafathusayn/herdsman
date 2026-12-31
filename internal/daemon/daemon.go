package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/automations"
	"github.com/arafathusayn/herdsman/internal/cloudlink"
	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/routename"
	"github.com/arafathusayn/herdsman/internal/routesfile"
	"github.com/arafathusayn/herdsman/internal/statedir"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// Config is a daemon's settings. Tests inject the clock, the crash hook,
// the Herdr socket and the process lister.
type Config struct {
	// PrivateHome is the folder no sandboxed agent can reach; the daemon's
	// files and the inboxes live under it.
	PrivateHome string
	// Home is the user's home folder, where the account lock lives.
	Home string
	// Version is the daemon's build version (5.6).
	Version string
	// Executable is the installed herdsman binary (setup proof, upgrade
	// check).
	Executable string
	// HerdrSocket is the default Herdr socket of new routes.
	HerdrSocket string
	// LockWait is the input lock's tries (default 6).
	LockWait int
	// HeartbeatEvery is the scheduler's period (default 60 s).
	HeartbeatEvery time.Duration

	Now   func() time.Time
	Sleep func(time.Duration)
	Log   func(string)
	// Crash is a test hook called at injected crash points.
	Crash func(point string)
	// Keychain stores keychain credentials (nil: the macOS security tool).
	Keychain Keychain
	// Secrets keeps the sign-in of usage reporting (nil: the system's keychain).
	Secrets identity.Secrets
	// CloudIssuer is the only provider that a sign-in at a Herdsman Cloud goes to
	// (empty: Google).
	CloudIssuer string
	// Procs lists the user's processes for the adoption drain (nil: the
	// system's).
	Procs func() ([]Proc, error)
	// DrainWait bounds the adoption drain (default 60 s).
	DrainWait time.Duration
	// Inspect opens and migrates the state directory and serves reads only:
	// no route starts, nothing is reconciled, retried, signalled or delivered.
	Inspect bool
	// Effects and Checks are the operation engine's registered step kinds.
	Effects map[string]ops.Effect
	Checks  map[string]ops.Check
	// Recovery replaces the backend of a route's delete. Nil: the daemon's undo.
	Recovery route.Recovery
	// RouteDown frees a route's tasks, for a delete that does not keep them.
	// Nil frees nothing and refuses the delete while a task is recorded for
	// the route.
	RouteDown func(ctx context.Context, repo, folder string) error
	// RouteTeardown stops a route's task processes (nil: the worktree service).
	RouteTeardown func(ctx context.Context, repo, folder string) error
	// Sink receives the operations' outbox (nil: events wait in the store).
	Sink ops.Sink
	// OpsFault is called at the operation engine's step boundaries.
	OpsFault func(point string)
	// Retention bounds the snapshots; the zero value is the defaults.
	Retention ops.Retention
	// RetentionPolicy, when set, replaces Retention and is read at each use.
	RetentionPolicy func() (ops.Retention, error)
	// Usage reads the [usage] settings at each use. Nil reports nothing. Its error is
	// logged and shown, so it has no value of the settings in it.
	Usage func() (*configv1.Usage, error)
	// UsageClock is what the senders of the reports wait by (nil: the system's).
	UsageClock send.Clock
	// HoldUsage leaves the reports where they wait, for tests that look at them.
	HoldUsage bool
	// Core configures the herdr-core backend (zero: the user's own).
	Core CoreConfig
	// Notice tunes the notice service and its worker socket (zero: the
	// defaults of the herdr-core spec, section 10).
	Notice NoticeConfig
}

// Daemon is one running daemon.
type Daemon struct {
	cfg Config

	mu        sync.Mutex
	regMu     sync.Mutex // serializes routes.json changes
	upMu      sync.Mutex // serializes route starts until they are journaled
	routes    map[string]*Route
	held      map[string]string // route to why it is not served
	credIndex map[string]credRef
	streams   map[string]int // per party key, "view", "all"
	sem       chan struct{}
	upgrading bool
	started   time.Time
	info      DaemonInfo // as it is on the disk; Start has it, and then usage.mu
	acct      *os.File
	ln        net.Listener
	srv       *http.Server
	done      chan struct{}
	stopOnce  sync.Once
	// stopping is closed when Stop begins, before it waits for regMu: what is
	// under way ends early, and nothing else registers or starts a route. A
	// signal during the start closes it too.
	stopping  chan struct{}
	beginOnce sync.Once

	stateLock *os.File
	acctDB    store.Conn
	ops       *ops.Engine
	tasks     *taskJournal
	tasksOnce sync.Once
	recovery  *ops.Recovery
	worktrees *WorktreeService
	// routeDown is cfg.RouteDown, or the check that a route has no tasks left.
	routeDown func(ctx context.Context, repo, folder string) error
	teardowns *teardownJournal
	// exportGate keeps route and registry writers out of an export's copy.
	exportGate sync.RWMutex
	// waitingGate keeps a route's waiting work out of it, for the calls that
	// pass the export gate. An export takes it second, so whoever finds it
	// closed holds no export gate and no gated operation is under way.
	waitingGate sync.RWMutex
	// verbLocks holds one mutex for each route a lifecycle verb was asked of.
	verbLocks  sync.Map
	opsCancel  context.CancelFunc
	coreCancel context.CancelFunc
	opsCtx     context.Context
	// later has the operations that a goroutine of driveLater drives or waits
	// for, and whether it was asked again since. mu guards it.
	later map[string]bool
	bg    sync.WaitGroup

	turns   turnWatch       // agents seen working, for the route's trace
	callers *route.Callers  // who asked for each route start
	core    *coreRuntime    // herdr-core's launch socket and reconcilers
	notices *notice.Service // the notices of herdr-core executions
	worker  *workerServer   // the worker socket, which serves only notices
	usage   usageReceiver   // the port that the agents' tools report their use to
	// usageApp is the part of it for the agents in the herdr app.
	usageApp appUsage
	auth     signIns
	// cloud is the sign-in at a Herdsman Cloud, a beta. It does nothing until a person
	// signs in.
	cloud *cloudlink.Link
	// usageSettings reads [usage] for both.
	usageSettings     settingsReader[*configv1.Usage]
	retentionSettings settingsReader[ops.Retention]
	// readProc gives one row of the process table (default: that of the system).
	// Tests replace it.
	readProc func(int) (procFacts, error)

	hub  *eventHub     // the topics the event stream and long poll read
	view *registryView // publishes the routes into hub

	autoOnce sync.Once              // starts the runtime automation worker
	autoQ    chan automations.Event // runtime events waiting for automations
}

type credRef struct{ route, name string }

// Paths of the daemon's own files.
func (d *Daemon) daemonDir() string  { return filepath.Join(d.cfg.PrivateHome, "daemon") }
func (d *Daemon) runDir() string     { return filepath.Join(d.cfg.PrivateHome, "run") }
func (d *Daemon) routesFile() string { return filepath.Join(d.daemonDir(), "routes.json") }

// SocketPath is the daemon socket of a private home (3.3).
func SocketPath(privateHome string) string { return filepath.Join(privateHome, "run", "daemon.sock") }

// AccountLockPath is the per-account singleton lock (3.4, 3.6).
func AccountLockPath(home string) string { return filepath.Join(home, ".herdsman-daemon.lock") }

// New makes a daemon with defaults filled in.
func New(cfg Config) *Daemon {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = time.Sleep
	}
	if cfg.LockWait == 0 {
		cfg.LockWait = 6
	}
	if cfg.HeartbeatEvery == 0 {
		cfg.HeartbeatEvery = 60 * time.Second
	}
	if cfg.DrainWait == 0 {
		cfg.DrainWait = 60 * time.Second
	}
	if cfg.UsageClock == nil {
		cfg.UsageClock = send.SystemClock{}
	}
	hub := newEventHub()
	d := &Daemon{hub: hub, view: newRegistryView(hub), callers: route.NewCallers(), cfg: cfg, routes: map[string]*Route{}, held: map[string]string{}, credIndex: map[string]credRef{},
		streams: map[string]int{}, sem: make(chan struct{}, 32), done: make(chan struct{}), stopping: make(chan struct{})}
	d.usage.senders = send.New(context.Background(), cfg.UsageClock, d.logf)
	d.usageApp.init(d)
	d.cloud = newCloudLink(d)
	if sink, ok := cfg.Sink.(*AutomationSink); ok {
		sink.pauseOnCore(d.routeOnCore, d.pauseRoute)
		sink.orchestrator = d.orchestratorOf
	}
	return d
}

func (d *Daemon) now() time.Time                    { return d.cfg.Now() }
func (d *Daemon) sleep(t time.Duration)             { d.cfg.Sleep(t) }
func (d *Daemon) herdr(socket string) *herdr.Client { return herdr.New(socket) }

// AccountLock is the content of the account lock file (5.7).
type AccountLock struct {
	PID         int    `json:"pid"`
	Version     string `json:"version"`
	Start       int64  `json:"start"`
	PrivateHome string `json:"private_home"`
	Socket      string `json:"socket"`
}

// ErrRunning is a second daemon of this account (3.6).
type ErrRunning struct {
	Holder AccountLock
	// words replace the usual ones, where the command knows more about the way out.
	words string
}

func (e *ErrRunning) Error() string {
	if e.words != "" {
		return e.words
	}
	return e.Holder.runs()
}

// ReadAccountLock reads the account lock's content (informative only), as
// strict JSON.
func ReadAccountLock(home string) (AccountLock, bool) {
	l, err := readAccountLock(home)
	return l, err == nil
}

// readAccountLock is ReadAccountLock with the reason: a missing or
// unreadable file, or a record that is refused (not strict JSON of the
// record, or no pid).
func readAccountLock(home string) (AccountLock, error) {
	b, err := readSmall(AccountLockPath(home), 4096)
	if err != nil {
		return AccountLock{}, err
	}
	var l AccountLock
	if err := strictDecode(b, &l); err != nil {
		return AccountLock{}, err
	}
	if l.PID <= 0 {
		return AccountLock{}, fmt.Errorf("pid %d", l.PID)
	}
	return l, nil
}

// accountLockState probes the account lock: held, not held (only when the
// file does not exist or a shared lock is granted), or an error naming the
// file to inspect when the probe cannot tell. Every caller fails closed on
// the error: it is never "not held".
func accountLockState(home string) (bool, error) {
	return lockState(AccountLockPath(home), "account lock")
}

// stateLockState is accountLockState for the lock inside a state directory. A daemon that
// got the folder through HERDSMAN_STATE_DIR has its account lock somewhere else.
func stateLockState(privateHome string) (bool, error) {
	return lockState(filepath.Join(privateHome, stateLockName), "lock of the state directory")
}

func lockState(p, name string) (bool, error) {
	f, err := os.OpenFile(p, os.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the %s cannot be checked (%v); inspect %s", name, err, p)
	}
	defer f.Close()
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); {
	case err == nil:
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return true, nil
	default:
		return false, fmt.Errorf("the %s cannot be checked (%v); inspect %s", name, err, p)
	}
}

// takeAccountLock takes the per-account singleton (3.6).
func (d *Daemon) takeAccountLock() error {
	f, err := d.takeLockFile(AccountLockPath(d.cfg.Home), func() AccountLock {
		l, _ := ReadAccountLock(d.cfg.Home)
		return l
	})
	if err != nil {
		return err
	}
	d.acct = f
	// The account lock's place depends on how the folder was selected, so
	// a second lock inside the folder holds one daemon per state directory.
	state := filepath.Join(d.cfg.PrivateHome, stateLockName)
	f, err = d.takeLockFile(state, func() AccountLock {
		var l AccountLock
		if b, err := readSmall(state, 4096); err == nil {
			_ = strictDecode(b, &l)
		}
		return l
	})
	if err != nil {
		_ = d.acct.Close()
		d.acct = nil
		return err
	}
	d.stateLock = f
	// Only the daemon that has both names itself, or one refused at the
	// second would leave its record as the running daemon's.
	d.recordLock(d.acct)
	d.recordLock(d.stateLock)
	return nil
}

// stateLockName is the lock file inside a state directory.
const stateLockName = ".herdsman-state.lock"

// takeLockFile locks p exclusively; holder names the daemon that has it
// already.
func (d *Daemon) takeLockFile(p string, holder func() AccountLock) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		refused := &ErrRunning{Holder: holder()}
		if home := refused.Holder.PrivateHome; home != "" {
			s := &Supervisor{Binary: d.cfg.Executable, OnPath: firstOnPath(os.Getenv("PATH"))}
			_, s.StateSet = os.LookupEnv(statedir.Env)
			if filepath.Clean(d.cfg.Home) == filepath.Clean(d.cfg.PrivateHome) { // See statedir.Dir.LockHome.
				s.State = d.cfg.PrivateHome
			}
			refused.words = refused.Holder.runs() + ". Use it, or look at it with: " + s.commandFor(home, "status")
		}
		return nil, refused
	}
	return f, nil
}

// recordLock writes this daemon's record into a lock file it holds.
func (d *Daemon) recordLock(f *os.File) {
	b, _ := encode(AccountLock{PID: os.Getpid(), Version: d.cfg.Version, Start: d.now().Unix(), PrivateHome: d.cfg.PrivateHome, Socket: SocketPath(d.cfg.PrivateHome)})
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt(append(b, '\n'), 0)
		_ = f.Sync()
	}
}

// RouteEntry is one route of routes.json (5.7).
type RouteEntry struct {
	Inbox       string `json:"inbox"`
	Repo        string `json:"repo"`
	HerdrSocket string `json:"herdr_socket"`
	Created     int64  `json:"created"`
}

// RoutesFile is routes.json.
type RoutesFile struct {
	Version int                   `json:"version"`
	Routes  map[string]RouteEntry `json:"routes"`
}

// ReadRoutes reads a private home's routes.json (empty when absent).
func ReadRoutes(privateHome string) (RoutesFile, error) {
	rf := RoutesFile{Version: 1, Routes: map[string]RouteEntry{}}
	b, err := readSmall(filepath.Join(privateHome, "daemon", "routes.json"), routesfile.MaxRead)
	if errors.Is(err, os.ErrNotExist) {
		return rf, nil
	}
	if err != nil {
		return rf, err
	}
	if err := strictDecode(b, &rf); err != nil || rf.Version != 1 {
		return rf, fmt.Errorf("invalid routes.json: %v", err)
	}
	if rf.Routes == nil {
		rf.Routes = map[string]RouteEntry{}
	}
	return rf, nil
}

// DaemonInfo is daemon.json (3.4).
type DaemonInfo struct {
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	PID      int    `json:"pid"`
	Start    int64  `json:"start"`
	Socket   string `json:"socket"`
	// UsageRun names the last daemon that counted usage, so that a start sees whether what is
	// left of its sessions is really of the last one. UsageLostSince is since when counts may be
	// missing. A daemon that knows neither leaves both out, and the next one sees that too.
	UsageRun       string `json:"usage_run,omitempty"`
	UsageLostSince int64  `json:"usage_lost_since,omitempty"`
}

// validName checks a route or repository name: a path segment, by the
// rule the route database readers share (routename).
func validName(s string) bool { return routename.Valid(s) }

// checkPrivateHome creates (mode 700) and checks the private home.
func checkPrivateHome(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("private home %s must be absolute", p)
	}
	if err := os.MkdirAll(p, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(p)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("private home %s is not a folder", p)
	}
	if st.Mode().Perm() != 0o700 {
		return fmt.Errorf("private home %s must have mode 700", p)
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Getuid() {
		return fmt.Errorf("private home %s must be owned by this user", p)
	}
	if len(SocketPath(p)) > 103 {
		return fmt.Errorf("socket path %s is longer than the 104-byte limit; use a shorter private home", SocketPath(p))
	}
	return nil
}

// Start takes the singleton, opens every route and listens on the socket.
// Serve runs until Stop. A failure after the account lock unwinds what
// this Start took: the routes it opened, the listener and the lock.
func (d *Daemon) Start() (err error) {
	if err := checkPrivateHome(d.cfg.PrivateHome); err != nil {
		return err
	}
	if err := d.takeAccountLock(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			d.unwindStart()
		}
	}()
	for _, dir := range []string{d.daemonDir(), d.runDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		_ = os.Chmod(dir, 0o700)
	}
	d.started = d.now()
	d.info = d.readInfo()
	if err := d.writeInfo(func(i *DaemonInfo) {
		i.Version, i.Protocol, i.PID, i.Start, i.Socket = d.cfg.Version, Protocol, os.Getpid(), d.started.Unix(), SocketPath(d.cfg.PrivateHome)
	}); err != nil {
		return err
	}
	if err := d.openOps(); err != nil {
		return err
	}
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return err
	}
	if d.cfg.Inspect {
		if err := d.startInspect(rf); err != nil {
			return err
		}
		return d.listen()
	}
	coreCtx, coreCancel := context.WithCancel(context.Background())
	d.coreCancel = coreCancel
	if err := d.startCore(coreCtx); err != nil {
		d.logf("herdr-core: %v", err)
	}
	d.startNotices()
	d.resumeAdoptions()
	names := make([]string, 0, len(rf.Routes))
	for n := range rf.Routes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		d.mu.Lock()
		_, served := d.routes[n]
		d.mu.Unlock()
		if !served {
			d.openRoute(n, rf.Routes[n])
		}
	}
	if err := d.listen(); err != nil {
		return err
	}
	if err := d.listenWorker(); err != nil {
		return err
	}
	d.takeUsage()
	d.touchHeartbeat() // Not before: takeUsage wants to know when the last daemon was there.
	d.sweepUsageFiles()
	d.usageApp.unlinkSecrets()
	d.tidySignIns()
	d.checkUsage()
	d.cloud.Tick()
	return nil
}

// listen opens the daemon's socket.
func (d *Daemon) listen() error {
	sock := SocketPath(d.cfg.PrivateHome)
	_ = os.Remove(sock) // stale: this process holds the account lock
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return err
	}
	d.ln = &peerListener{Listener: ln}
	d.srv = &http.Server{Handler: boundReplies(d.handler()), ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) }}
	return nil
}

func (d *Daemon) closeStateLock() {
	if d.stateLock != nil {
		_ = d.stateLock.Close()
		d.stateLock = nil
	}
}

// unwindStart frees what a failed Start took. The retained inbox locks
// stay, as on any stop, for the next start to take back.
func (d *Daemon) unwindStart() {
	d.closeEvents()
	d.mu.Lock()
	routes := make([]*Route, 0, len(d.routes))
	for _, r := range d.routes {
		routes = append(routes, r)
	}
	d.routes = map[string]*Route{}
	d.mu.Unlock()
	for _, r := range routes {
		r.stop()
	}
	if d.ln != nil {
		_ = d.ln.Close()
		d.ln = nil
	}
	if d.worker != nil {
		_ = d.worker.ln.Close()
		d.worker = nil
	}
	d.usageSettings.close()
	d.stopCore()
	d.stopUsageAndAuth()
	d.stopCloud()
	d.closeOps()
	d.closeStateLock()
	if d.acct != nil {
		_ = d.acct.Close()
		d.acct = nil
	}
}

// Serve answers requests until Stop; it runs the scheduler too.
func (d *Daemon) Serve(ctx context.Context) error {
	if ctx.Err() != nil || d.refuseStopping() != nil {
		d.stopUnserved()
		return nil
	}
	if !d.cfg.Inspect {
		// First of all: what follows lets agents answer and stops go on.
		d.moveReportDeadlines()
		go d.scheduler(ctx)
		d.observeTurnsLater(ctx)
		go d.tickNotices(ctx)
		d.serveWorker()
		d.startOpsRecovery(ctx)
	}
	errc := make(chan error, 1)
	go func() { errc <- d.srv.Serve(d.ln) }()
	select {
	case err := <-errc:
		d.Stop("stop")
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		d.Stop("stop")
		<-errc
		return nil
	case <-d.done:
		<-errc
		return nil
	}
}

// stopUnserved ends a daemon whose stop came before it served. Callers can wait in
// its open sockets already. They are turned away: an agent's report would be taken
// against a deadline that only a daemon that serves moves.
func (d *Daemon) stopUnserved() {
	_ = d.ln.Close()
	if d.worker != nil {
		_ = d.worker.ln.Close()
	}
	d.Stop("stop")
}

// refuseStopping refuses to register or start a route once Stop has begun. The
// caller holds regMu: a route is there before Stop looks for the last ones, or
// it never comes.
func (d *Daemon) refuseStopping() *APIError {
	select {
	case <-d.stopping:
		return Errf("busy", "the daemon is stopping; retry when it runs again")
	default:
		return nil
	}
}

// lastRoutes are the routes that Stop has to end. A change of the registry that
// is under way ends first. Its waits end with d.stopping; what is left of it is
// work on files, or on a route that Stop has to wait for anyhow. So this has no
// deadline of its own: past one, that work could still write after the account
// lock is free. A process that is stuck in it is ended by its supervisor, and
// the lock with it.
func (d *Daemon) lastRoutes() []*Route {
	d.regMu.Lock()
	defer d.regMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	routes := make([]*Route, 0, len(d.routes))
	for _, r := range d.routes {
		routes = append(routes, r)
	}
	return routes
}

// Stop drains: a shutdown event to every waiting call, the routes stop, the
// socket closes, the account lock is freed.
func (d *Daemon) Stop(reason string) {
	d.stopOnce.Do(func() {
		d.beginStop()
		routes := d.lastRoutes()
		d.crash("stop.routes")
		d.closeEvents()
		for _, r := range routes {
			_ = r.do(context.Background(), func() *APIError {
				for s := range r.subs {
					s.push(frame{ev: &Event{Type: "shutdown", Time: d.now().Unix(), Reason: reason}})
					s.close()
				}
				return nil
			})
			r.stop()
		}
		d.stopWorker()
		if d.srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = d.srv.Shutdown(ctx)
			cancel()
		}
		_ = os.Remove(SocketPath(d.cfg.PrivateHome))
		d.usageSettings.close()
		d.stopCore()
		d.stopUsageAndAuth()
		d.stopCloud()
		d.closeOps()
		d.closeStateLock()
		if d.acct != nil {
			_ = d.acct.Close()
		}
		close(d.done)
	})
}

// beginStop ends what waits for a person or for the stop, and lets no route open any more.
// It is the first step of Stop, and all that a daemon can do about one while it still starts.
func (d *Daemon) beginStop() {
	d.beginOnce.Do(func() {
		d.mu.Lock()
		d.upgrading = true
		d.mu.Unlock()
		d.usage.gate.close()
		close(d.stopping)
	})
}

// Done is closed when the daemon has stopped.
func (d *Daemon) Done() <-chan struct{} { return d.done }

// openRoute opens and starts a registered route; a failure holds it
// (health shows why) and the scheduler retries. Once the daemon serves, the
// caller holds regMu from its look at the registry on, or a route removed
// meanwhile would be served and announced again. Once the daemon stops, a route
// is held too: the next start opens it.
func (d *Daemon) openRoute(name string, e RouteEntry) {
	if e := d.refuseStopping(); e != nil {
		d.mu.Lock()
		d.held[name] = e.Message
		d.mu.Unlock()
		return
	}
	if pendingAdoption(e.Inbox) {
		d.mu.Lock()
		d.held[name] = "adopting"
		d.mu.Unlock()
		return
	}
	r := newRoute(d, name, e.Inbox)
	if err := r.open(); err != nil {
		d.logf("route %s held: %v", name, err)
		d.mu.Lock()
		d.held[name] = err.Error()
		d.mu.Unlock()
		return
	}
	r.start()
	d.mu.Lock()
	delete(d.held, name)
	d.routes[name] = r
	d.mu.Unlock()
	d.view.attach(r)
}

// route returns a served route.
func (d *Daemon) route(name string) (*Route, *APIError) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r, ok := d.routes[name]; ok {
		return r, nil
	}
	if why, ok := d.held[name]; ok {
		return nil, Errf("route_unowned", "route %s is not served yet: %s", name, why)
	}
	return nil, Errf("unknown_route", "route %s is not registered", name)
}

// routeEntry is a route's routes.json entry.
func (d *Daemon) routeEntry(name string) (RouteEntry, bool) {
	rf, err := ReadRoutes(d.cfg.PrivateHome)
	if err != nil {
		return RouteEntry{}, false
	}
	e, ok := rf.Routes[name]
	return e, ok
}

// herdrFor is the Herdr client of a route.
func (d *Daemon) herdrFor(name string) *herdr.Client {
	e, _ := d.routeEntry(name)
	sock := e.HerdrSocket
	if sock == "" {
		sock = d.cfg.HerdrSocket
	}
	return d.herdr(sock)
}

// indexCredentials replaces a route's entries in the credential index.
func (d *Daemon) indexCredentials(route string, creds map[string]credential) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, v := range d.credIndex {
		if v.route == route {
			delete(d.credIndex, k)
		}
	}
	for n, c := range creds {
		if c.SHA256 != "" {
			d.credIndex[c.SHA256] = credRef{route: route, name: n}
		}
	}
}

// touchHeartbeat touches daemon/heartbeat (3.4).
func (d *Daemon) touchHeartbeat() {
	p := filepath.Join(d.daemonDir(), "heartbeat")
	now := d.now()
	if err := os.Chtimes(p, now, now); err != nil {
		_ = os.WriteFile(p, []byte(strconv.FormatInt(now.Unix(), 10)+"\n"), 0o600)
		_ = os.Chtimes(p, now, now)
	}
}

// exeStamp is the executable's size, mtime and inode (5.6 upgrade check).
func exeStamp(p string) string {
	st, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%d", st.Size(), st.ModTime().UnixNano(), inode(st))
}

// scheduler is the daemon's one timer (3.2): the heartbeat, the
// executable check and the retry of held routes, every HeartbeatEvery.
func (d *Daemon) scheduler(ctx context.Context) {
	stamp := exeStamp(d.cfg.Executable)
	d.usageApp.tick() // It finds what runs from before.
	t := time.NewTimer(d.cfg.HeartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.done:
			return
		case <-t.C:
		}
		d.touchHeartbeat()
		d.tidySignIns()
		d.checkUsage()
		d.retryUsage()
		d.usageApp.tick()
		d.cloud.Tick()
		if s := exeStamp(d.cfg.Executable); stamp != "" && s != stamp {
			d.logf("the executable changed; stopping for the supervisor to start the new binary")
			go d.Stop("upgrade")
			return
		}
		// An export is copying the routes: this tick's work waits for the next.
		if d.exportGate.TryRLock() {
			d.retryHeld()
			d.checkHealth(ctx)
			d.exportGate.RUnlock()
		}
		t.Reset(d.cfg.HeartbeatEvery)
	}
}

// checkHealth rechecks each served route's proof files (stat-gated by the
// hash cache) on its actor, so a policy changed while the route is idle
// publishes its health event without waiting for a write (9.2).
func (d *Daemon) checkHealth(ctx context.Context) {
	d.mu.Lock()
	routes := make([]*Route, 0, len(d.routes))
	for _, r := range d.routes {
		routes = append(routes, r)
	}
	d.mu.Unlock()
	for _, r := range routes {
		// A route busy with a long operation is checked on the next tick;
		// the heartbeat never waits behind it.
		rctx, cancel := context.WithTimeout(ctx, time.Second)
		_ = r.do(rctx, func() *APIError { r.healthChanged(); return nil })
		cancel()
	}
}

// retryHeld retries routes that could not be opened.
func (d *Daemon) retryHeld() {
	d.resumeAdoptions()
	d.mu.Lock()
	var names []string
	for n := range d.held {
		names = append(names, n)
	}
	d.mu.Unlock()
	sort.Strings(names)
	for _, n := range names {
		d.regMu.Lock()
		d.mu.Lock()
		_, served := d.routes[n]
		d.mu.Unlock()
		if e, ok := d.routeEntry(n); ok && !served {
			d.openRoute(n, e)
		}
		d.regMu.Unlock()
	}
}

// herdrSocketPath is the default Herdr session's socket.
func herdrSocketPath() (string, error) { return herdr.SocketPath("") }
