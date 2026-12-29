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
	// appStop is how long the end of the daemon waits for what goes on in the
	// background. Only a file system that hangs takes that long.
	appStop = 2 * time.Second
	// appPreparations is how many preparations can hang at one time. A start beyond
	// them is as it was.
	appPreparations = 4
)

// What the status says of a start. There is no other text, and no path in one.
const (
	appLate      = "its settings for reporting were not ready in time"
	appTaken     = "its pane was closed or taken while its settings were made"
	appNoProcess = "its process in the pane cannot be told for certain"
	appNoSession = "its reports could not begin"
	appChanged   = "the usage settings or the sign-in changed while it started or ran; it is counted after a new start"
	appInherited = "in the herdr app: it started before the daemon did, or its start was not confirmed; it is counted after a new start"
)

// appServices are the kinds of the herdr app that can report from there, by the name
// of their service, and appProgram the name of their process.
var appServices = map[string]string{"agy": "antigravity", "antigravity": "antigravity"}

const appProgram = "agy"

// appUsage is the usage of the agents that herdsman starts in the herdr app. It
// implements runtime.StartReporter.
type appUsage struct {
	d *Daemon
	// find reads the tool's own settings, which can be on a file system that hangs.
	find      func(service, cwd string, env []string) (attach.Found, error)
	preparing chan struct{} // has one of each preparation that is under way
	next      atomic.Uint64 // counts the starts
	swept     time.Time     // only the scheduler has it

	// ctx ends with the daemon. gate guards the end of it against the begin of more
	// work, and nobody waits while they hold it.
	ctx    context.Context
	cancel context.CancelFunc
	gate   sync.Mutex
	work   sync.WaitGroup

	mu   sync.Mutex
	runs map[string]*appRun // by their id
	over bool               // the daemon stopped, and all files are left alone
}

func (a *appUsage) init(d *Daemon) {
	a.d, a.find, a.preparing = d, toolfiles.System().Find, make(chan struct{}, appPreparations)
	a.ctx, a.cancel = context.WithCancel(context.Background())
}

// appRun is one start of a tool in the app. Its fields that change are guarded by
// the mu of appUsage.
type appRun struct {
	id, service, url string
	start            runtime.AgentStart
	args             []string  // what the tool starts with
	number           uint64    // a later start has a higher one
	asked            time.Time // when the app was asked for it
	why              string    // why it does not report; empty while it may

	begun   bool                    // the look for its process is done
	process runtime.ProcessEvidence // of that look; without a PID it is not known
	at      time.Time               // when that look was done
	retired bool                    // its pane was closed or taken, so it reports no more
}

// enter lets some work begin, and says no after the end of the daemon. Whoever
// entered calls a.work.Done.
func (a *appUsage) enter() bool {
	a.gate.Lock()
	defer a.gate.Unlock()
	if a.ctx.Err() != nil {
		return false
	}
	a.work.Add(1)
	return true
}

func (a *appUsage) background(f func()) {
	if a.enter() {
		go func() {
			defer a.work.Done()
			f()
		}()
	}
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

// Prepare implements runtime.StartReporter. Each start has a number, also one that
// reports nothing, because it takes the pane of the one before.
func (a *appUsage) Prepare(ctx context.Context, s runtime.AgentStart) ([]string, func(context.Context, error)) {
	run, reports := &appRun{id: runtime.NewExecutionID(), service: appServices[s.Kind], start: s, args: s.Args, number: a.next.Add(1)}, false
	if run.service != "" {
		run, reports = a.prepare(ctx, *run)
	}
	run.asked = a.d.now()
	return run.args, func(_ context.Context, err error) {
		a.background(func() { a.confirm(run, reports, err) })
	}
}

// prepare makes a start ready to report, in the time that it has. reports is false
// when nobody asks for reports.
func (a *appUsage) prepare(ctx context.Context, run appRun) (ready *appRun, reports bool) {
	// What still comes of a late one is thrown away, so this one has another id.
	late := run
	late.id, late.why = runtime.NewExecutionID(), appLate
	select {
	case a.preparing <- struct{}{}:
	default:
		return &late, true
	}
	ctx, cancel := context.WithTimeout(ctx, appPrepare)
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()
	// A lock or a file on a network folder can hang.
	type answer struct {
		run     *appRun
		reports bool
	}
	made := make(chan answer) // It has no room, so nobody can miss a late answer.
	a.background(func() {
		defer func() { <-a.preparing }()
		reports := a.make(ctx, &run)
		// Either the start has the run now, or it ends here.
		select {
		case made <- answer{&run, reports}:
		case <-ctx.Done():
			a.discard(&run)
		}
	})
	select {
	case got := <-made:
		return got.run, got.reports
	case <-ctx.Done():
		return &late, true
	}
}

// make writes the settings of a start and its secret into a folder of its own, and
// changes its arguments. Nothing that the secret comes with counts before confirm.
func (a *appUsage) make(ctx context.Context, run *appRun) (reports bool) {
	if run.url, run.why, reports = a.d.usage.place(run.service, appProgram); !reports || run.why != "" {
		return reports
	}
	a.mu.Lock()
	a.keep(run) // From here on whatever closes or takes the pane retires it.
	a.mu.Unlock()
	args, err := a.write(ctx, run)
	if err == nil {
		run.args = args
		return true
	}
	a.discard(run)
	switch run.retired = false; {
	case errors.Is(err, errTaken):
		run.why = appTaken
	case errors.Is(err, usage.ErrOff):
		run.why = appChanged
	default:
		run.why = attach.Reason(err.Error())
	}
	return true
}

func (a *appUsage) write(ctx context.Context, run *appRun) ([]string, error) {
	found, err := a.find(run.service, run.start.Cwd, []string{"HOME=" + a.d.cfg.Home})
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
	if err = cmp.Or(err, ctx.Err()); err != nil {
		return nil, err // A late one makes nothing.
	}
	if err := errors.Join(os.MkdirAll(a.root(), 0o700), os.Mkdir(a.folder(run.id), 0o700)); err != nil {
		return nil, err
	}
	if err := toolfiles.Write(to.File, start.Settings); err != nil {
		return nil, err
	}
	return start.Args, a.publish(ctx, run)
}

var errTaken = errors.New("the pane was closed or taken")

// publish makes the session of a start and its secret file in one step: whoever ends
// a run comes before it, and nothing is made, or after it, and ends both.
func (a *appUsage) publish(ctx context.Context, run *appRun) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case run.retired:
		return errTaken
	}
	secret, err := a.d.usage.reserve(run.id, run.service, run.start.Name)
	if err != nil {
		return err
	}
	return toolfiles.Write(a.secret(run.id), []byte(secret+"\n"))
}

// keep remembers a start. The caller holds a.mu.
func (a *appUsage) keep(run *appRun) {
	if a.runs == nil {
		a.runs = map[string]*appRun{}
	}
	a.runs[run.id] = run
}

// drop ends a run and forgets it. No run is forgotten in another way. The caller
// holds a.mu.
func (a *appUsage) drop(run *appRun) {
	a.revoke(run.id)
	a.d.usage.uncounted.forget(run.id)
	delete(a.runs, run.id)
}

// discard removes everything of a start whose tool does not have its settings.
func (a *appUsage) discard(run *appRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runs[run.id] != nil && !a.over {
		a.drop(run)
		_ = os.RemoveAll(a.folder(run.id))
	}
}

// settle ends the session of a start that is over, with its secret, unless it counts.
// Then the status can say why.
func (a *appUsage) settle(run *appRun) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.d.usage.settle(run.id) && !a.over {
		_ = os.Remove(a.secret(run.id))
	}
	if a.runs[run.id] == run && run.why != "" && !run.retired {
		a.d.usage.uncounted.note(run.id, run.service, run.start.Name, run.why)
	}
}

// confirm follows up a start that the app has answered. Nobody waits for this.
func (a *appUsage) confirm(run *appRun, reports bool, failed error) {
	a.tie(run, reports, failed)
	if reports {
		a.settle(run) // whatever came
	}
}

// tie looks for the process of a start, and only then lets its session count.
func (a *appUsage) tie(run *appRun, reports bool, failed error) {
	a.mu.Lock()
	if failed != nil {
		// The tool can still come. Its settings stay until a sweep finds it gone.
		a.drop(run)
		a.mu.Unlock()
		return
	}
	for _, other := range a.runs {
		if other.number < run.number && other.start.Endpoint == run.start.Endpoint && other.start.Pane == run.start.Pane {
			a.retire(other)
		}
	}
	settings := ""
	if reports {
		if a.keep(run); run.why == "" {
			settings = a.settings(run.id)
		}
	}
	a.mu.Unlock()
	if !reports {
		return
	}

	ctx, cancel := context.WithTimeout(a.ctx, appConfirm)
	defer cancel()
	process := a.processOf(ctx, run.start, settings)

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx.Err() != nil {
		return
	}
	run.begun, run.process, run.at = true, process, time.Now()
	if run.why == "" && !run.retired {
		if process.PID == 0 || ctx.Err() != nil {
			run.why = appNoProcess
		} else if err := a.d.usage.confirm(run.id, run.url, run.asked); errors.Is(err, usage.ErrOff) {
			run.why = appChanged
		} else if err != nil {
			run.why = appNoSession
		}
	}
	a.look(run)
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
	if !a.enter() {
		return
	}
	defer a.work.Done()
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
func (a *appUsage) tick() {
	if !a.enter() {
		return
	}
	defer a.work.Done()
	a.mu.Lock()
	for _, run := range a.runs {
		a.look(run)
	}
	a.mu.Unlock()
	if now := time.Now(); now.Sub(a.swept) >= appSweepEvery {
		a.swept = now
		a.sweep(now)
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
			a.drop(run) // A sweep removes the folder when nothing reads it.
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
	a.drop(run)
	_ = os.RemoveAll(a.folder(run.id))
}

func (a *appUsage) revoke(id string) {
	_ = os.Remove(a.secret(id))
	a.d.usage.end(id)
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
		_ = os.Remove(a.secret(folder.Name()))
	}
}

// sweep follows a tool that still runs with settings that nobody knows, for the
// status, and removes the settings that no tool reads. No lock is held while the
// processes are listed.
func (a *appUsage) sweep(now time.Time) {
	folders := a.unowned()
	if len(folders) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, appList)
	defer cancel()
	running, err := a.procs().List(ctx)
	if err != nil || ctx.Err() != nil {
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
		a.mu.Lock()
		a.keep(run)
		a.mu.Unlock()
		a.d.usage.uncounted.note(id, run.service, "", run.why)
	}
}

// close ends what goes on in the background and takes the secrets back. After it
// nothing asks herdr or changes a file. It waits for that, but not forever for a
// file system that hangs: whatever waits for one stops when it comes back.
func (a *appUsage) close() {
	a.gate.Lock()
	a.cancel()
	a.gate.Unlock()
	done := make(chan struct{})
	go func() { a.work.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(appStop):
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.runs {
		a.revoke(id)
	}
	a.over = true
}

// place is where a service reports from this machine, when it does, or why the
// program cannot.
func (u *usageReceiver) place(service, program string) (url, why string, reports bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.server == nil || !u.group.Reports(service) {
		return "", "", false
	}
	// The shell of the pane finds the program, so one of its name can be meant.
	if slices.ContainsFunc(u.containers, func(c string) bool { return filepath.Base(c) == program }) {
		return "", containerReason, true
	}
	return u.url(), "", true
}

// reporting says whether a start still has its session, and whether url is still
// where the receiver is. While the port is closed, it can open there again.
func (u *usageReceiver) reporting(id, url string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.group.Known(u.sessions[id].secret) && (u.server == nil || url == u.url())
}
