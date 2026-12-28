package daemon

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/toolfiles"
)

// The herdr app starts an agent with a line that it types into a shell. So the
// secret of a session cannot be in the environment of the tool alone. Antigravity
// runs its status line, which can read the secret from a private file. Claude Code
// and Codex have no such way, and start as they are.

const (
	// appWait is how long a start waits for the usage reports, before it and after
	// it.
	appWait = 2 * time.Second
	// appSweepEvery is how often the folders of starts that nobody knows are looked
	// at, and how old they have to be. A start whose answer was lost can still run.
	appSweepEvery = 10 * time.Minute
	// appUnknownFor is how long the status names a start whose process is not known,
	// because nobody can tell when it ends.
	appUnknownFor = time.Hour
)

// appServices are the kinds of the herdr app that can report from there, by the name
// of their service, and appPrograms the names of their processes.
var (
	appServices = map[string]string{"agy": "antigravity", "antigravity": "antigravity"}
	appPrograms = map[string]string{"antigravity": "agy"}
)

// appUsage is the usage of the agents that herdsman starts in the herdr app. It
// implements runtime.StartReporter.
type appUsage struct {
	d *Daemon

	table core.ProcessTable // nil is that of herdr-core, or this machine's

	mu    sync.Mutex
	runs  map[string]*appRun // by their id
	swept time.Time
}

// appRun is one process of a tool that started in the app.
type appRun struct {
	endpoint, pane, name, service string
	url                           string // where its status line reports to
	process                       runtime.ProcessEvidence
	unknown                       time.Time // not zero: process is not known, and this is since when
	stopped                       bool      // its pane was closed, so it reports no more
}

// appStart is what was made for one start.
type appStart struct {
	id, service, url string
	args             []string
	err              error // why it does not report
}

func (a *appUsage) root() string            { return filepath.Join(a.d.daemonDir(), "usage-app") }
func (a *appUsage) folder(id string) string { return filepath.Join(a.root(), id) }
func (a *appUsage) settings(id string) string {
	return filepath.Join(a.folder(id), "settings.json")
}
func (a *appUsage) secret(id string) string { return filepath.Join(a.folder(id), "secret") }

func (a *appUsage) procs() core.ProcessTable {
	return cmp.Or(a.table, a.d.cfg.Core.Procs, core.ProcessTable(core.SystemProcs{}))
}

// Prepare implements runtime.StartReporter.
func (a *appUsage) Prepare(_ context.Context, s runtime.AgentStart) ([]string, func(context.Context, error)) {
	service := appServices[s.Kind]
	url, reports := a.d.usage.place(service)
	if !reports {
		return s.Args, func(context.Context, error) {}
	}
	made := make(chan appStart, 1)
	go func() { made <- a.make(service, url, s) }()
	timer := time.NewTimer(appWait)
	defer timer.Stop()
	start := appStart{service: service, err: errors.New("its settings could not be read in time")}
	select {
	case start = <-made:
	case <-timer.C: // A file on a network folder can hang.
	}
	if start.err != nil {
		start.args = s.Args
	}
	return start.args, func(ctx context.Context, err error) {
		if err != nil {
			return // It can still come, so what was made for it stays until a sweep.
		}
		// The start is done, whatever happens to whoever asked for it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), appWait)
		defer cancel()
		a.begin(ctx, start, s)
	}
}

// make writes the settings of a start into a folder of its own.
func (a *appUsage) make(service, url string, s runtime.AgentStart) appStart {
	out := appStart{id: runtime.NewExecutionID(), service: service, url: url}
	found, err := toolfiles.System().Find(service, s.Cwd, []string{"HOME=" + a.d.cfg.Home})
	if err != nil {
		out.err = err
		return out
	}
	read := func(name string) ([]byte, error) {
		if !filepath.IsAbs(name) {
			return nil, attach.ErrUnreadable // Only the shell of the pane knows from where.
		}
		return toolfiles.Read(name)
	}
	to := attach.Target{URL: url, File: a.settings(out.id), SecretFile: a.secret(out.id)}
	start, err := attach.Attach(service, attach.Start{Args: s.Args}, found, to, read)
	if err != nil {
		out.err = err
		return out
	}
	if out.err = errors.Join(os.MkdirAll(a.root(), 0o700), os.Mkdir(a.folder(out.id), 0o700)); out.err != nil {
		return out
	}
	if out.err = toolfiles.Write(to.File, start.Settings); out.err != nil {
		_ = os.RemoveAll(a.folder(out.id))
	}
	out.args = start.Args
	return out
}

var errWhichProcess = errors.New("its process in the pane cannot be told for certain")

// begin ties a start to its process, and only then gives it a secret. An agent that
// was there before has another process, and so has one that takes its place later.
func (a *appUsage) begin(ctx context.Context, start appStart, s runtime.AgentStart) {
	run := &appRun{endpoint: s.Endpoint, pane: s.Pane, name: s.Name, service: start.service, url: start.url}
	process, err := a.processOf(ctx, start, s)
	run.process = process
	if err != nil {
		run.unknown = time.Now()
		start.err = cmp.Or(start.err, err)
	}
	if start.id == "" {
		start.id = runtime.NewExecutionID()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs == nil {
		a.runs = map[string]*appRun{}
	}
	a.runs[start.id] = run
	if start.err == nil {
		start.err = a.report(start)
	}
	if start.err != nil {
		a.d.usage.uncounted.note(start.id, start.service, s.Name, start.err.Error())
		return
	}
	a.look(start.id)
}

// report begins the session and puts its secret where the status line reads it.
func (a *appUsage) report(start appStart) error {
	secret, err := a.d.usage.begin(start.id, start.service, start.url)
	if err != nil {
		return err
	}
	// The status line can run at any moment, and must not read a half of it.
	unfinished := a.secret(start.id) + ".new"
	if err := toolfiles.Write(unfinished, []byte(secret+"\n")); err == nil {
		if err = os.Rename(unfinished, a.secret(start.id)); err == nil {
			return nil
		}
		_ = os.Remove(unfinished)
	}
	a.d.usage.end(start.id)
	return errors.New("its secret could not be written")
}

// processOf finds the one process that the start became.
func (a *appUsage) processOf(ctx context.Context, start appStart, s runtime.AgentStart) (runtime.ProcessEvidence, error) {
	foreground, err := herdr.New(s.Endpoint).PaneProcesses(ctx, s.Pane)
	if err != nil {
		return runtime.ProcessEvidence{}, errWhichProcess
	}
	pid, matches := 0, 0
	for _, p := range foreground {
		if len(p.Argv) == 0 || filepath.Base(p.Argv[0]) != appPrograms[start.service] {
			continue
		}
		if start.err == nil && !slices.Contains(p.Argv, a.settings(start.id)) {
			continue
		}
		pid = p.PID
		matches++
	}
	if matches != 1 {
		return runtime.ProcessEvidence{}, errWhichProcess
	}
	process, err := core.Evidence(a.procs(), pid)
	if err != nil {
		return runtime.ProcessEvidence{}, errWhichProcess
	}
	return process, nil
}

// Stopped implements runtime.StartReporter. The tool can take a while to end, and
// reads its settings until then.
func (a *appUsage) Stopped(endpoint, pane string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, run := range a.runs {
		if run.endpoint == endpoint && run.pane == pane {
			run.stopped = true
			a.look(id)
		}
	}
}

// tick looks at every process again.
func (a *appUsage) tick(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.runs {
		a.look(id)
	}
	if now := time.Now(); now.Sub(a.swept) >= appSweepEvery {
		a.swept = now
		a.sweep(ctx, now)
	}
}

// look ends the reports of a run whose process is gone, and removes what was made
// for it. The caller holds a.mu.
func (a *appUsage) look(id string) {
	run := a.runs[id]
	if !run.unknown.IsZero() {
		if run.stopped || time.Since(run.unknown) > appUnknownFor {
			a.d.usage.uncounted.forget(id)
			delete(a.runs, id) // A sweep removes the folder when nothing reads it.
		}
		return
	}
	if run.stopped {
		a.revoke(id)
	} else if !a.d.usage.reporting(id, run.url) {
		a.d.usage.uncounted.noteOnce(id, run.service, run.name, "the usage settings or the sign-in changed while it ran; it is counted after a new start")
		a.revoke(id)
	}
	if alive, err := core.Alive(a.procs(), run.process); alive || err != nil {
		return
	}
	a.revoke(id)
	a.d.usage.uncounted.forget(id)
	_ = os.RemoveAll(a.folder(id))
	delete(a.runs, id)
}

func (a *appUsage) revoke(id string) {
	_ = os.Remove(a.secret(id))
	a.d.usage.end(id)
}

var appFolder = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// sweep removes what is left of starts that nobody knows any more, such as those of
// a daemon before. A tool that still runs keeps its settings, without the secret.
// The caller holds a.mu.
func (a *appUsage) sweep(ctx context.Context, now time.Time) {
	if info, err := os.Lstat(a.root()); err != nil || !info.IsDir() {
		return
	}
	folders, err := os.ReadDir(a.root())
	if err != nil {
		return
	}
	var old []string
	for _, folder := range folders {
		id := folder.Name()
		if !folder.IsDir() || !appFolder.MatchString(id) || a.runs[id] != nil {
			continue
		}
		_ = os.Remove(a.secret(id))
		if info, err := folder.Info(); err == nil && now.Sub(info.ModTime()) >= appSweepEvery {
			old = append(old, id)
		}
	}
	if len(old) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	running, err := a.procs().List(ctx)
	if err != nil {
		return // The next sweep does it.
	}
	for _, id := range old {
		if !slices.ContainsFunc(running, func(p core.Proc) bool { return strings.Contains(strings.Join(p.Argv, " "), id) }) {
			_ = os.RemoveAll(a.folder(id))
		}
	}
}

// close takes the secrets back at the end of the daemon.
func (a *appUsage) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.runs {
		a.revoke(id)
	}
}

// place is where a service reports from this machine, when it does.
func (u *usageReceiver) place(service string) (url string, reports bool) {
	if service == "" {
		return "", false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.server == nil || !u.group.Reports(service) {
		return "", false
	}
	return u.url(), true
}

// begin begins the session of a start that is ready to report to url.
func (u *usageReceiver) begin(id, service, url string) (secret string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.server == nil || url != u.url() {
		return "", errors.New("the settings of the usage reports changed while it started")
	}
	if secret, err = u.group.Begin(service); errors.Is(err, usage.ErrOff) {
		return "", errors.New("the usage reports were switched off while it started")
	}
	if err != nil {
		return "", err
	}
	u.keep(id, secret)
	return secret, nil
}

// reporting says whether a start still has its session, and whether url is still
// where the receiver is. While the port is closed, it can open there again.
func (u *usageReceiver) reporting(id, url string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.group.Known(u.sessions[id]) && (u.server == nil || url == u.url())
}
