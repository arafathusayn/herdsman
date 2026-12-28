package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
// open only while the owner reports usage and somebody is signed in for an
// organisation.
type usageReceiver struct {
	group usage.Group

	mu      sync.Mutex
	stopped bool
	orgs    map[string]*orgReport // those that get reports now
	server  *receiver.Server
	port    int // that server listens on
	// sessions has the secrets of the executions that report.
	sessions map[string]string
	// containers are the launch programs that run a tool in a container.
	containers []string
	// problem says why the port is not open although it should be.
	problem string
}

// orgReport is what one organisation gets: from whom, what and where to.
type orgReport struct {
	person usage.Person
	now    atomic.Pointer[orgSettings] // the settings that were read last
}

type orgSettings struct {
	rules     usage.Rules
	endpoints []string
}

// settingsOf turns the settings of each organisation into its rules. The accounts
// of one are of no concern to the others.
func settingsOf(orgs map[string]*configv1.UsageOrg) map[string]*orgSettings {
	out := map[string]*orgSettings{}
	for name, org := range orgs {
		s := &orgSettings{rules: usage.Rules{Services: org.GetServices(), Accounts: org.GetCompanyAccounts()}, endpoints: org.GetEndpoints()}
		for other, o := range orgs {
			if other != name {
				s.rules.Others = append(s.rules.Others, o.GetCompanyAccounts()...)
			}
		}
		out[name] = s
	}
	return out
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
	orgs := map[string]*configv1.UsageOrg{}
	if settings.GetEnabled() {
		orgs = settings.GetOrgs()
	}
	now := settingsOf(orgs)
	for name, o := range u.orgs {
		// Before the requests that are under way end, or they would be read under
		// settings of before.
		if s := now[name]; s != nil {
			o.now.Store(s)
		} else {
			u.drop(name)
		}
	}
	u.containers = settings.GetSandboxPrograms()
	d.mu.Lock()
	db := d.acctDB
	d.mu.Unlock()
	if db == nil {
		return ""
	}
	for name, s := range now {
		held, found, err := store.ReadUsagePerson(db, name)
		if err != nil {
			u.close()
			return "the sign-in cannot be read: " + err.Error()
		}
		p, err := d.providerOf(orgs[name])
		// A sign-in that ended, or one for other settings, reports nothing new.
		if !found || err != nil || !recordOf(held).Holds(p.Client()) || len(s.endpoints) == 0 {
			u.drop(name)
			continue
		}
		person := usage.Person{Issuer: held.Issuer, Subject: held.Subject}
		if before := u.orgs[name]; before != nil && before.person == person {
			continue
		}
		o := &orgReport{person: person}
		o.now.Store(s)
		if u.orgs == nil {
			u.orgs = map[string]*orgReport{}
		}
		u.orgs[name] = o
		events := outbox.New(db, name, func() []string { return o.now.Load().endpoints })
		u.group.Put(name, usage.New(events, tools.All(), func() usage.Rules { return o.now.Load().rules }, d.now))
	}
	if len(u.orgs) == 0 {
		u.forget()
		return ""
	}
	port := config.DefaultUsageReceiverPort
	if settings.ReceiverPort != nil {
		port = int(settings.GetReceiverPort())
	}
	if u.server != nil && u.port == port {
		return ""
	}
	u.close()
	server, err := receiver.Listen(port, &u.group, d.logf)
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
	for name := range u.orgs {
		u.drop(name)
	}
	clear(u.sessions)
}

// drop ends the reports to one organisation. The others go on.
func (u *usageReceiver) drop(name string) {
	if o := u.orgs[name]; o != nil {
		o.now.Store(&orgSettings{})
		delete(u.orgs, name)
		u.group.Remove(name)
	}
}

// usageReporting says where a launch could report, before it is registered.
func (d *Daemon) usageReporting(l core.Launch) *launch.Reporting {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.mayReport(l) {
		return nil
	}
	// The tool of this execution does not run yet, so a file of an attempt before
	// is of no use.
	file := d.usageFile(l.Execution)
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), removeFile(file)); err != nil {
		d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		return nil
	}
	return &launch.Reporting{Service: l.Kind, URL: u.url(), File: file}
}

func (u *usageReceiver) url() string { return fmt.Sprintf("http://%s:%d", receiver.Host, u.port) }

func (u *usageReceiver) mayReport(l core.Launch) bool {
	return u.server != nil && u.group.Reports(l.Kind) && startsTool(l, u.containers)
}

// removeFile is content when there is none.
func removeFile(file string) error {
	if err := os.Remove(file); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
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

var usageFileName = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\.json$`)

// sweepUsageFiles removes the settings of executions that ended while no daemon
// was there.
func (d *Daemon) sweepUsageFiles() {
	dir := filepath.Dir(d.usageFile(""))
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return
	}
	files, err := os.ReadDir(dir)
	if err != nil {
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
		path := filepath.Join(dir, file.Name())
		if file.Type().IsRegular() && usageFileName.MatchString(file.Name()) && !keep[path] {
			_ = os.Remove(path)
		}
	}
}

// reportUsage begins a session for an execution that is about to start its tool,
// and returns its secret. The tool is ready to report to a place, which has to be
// where the receiver still is.
func (d *Daemon) reportUsage(l core.Launch, to launch.Reporting) (string, func()) {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	nothing := func() {}
	if !u.mayReport(l) || to.URL != u.url() {
		return "", nothing
	}
	secret, err := u.group.Begin(l.Kind)
	if err != nil {
		if !errors.Is(err, usage.ErrOff) {
			d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		}
		return "", nothing
	}
	if before, again := u.sessions[l.Execution]; again {
		u.group.End(before)
	}
	if u.sessions == nil {
		u.sessions = map[string]string{}
	}
	u.sessions[l.Execution] = secret
	return secret, func() { u.end(l.Execution) }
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
		u.group.End(secret)
	}
}

func (u *usageReceiver) stop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopped = true
	u.forget()
}
