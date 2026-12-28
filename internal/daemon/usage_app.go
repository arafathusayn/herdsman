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
	"sync/atomic"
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
	// appPrepare is how long a start waits for its settings, with everything that
	// they need. It waits for nothing afterwards.
	appPrepare = 500 * time.Millisecond
	// appConfirm is how long the look for the process of a start may take.
	appConfirm = 2 * time.Second
	// appSweepEvery is how often the folders of starts that nobody knows are looked
	// at, and how old they have to be. A start whose answer was lost can still run.
	appSweepEvery = 10 * time.Minute
	appList       = 5 * time.Second // for the list of all processes
	// appUnknownFor is how long the status names a start whose process is not known,
	// because nobody can tell when it ends.
	appUnknownFor = time.Hour
)

// What the status says of a start. There is no other text, and no path in one.
const (
	appLate      = "its settings for reporting were not ready in time"
	appNoProcess = "its process in the pane cannot be told for certain"
	appNoSecret  = "its secret for reporting could not be written"
	appNoSession = "its reports could not begin"
	appChanged   = "the usage settings or the sign-in changed while it ran; it is counted after a new start"
	appInherited = "in the herdr app: it started before the daemon did, or its start was not confirmed; it is counted after a new start"
)

// appServices are the kinds of the herdr app that can report from there, by the name
// of their service, and appProgram the name of their process.
var appServices = map[string]string{"agy": "antigravity", "antigravity": "antigravity"}

const appProgram = "agy"

// appUsage is the usage of the agents that herdsman starts in the herdr app. It
// implements runtime.StartReporter.
type appUsage struct {
	d     *Daemon
	next  atomic.Uint64 // counts the starts
	swept time.Time     // only the scheduler has it

	mu     sync.Mutex
	runs   map[string]*appRun // by their id
	closed bool               // no secret is given out any more
}

// appRun is one start of a tool in the app. Its fields that change are guarded by
// the mu of appUsage.
type appRun struct {
	id, service, url string
	start            runtime.AgentStart
	number           uint64 // a later start has a higher one
	why              string // why it does not report; empty while it may

	begun   bool                    // the look for its process is done
	process runtime.ProcessEvidence // of that look; without a PID it is not known
	at      time.Time               // when that look was done
	retired bool                    // its pane was closed or taken, so it reports no more
}

func (a *appUsage) root() string            { return filepath.Join(a.d.daemonDir(), "usage-app") }
func (a *appUsage) folder(id string) string { return filepath.Join(a.root(), id) }
func (a *appUsage) settings(id string) string {
	return filepath.Join(a.folder(id), "settings.json")
}
func (a *appUsage) secret(id string) string { return filepath.Join(a.folder(id), "secret") }

func (a *appUsage) procs() core.ProcessTable {
	return cmp.Or(a.d.cfg.Core.Procs, core.ProcessTable(core.SystemProcs{}))
}

// Prepare implements runtime.StartReporter.
func (a *appUsage) Prepare(ctx context.Context, s runtime.AgentStart) ([]string, func(context.Context, error)) {
	nothing := func(context.Context, error) {}
	service := appServices[s.Kind]
	if service == "" {
		return s.Args, nothing
	}
	run := &appRun{id: runtime.NewExecutionID(), service: service, start: s, number: a.next.Add(1)}
	ctx, cancel := context.WithTimeout(ctx, appPrepare)
	defer cancel()
	// A lock or a file on a network folder can hang.
	made := make(chan []string) // It has no room, so nobody can miss a late answer.
	go func(run appRun) {
		defer close(made)
		reports := false
		if run.url, reports = a.d.usage.place(service); !reports || ctx.Err() != nil {
			return
		}
		a.keep(&run)
		args := a.make(&run)
		select {
		case made <- args:
		case <-ctx.Done():
			a.drop(run.id)
			_ = os.RemoveAll(a.folder(run.id))
		}
	}(*run)
	select {
	case args, reports := <-made:
		if reports {
			id := run.id
			return args, func(_ context.Context, err error) { go a.confirm(id, nil, err) }
		}
		if ctx.Err() == nil {
			return s.Args, nothing
		}
	case <-ctx.Done():
	}
	// What still comes of the first one is thrown away.
	run.id, run.why = runtime.NewExecutionID(), appLate
	return s.Args, func(_ context.Context, err error) { go a.confirm(run.id, run, err) }
}

func (a *appUsage) keep(run *appRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs == nil {
		a.runs = map[string]*appRun{}
	}
	a.runs[run.id] = run
}

func (a *appUsage) drop(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.runs, id)
}

// make writes the settings of a start into a folder of its own, and returns the
// arguments with them, or those of before.
func (a *appUsage) make(run *appRun) []string {
	args, err := a.prepare(run)
	if err == nil {
		return args
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	run.why = attach.Reason(err.Error())
	return run.start.Args
}

func (a *appUsage) prepare(run *appRun) ([]string, error) {
	found, err := toolfiles.System().Find(run.service, run.start.Cwd, []string{"HOME=" + a.d.cfg.Home})
	if err != nil {
		return nil, err
	}
	read := func(name string) ([]byte, error) {
		if !filepath.IsAbs(name) {
			return nil, attach.ErrUnreadable // Only the shell of the pane knows from where.
		}
		return toolfiles.Read(name)
	}
	to := attach.Target{URL: run.url, File: a.settings(run.id), SecretFile: a.secret(run.id)}
	start, err := attach.Attach(run.service, attach.Start{Args: run.start.Args}, found, to, read)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(os.MkdirAll(a.root(), 0o700), os.Mkdir(a.folder(run.id), 0o700)); err != nil {
		return nil, err
	}
	if err := toolfiles.Write(to.File, start.Settings); err != nil {
		_ = os.RemoveAll(a.folder(run.id))
		return nil, err
	}
	return start.Args, nil
}

// confirm ties a start to its process, and only then gives it a secret. late is a
// start that is not kept yet. Nobody waits for this: until the secret is there, the
// status line sends nothing.
func (a *appUsage) confirm(id string, late *appRun, failed error) {
	if failed != nil {
		// The tool can still come. Its settings stay until a sweep finds it gone.
		a.drop(id)
		return
	}
	if late != nil {
		a.keep(late)
	}
	a.mu.Lock()
	run := a.runs[id]
	for _, other := range a.runs {
		if other.number < run.number && other.start.Endpoint == run.start.Endpoint && other.start.Pane == run.start.Pane {
			a.retire(other)
		}
	}
	start, reports := run.start, run.why == ""
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), appConfirm)
	defer cancel()
	settings := ""
	if reports {
		settings = a.settings(id)
	}
	process := a.processOf(ctx, start, settings)

	a.mu.Lock()
	defer a.mu.Unlock()
	run.begun, run.process, run.at = true, process, time.Now()
	switch {
	case run.retired || a.closed:
	case run.why != "":
	case process.PID == 0 || ctx.Err() != nil:
		run.why = appNoProcess
	default:
		run.why = a.publish(run)
	}
	if run.why != "" && !run.retired {
		a.d.usage.uncounted.note(id, run.service, start.Name, run.why)
	}
	a.look(run)
}

// publish puts the secret where the status line reads it, and then begins the
// session, so that nothing is counted of a start that cannot report. It returns why
// it did not work. The caller holds a.mu.
func (a *appUsage) publish(run *appRun) (why string) {
	secret, err := usage.NewSecret()
	if err != nil {
		return appNoSecret
	}
	// The status line can run at any moment, and must not read a half of it.
	unfinished := a.secret(run.id) + ".new"
	if toolfiles.Write(unfinished, []byte(secret+"\n")) != nil || os.Rename(unfinished, a.secret(run.id)) != nil {
		a.unlink(run.id)
		return appNoSecret
	}
	if a.d.usage.begin(run.id, run.service, run.url, secret) != nil {
		a.unlink(run.id)
		return appNoSession
	}
	return ""
}

// processOf finds the one process that a start became, or none. The process table
// and herdr are asked in turn, because a number can go to another process between
// two answers. Without settings the program alone has to match.
func (a *appUsage) processOf(ctx context.Context, start runtime.AgentStart, settings string) runtime.ProcessEvidence {
	client := herdr.New(start.Endpoint)
	only := func() int {
		foreground, err := client.PaneProcesses(ctx, start.Pane)
		if err != nil {
			return 0
		}
		foreground = slices.DeleteFunc(foreground, func(p herdr.PaneProcess) bool {
			return len(p.Argv) == 0 || filepath.Base(p.Argv[0]) != appProgram || settings != "" && !slices.Contains(p.Argv, settings)
		})
		if len(foreground) != 1 {
			return 0
		}
		return foreground[0].PID
	}
	pid := only()
	before, err := core.Evidence(a.procs(), pid)
	if pid == 0 || err != nil || only() != pid {
		return runtime.ProcessEvidence{}
	}
	if after, err := core.Evidence(a.procs(), pid); err != nil || after != before {
		return runtime.ProcessEvidence{}
	}
	return before
}

// Stopped implements runtime.StartReporter. A start of that pane that is not done
// yet gets no secret either.
func (a *appUsage) Stopped(endpoint, pane string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, run := range a.runs {
		if run.start.Endpoint == endpoint && run.start.Pane == pane {
			a.retire(run)
		}
	}
}

// retire ends the reports of a run. The tool can take a while to end, and reads its
// settings until then. The caller holds a.mu.
func (a *appUsage) retire(run *appRun) {
	run.retired = true
	a.revoke(run.id)
	a.d.usage.uncounted.forget(run.id)
}

// tick looks at every process again. The scheduler calls it.
func (a *appUsage) tick(ctx context.Context) {
	a.mu.Lock()
	for _, run := range a.runs {
		a.look(run)
	}
	a.mu.Unlock()
	if now := time.Now(); now.Sub(a.swept) >= appSweepEvery {
		a.swept = now
		a.sweep(ctx, now)
	}
}

// look ends the reports of a run whose process is gone, and removes what was made
// for it. The caller holds a.mu.
func (a *appUsage) look(run *appRun) {
	if !run.begun {
		return // Whoever started it is not done.
	}
	if run.process.PID == 0 {
		if run.retired || time.Since(run.at) > appUnknownFor {
			a.d.usage.uncounted.forget(run.id)
			delete(a.runs, run.id) // A sweep removes the folder when nothing reads it.
		}
		return
	}
	if run.why == "" && !run.retired && !a.d.usage.reporting(run.id, run.url) {
		run.why = appChanged
		a.revoke(run.id)
		a.d.usage.uncounted.note(run.id, run.service, run.start.Name, run.why)
	}
	if alive, err := core.Alive(a.procs(), run.process); alive || err != nil {
		return
	}
	a.revoke(run.id)
	a.d.usage.uncounted.forget(run.id)
	_ = os.RemoveAll(a.folder(run.id))
	delete(a.runs, run.id)
}

func (a *appUsage) revoke(id string) {
	a.unlink(id)
	a.d.usage.end(id)
}

func (a *appUsage) unlink(id string) {
	_ = os.Remove(a.secret(id))
	_ = os.Remove(a.secret(id) + ".new")
}

var appFolder = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// unowned lists the folders of starts that nobody knows, such as those of a daemon
// before.
func (a *appUsage) unowned() (out []os.DirEntry) {
	if info, err := os.Lstat(a.root()); err != nil || !info.IsDir() {
		return nil
	}
	folders, _ := os.ReadDir(a.root())
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, folder := range folders {
		// A run is kept before its folder is made.
		if folder.IsDir() && appFolder.MatchString(folder.Name()) && a.runs[folder.Name()] == nil {
			out = append(out, folder)
		}
	}
	return out
}

// unlinkSecrets removes the secrets of a daemon before. The start of this one waits
// for it.
func (a *appUsage) unlinkSecrets() {
	for _, folder := range a.unowned() {
		a.unlink(folder.Name())
	}
}

// sweep follows a tool that still runs with settings that nobody knows, for the
// status, and removes the settings that no tool reads. No lock is held while the
// processes are listed.
func (a *appUsage) sweep(ctx context.Context, now time.Time) {
	folders := a.unowned()
	if len(folders) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, appList)
	defer cancel()
	running, err := a.procs().List(ctx)
	if err != nil {
		return // The next sweep does it.
	}
	for _, folder := range folders {
		id := folder.Name()
		reading := slices.DeleteFunc(slices.Clone(running), func(p core.Proc) bool { return !strings.Contains(strings.Join(p.Argv, " "), id) })
		if len(reading) == 0 {
			if info, err := folder.Info(); err == nil && now.Sub(info.ModTime()) >= appSweepEvery {
				_ = os.RemoveAll(a.folder(id))
			}
			continue
		}
		at := slices.IndexFunc(reading, func(p core.Proc) bool { return p.Name() == appProgram })
		if at < 0 {
			continue
		}
		process, err := core.Evidence(a.procs(), reading[at].PID)
		if err != nil {
			continue
		}
		run := &appRun{id: id, service: appServices[appProgram], why: appInherited, begun: true, process: process, at: now}
		a.keep(run)
		a.d.usage.uncounted.note(id, run.service, "", run.why)
	}
}

// close takes the secrets back at the end of the daemon.
func (a *appUsage) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	for id := range a.runs {
		a.revoke(id)
	}
}

// place is where a service reports from this machine, when it does.
func (u *usageReceiver) place(service string) (url string, reports bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.server == nil || !u.group.Reports(service) {
		return "", false
	}
	return u.url(), true
}

// begin begins the session of a start that has its secret and reports to url.
func (u *usageReceiver) begin(id, service, url, secret string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.server == nil || url != u.url() {
		return usage.ErrOff
	}
	if err := u.group.BeginWith(service, secret); err != nil {
		return err
	}
	u.keep(id, secret)
	return nil
}

// reporting says whether a start still has its session, and whether url is still
// where the receiver is. While the port is closed, it can open there again.
func (u *usageReceiver) reporting(id, url string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.group.Known(u.sessions[id]) && (u.server == nil || url == u.url())
}
