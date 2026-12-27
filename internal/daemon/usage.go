package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// configuredUsage reads [usage]. A repository has no say in it.
func configuredUsage(userDir string, environ []string) func() (*configv1.Usage, error) {
	return func() (*configv1.Usage, error) {
		result, err := config.Load(config.Options{UserDir: userDir, Environ: environ})
		if err != nil {
			return nil, err
		}
		return result.Config.GetUsage(), nil
	}
}

// usageReceiver is the port that the agents' tools send their numbers to. It is
// open only while the owner reports usage and somebody is signed in.
type usageReceiver struct {
	rules atomic.Pointer[usage.Rules] // of the settings that were read last

	mu      sync.Mutex
	stopped bool
	person  usage.Person
	tracker *usage.Tracker // nil until somebody is signed in
	server  *receiver.Server
	port    int // that server listens on
	// sessions has the secrets of the executions that report.
	sessions map[string]string
	// containers are the launch programs that run a tool in a container.
	containers []string
	// problem says why the port is not open although it should be.
	problem string
}

// checkUsage opens or closes the port as the settings and the sign-in say. A
// port that somebody else has is tried again at the next check: a sandbox's
// network rule names it, so another one would not do.
func (d *Daemon) checkUsage() {
	if d.cfg.Usage == nil || d.cfg.Inspect {
		return
	}
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.stopped {
		return
	}
	problem := d.applyUsage(u)
	if problem != "" && problem != u.problem {
		d.logf("usage: %s", problem)
	}
	u.problem = problem
}

func (d *Daemon) applyUsage(u *usageReceiver) (problem string) {
	settings, err := d.cfg.Usage()
	if err != nil {
		// The sessions stay for when the settings can be read again.
		u.close()
		return "the settings cannot be read: " + err.Error()
	}
	if !settings.GetEnabled() {
		// Before the requests that are under way end, or they would be read under
		// settings that report nothing.
		u.rules.Store(&usage.Rules{})
		u.forget()
		return ""
	}
	u.containers = settings.GetSandboxPrograms()
	u.rules.Store(&usage.Rules{Services: settings.GetServices(), Accounts: settings.GetCompanyAccounts()})
	d.mu.Lock()
	db := d.acctDB
	d.mu.Unlock()
	if db == nil {
		return ""
	}
	signedIn, found, err := store.ReadUsagePerson(db)
	if err != nil {
		u.close()
		return "the sign-in cannot be read: " + err.Error()
	}
	if !found {
		u.forget()
		return ""
	}
	person := usage.Person{Issuer: signedIn.Issuer, Subject: signedIn.Subject}
	if u.tracker == nil || u.person != person {
		u.forget()
		u.person, u.tracker = person, usage.New(outbox.New(db), tools.All(), func() usage.Rules { return *u.rules.Load() }, d.now)
	}
	port := config.DefaultUsageReceiverPort
	if settings.ReceiverPort != nil {
		port = int(settings.GetReceiverPort())
	}
	if u.server != nil && u.port == port {
		return ""
	}
	u.close()
	server, err := receiver.Listen(port, u.tracker, d.logf)
	if err != nil {
		return "the receiver cannot open its port, so nothing is reported: " + err.Error()
	}
	u.server, u.port = server, port
	return ""
}

// close closes the port and keeps the sessions.
func (u *usageReceiver) close() {
	if u.server != nil {
		_ = u.server.Close()
		u.server = nil
	}
}

// forget closes the port and ends the sessions.
func (u *usageReceiver) forget() {
	u.close()
	if u.tracker != nil {
		u.tracker.Close()
		u.tracker = nil
	}
	clear(u.sessions)
}

// mayReportUsage says whether a launch could report, before it is registered.
func (d *Daemon) mayReportUsage(l core.Launch) bool {
	d.usage.mu.Lock()
	defer d.usage.mu.Unlock()
	return d.usage.mayReport(l)
}

func (u *usageReceiver) mayReport(l core.Launch) bool {
	return u.server != nil && slices.Contains(u.rules.Load().Services, l.Kind) && startsTool(l, u.containers)
}

// usageFile is where an execution's settings for its tool are. The tool can read
// them again at any time, so they stay as long as it runs.
func (d *Daemon) usageFile(execution string) string {
	return filepath.Join(d.daemonDir(), "usage-settings", execution+".json")
}

// ended says whether the tool of an execution runs no more, as far as is known.
func ended(e runtime.Execution) bool {
	return e.Desired == runtime.DesiredStopped || slices.Contains([]runtime.Process{runtime.ProcessFinished, runtime.ProcessLost, runtime.ProcessReplaced}, e.Observation.Process)
}

// over says whether the tool of an execution is certainly gone. One that is lost
// can still run, and read its settings.
func over(e runtime.Execution) bool {
	return e.Desired == runtime.DesiredStopped || e.Observation.Process == runtime.ProcessFinished
}

// sweepUsageFiles removes the settings of executions that ended while no daemon
// was there.
func (d *Daemon) sweepUsageFiles() {
	files, err := filepath.Glob(d.usageFile("*"))
	if err != nil || len(files) == 0 {
		return
	}
	all, err := storeRecords{d}.List(context.Background(), "", "")
	if err != nil {
		return // The next start does it.
	}
	keep := map[string]bool{}
	for _, e := range all {
		keep[d.usageFile(e.ID)] = !over(e)
	}
	for _, file := range files {
		if !keep[file] {
			_ = os.Remove(file)
		}
	}
}

// reportUsage begins a session for an execution that is about to start its tool.
// It returns nil when that one does not report.
func (d *Daemon) reportUsage(l core.Launch) (*launch.Reporting, func()) {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	nothing := func() {}
	if !u.mayReport(l) {
		return nil, nothing
	}
	file := d.usageFile(l.Execution)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		return nil, nothing
	}
	secret, err := u.tracker.Begin(l.Kind)
	if err != nil {
		if !errors.Is(err, usage.ErrOff) {
			d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		}
		return nil, nothing
	}
	if before, again := u.sessions[l.Execution]; again {
		u.tracker.End(before)
	}
	if u.sessions == nil {
		u.sessions = map[string]string{}
	}
	u.sessions[l.Execution] = secret
	return &launch.Reporting{Service: l.Kind, URL: fmt.Sprintf("http://%s:%d", receiver.Host, u.port), Secret: secret, File: file}, func() { u.end(l.Execution) }
}

// startsTool says whether a launch runs the tool itself. A program that runs it
// in a container would take the tool's options for its own, and 127.0.0.1 is
// another machine in there.
func startsTool(l core.Launch, containers []string) bool {
	program := l.Descriptor.Harness[0]
	name := filepath.Base(program)
	return name == l.Kind && !slices.Contains(containers, name) && !slices.Contains(containers, program)
}

// end forgets the session of an execution.
func (u *usageReceiver) end(execution string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if secret, ok := u.sessions[execution]; ok {
		delete(u.sessions, execution)
		if u.tracker != nil {
			u.tracker.End(secret)
		}
	}
}

func (u *usageReceiver) stop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopped = true
	u.forget()
}
