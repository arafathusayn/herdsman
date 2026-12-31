package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// configuredUsage reads [usage]. A repository has no say in it. It gives nil when
// there is no settings file at all, which is not the same as a file without the
// section: only that one says that an organisation was removed. Its errors are logged and
// shown, so they quote nothing of a file.
func configuredUsage(userDir string, environ []string) func() (*configv1.Usage, error) {
	dir := cmp.Or(userDir, config.UserDir(environ))
	return func() (*configv1.Usage, error) {
		result, err := config.Load(config.Options{UserDir: userDir, Environ: environ})
		if err != nil {
			return nil, errors.New(config.SafeError(err))
		}
		if result.UserPath == "" {
			for _, name := range []string{"config.toml", "config.json", "config.yaml"} {
				path := filepath.Join(dir, name)
				if _, err := os.Lstat(path); dir != "" && err == nil {
					return nil, fmt.Errorf("%s is a link to a file that is not there", path)
				}
			}
			if result.ProjectPath == "" {
				return nil, nil
			}
		}
		return cmp.Or(result.Config.GetUsage(), &configv1.Usage{}), nil
	}
}

// usageReceiver is the port that the agents' tools send their numbers to, and the
// senders that bring the reports out. Both are there only while the owner reports
// usage and somebody is signed in for an organisation.
type usageReceiver struct {
	group   usage.Group
	gate    gate    // for all that changes a queue or a session
	opening opening // of the port, which server is too

	// The locks of reporting are taken in this order: an account's own, or mu here;
	// then auth.mu; then those of the senders. An account never asks for mu. Whoever
	// has the operation engine or the database takes none of them, and auth.mu is
	// not held while either is asked for.
	mu   sync.Mutex
	orgs map[string]usage.Person // those with a tracker, and whose it is; it can be paused
	// changes are what the queues of the organisations have to fit before anything is sent.
	changes outbox.Changes
	// passed is what fits all the rules that the trackers did not get, because the sign-in
	// could not be read while they counted.
	passed map[string]usage.Rules
	lost   map[string]time.Time // the losses that the log has already
	// held are those with sessions of the last daemon, until their sign-in is checked.
	held   map[string]bool
	answer *time.Timer // ends the wait for their checks
	// stale says why the next start would take the sessions of the last daemon again, or would not
	// notice a loss of this one. Then this one reports nothing and leaves nothing. run is the name
	// of this daemon. unused says that it counted nothing yet, and that its snapshot says so.
	stale  error
	run    string
	unused bool
	// applied are the settings that all of this fits, or nil. read is the number of
	// the read that they came from.
	applied  *configv1.Usage
	read     int64
	senders  *send.Senders
	sending  map[send.Name]usage.Person // the addresses that get reports now, and from whom
	server   *receiver.Server
	port     int                // that server listens on
	sessions map[string]counted // by the execution, or by the start in the app
	// containers are the launch programs that run a tool in a container.
	containers []string
	// problem says why the port is not open although it should be, and taken whether
	// another program has it.
	problem string
	taken   bool

	uncounted uncounted // It has a lock of its own, which is taken last.
}

// counted is a session that reports, or that will when its tool is started.
type counted struct {
	key            usage.SessionKey
	service, agent string
	begun          bool
	url            string   // where its tool sends to
	asks           []string // the organisations where one of the last daemon is not taken up yet
	over           bool     // its tool has ended, and those organisations do not know it yet
	// secret is only there for a launch on core that is not registered yet, because
	// its tool gets it with the registration.
	secret string
}

// rulesOf turns the settings into the rules of each organisation. The accounts of
// one are of no concern to the others.
func rulesOf(orgs map[string]*configv1.UsageOrg) map[string]usage.Rules {
	out := map[string]usage.Rules{}
	names := slices.Sorted(maps.Keys(orgs)) // The same settings give equal rules.
	for _, name := range names {
		org := orgs[name]
		rules := usage.Rules{Endpoints: org.GetEndpoints(), Services: org.GetServices(), Accounts: org.GetCompanyAccounts()}
		for _, other := range names {
			if other != name {
				rules.Others = append(rules.Others, orgs[other].GetCompanyAccounts()...)
			}
		}
		out[name] = rules
	}
	return out
}

// checkUsage opens or closes the port as the settings and the sign-in say. A
// port that somebody else has is tried again at the next check: the
// sessions that run send to it, so another one would not do.
func (d *Daemon) checkUsage() {
	if d.cfg.Usage == nil || d.cfg.Inspect {
		return
	}
	d.followUsage(d.readUsage())
}

// followUsage is checkUsage with settings that were read. The read is not done under
// usage.mu, so that a file that hangs holds up no launch. One that is older than the
// last does not count. The settings that are applied are looked at again then,
// because the caller can know of a change of the sign-ins. It returns the settings
// that are in effect then.
func (d *Daemon) followUsage(read usageRead) usageRead {
	u := &d.usage
	if !u.gate.enter() {
		read.err = errStopping
		return read
	}
	defer u.gate.leave()
	u.mu.Lock()
	defer u.mu.Unlock()
	switch older := read.number < u.read; {
	case u.applied != nil && (older || read.number == u.read && read.err != nil):
		read.settings, read.err = u.applied, nil
	case older:
		read.err = errors.New("they changed meanwhile; try again")
		return read
	default:
		u.read = read.number
	}
	problem := d.applyUsage(u, read.settings, read.err)
	if problem != "" && problem != u.problem {
		d.logf("usage: %s", problem)
	}
	u.problem = problem
	return read
}

func (d *Daemon) applyUsage(u *usageReceiver, settings *configv1.Usage, err error) (problem string) {
	u.applied, u.sending, u.taken = nil, nil, false
	var db store.Conn
	defer func() {
		if d.cfg.HoldUsage {
			u.sending = nil
		}
		u.senders.Keep(u.sending, d.reportPorts(db))
	}()
	if err != nil {
		// The sessions stay for when the settings can be read again.
		u.close()
		return "the settings cannot be read: " + err.Error()
	}
	orgs := settings.GetOrgs()
	now := rulesOf(orgs) // They narrow what waits also while reporting is off.
	var names []string
	if settings != nil {
		names = slices.AppendSeq([]string{}, maps.Keys(orgs))
	}
	u.changes.Add(now, names) // They count from here on, also when a step after this fails.
	for name := range u.orgs {
		// Before the requests that are under way end, or they would be read under
		// settings of before.
		if _, there := now[name]; !there && settings != nil {
			u.drop(name)
		} else if !settings.GetEnabled() {
			delete(u.held, name)
			d.pauseUsage(u, name)
		}
	}
	u.containers = settings.GetSandboxPrograms()
	if db = d.usageDB(); db == nil {
		return ""
	}
	if u.stale != nil {
		u.close()
		return u.stale.Error()
	}
	people := map[string]usage.Person{} // those that get reports now
	for name, rules := range now {
		if !d.signInChecked(name) {
			continue // checkUsage runs again after the comparison.
		}
		delete(u.held, name)
		held, found, err := store.ReadUsagePerson(db, name)
		if err != nil {
			u.close()
			u.pass(now)
			return "the sign-in cannot be read: " + err.Error()
		}
		who := usage.Person{Issuer: held.Issuer, Subject: held.Subject}
		if before, there := u.orgs[name]; there && who != before {
			u.drop(name) // It is nobody after a sign-out.
		}
		// A sign-in that ended, or one for other settings, reports nothing new.
		if p, err := d.providerOf(orgs[name]); settings.GetEnabled() && found && err == nil && recordOf(held).Holds(p.Client()) && len(rules.Endpoints) > 0 {
			people[name] = who
		}
	}
	for name := range u.orgs {
		if _, there := people[name]; !there && !u.held[name] {
			d.pauseUsage(u, name)
		}
	}
	// Only those whose sign-in holds for the new rules still count.
	_ = u.group.Use(u.passed) // What it cannot store, it owes, and the next call says so.
	u.passed = nil
	if err := u.group.Use(now); err != nil {
		u.close()
		return "the settings cannot be followed yet: " + err.Error()
	}
	// Nothing is queued under the rules of before any more.
	changed, err := u.changes.Follow(db)
	for _, name := range changed {
		u.senders.Interrupt(name) // What it sends was read before that.
	}
	if err != nil {
		u.close()
		return "the reports that wait cannot be checked: " + err.Error()
	}
	if len(people) > 0 {
		if err := d.useRun(); err != nil {
			u.close()
			return "nothing can be counted, because a loss could not be noticed: " + err.Error()
		}
	}
	for name, who := range people {
		if u.group.Open(name) {
			continue
		}
		if u.orgs == nil {
			u.orgs = map[string]usage.Person{}
		}
		u.orgs[name] = who
		u.group.Put(name, d.newTracker(db, name, usage.InRAM(), now[name]))
	}
	u.applied = proto.CloneOf(settings)
	u.sending = map[send.Name]usage.Person{}
	for name, who := range people {
		for _, endpoint := range now[name].Endpoints {
			u.sending[send.Name{Org: name, Endpoint: endpoint}] = who
		}
	}
	if len(people)+len(u.held) == 0 {
		u.close()
		clear(u.sessions)
		return ""
	}
	port := config.DefaultUsageReceiverPort
	if settings.ReceiverPort != nil {
		port = int(settings.GetReceiverPort())
	}
	if u.server != nil && u.port == port {
		d.resumeUsage(u, db, people)
		return ""
	}
	u.close()
	server, err := u.opening.open(func() (*receiver.Server, error) {
		return receiver.Listen(port, gatedSink{&u.group, &u.gate}, d.logf)
	})
	if err != nil {
		u.taken = errors.Is(err, syscall.EADDRINUSE)
		return "the receiver cannot open its port, so nothing is reported: " + err.Error()
	}
	u.server, u.port = server, port
	d.resumeUsage(u, db, people)
	return ""
}

// close closes the port and keeps the sessions.
func (u *usageReceiver) close() {
	if u.server != nil {
		_ = u.server.Close()
		u.server = nil
	}
}

// pass narrows what the trackers have to follow later.
func (u *usageReceiver) pass(now map[string]usage.Rules) {
	if u.passed == nil {
		u.passed = map[string]usage.Rules{}
	}
	for name, rules := range now {
		if before, there := u.passed[name]; there {
			rules = usage.Meet(before, rules)
		}
		u.passed[name] = rules
	}
}

// pauseUsage ends the sessions of an organisation that gets no reports for now, and keeps
// what waits.
func (d *Daemon) pauseUsage(u *usageReceiver, name string) {
	if running := u.group.Pause(name); running > 0 {
		d.logf("usage: reporting for %s stopped with %d sessions running; what they use from now on is not counted", name, running)
	}
	u.senders.Interrupt(name)
}

// retryUsage tries again what waits. While the settings are not known, nobody can tell what
// may go out.
func (d *Daemon) retryUsage() {
	u := &d.usage
	if !u.gate.enter() {
		return
	}
	defer u.gate.leave()
	u.mu.Lock()
	known := u.applied != nil
	u.mu.Unlock()
	if !known {
		return
	}
	if err := u.group.Flush(); err != nil {
		d.logf("usage: reports still wait: %v", err)
	}
	lost := u.group.Lost()
	u.mu.Lock()
	before := u.lost
	u.lost = lost
	u.mu.Unlock()
	for org, since := range lost {
		if !since.Equal(before[org]) {
			d.logf("usage: some counts for %s are missing since %s", org, since.Format(time.RFC3339))
		}
	}
}

// drop ends the reports to one organisation, and the requests that are under way, and
// deletes what waits. The others go on.
func (u *usageReceiver) drop(name string) {
	delete(u.orgs, name)
	delete(u.held, name)
	_ = u.group.Purge(name) // Its memory ends with it.
	u.group.Remove(name)
	u.senders.Interrupt(name) // Not before: it reads the queue again, which still has everything.
}

// usageReporting says where a launch could report, before it is registered.
func (d *Daemon) usageReporting(l core.Launch) *launch.Reporting {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.mayReport(l) {
		if u.server != nil && u.group.Reports(l.Kind) {
			why := "another program starts it, which would take the options for its own"
			if inContainer(l, u.containers) {
				why = containerReason
			}
			u.uncounted.note(l.Execution, l.Kind, l.AgentName, why)
		}
		return nil
	}
	// The tool of this execution does not run yet, so a file of an attempt before
	// is of no use.
	file := d.usageFile(l.Execution)
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), removeFile(file)); err != nil {
		d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		u.uncounted.note(l.Execution, l.Kind, l.AgentName, "the place for its settings cannot be written")
		return nil
	}
	secret, err := u.reserveIn(l.Execution, l.Kind, l.AgentName)
	if err != nil {
		if !errors.Is(err, usage.ErrOff) {
			d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		}
		return nil
	}
	one := u.sessions[l.Execution]
	one.secret = secret
	u.sessions[l.Execution] = one
	return &launch.Reporting{Service: l.Kind, URL: u.url(), File: file}
}

func (u *usageReceiver) url() string { return fmt.Sprintf("http://%s:%d", receiver.Host, u.port) }

func (u *usageReceiver) mayReport(l core.Launch) bool {
	return u.server != nil && u.group.Reports(l.Kind) && startsTool(l, u.containers)
}

// notReported hears from a launch why its tool does not report.
func (d *Daemon) notReported(l core.Launch, why string) {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if why != core.Restricted {
		why = attach.Reason(why)
	}
	if u.server != nil && u.group.Reports(l.Kind) {
		u.uncounted.note(l.Execution, l.Kind, l.AgentName, why)
	}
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

// reportUsage begins the session of an execution that is about to start its tool,
// and returns its secret. The tool is ready to report to a place, which has to be
// where the receiver still is.
func (d *Daemon) reportUsage(l core.Launch, to launch.Reporting) (string, func()) {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	secret := u.sessions[l.Execution].secret
	err := usage.ErrOff
	if u.mayReport(l) {
		err = u.confirmIn(l.Execution, to.URL, d.now()) // Its tool starts now.
	}
	if err == nil {
		return secret, func() { u.end(l.Execution) }
	}
	why := appChanged
	if !errors.Is(err, usage.ErrOff) {
		d.logf("usage: %s starts without reporting: %v", l.AgentName, err)
		why = appNoSession
	}
	u.uncounted.note(l.Execution, l.Kind, l.AgentName, why)
	return "", func() {}
}

// reserve makes the session of a tool that is about to start, for whoever is signed
// in now. It ends the one that the start had. Nothing of it counts before confirm. The
// secret is the caller's: nobody can ask for it later.
// Whoever calls it also sees to it that settle is called when the start is over, in
// whatever way.
func (u *usageReceiver) reserve(id, service, agent string) (secret string, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reserveIn(id, service, agent)
}

// reserveIn is reserve for a caller that holds u.mu.
func (u *usageReceiver) reserveIn(id, service, agent string) (secret string, err error) {
	if !u.gate.enter() {
		return "", usage.ErrOff
	}
	defer u.gate.leave()
	u.endIn(id)
	if secret, err = u.group.Reserve(service); err != nil {
		return "", err
	}
	if u.sessions == nil {
		u.sessions = map[string]counted{}
	}
	u.sessions[id] = counted{key: usage.KeyOf(secret), service: service, agent: agent}
	return secret, nil
}

// settle ends the session of a start that is over, unless confirm let it count.
func (u *usageReceiver) settle(id string) (counts bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.sessions[id].begun {
		u.endIn(id)
	}
	return u.sessions[id].begun
}

// confirm lets the session of a tool count that started at a moment and reports to
// url.
func (u *usageReceiver) confirm(id, url string, at time.Time) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.confirmIn(id, url, at)
}

// confirmIn is confirm for a caller that holds u.mu.
func (u *usageReceiver) confirmIn(id, url string, at time.Time) error {
	one, there := u.sessions[id]
	if !there || u.server == nil || url != u.url() || !u.gate.enter() {
		return usage.ErrOff
	}
	defer u.gate.leave()
	if err := u.group.Confirm(one.key, at); err != nil {
		return err
	}
	one.begun, one.secret, one.url = true, "", url
	u.sessions[id] = one
	return nil
}

// inContainer says whether a launch's program runs the tool in a container. It would
// take the tool's options for its own, and 127.0.0.1 is another machine in there.
func inContainer(l core.Launch, containers []string) bool {
	program := l.Descriptor.Harness[0]
	return slices.Contains(containers, filepath.Base(program)) || slices.Contains(containers, program)
}

// startsTool says whether a launch runs the tool itself, on this machine.
func startsTool(l core.Launch, containers []string) bool {
	return filepath.Base(l.Descriptor.Harness[0]) == l.Kind && !inContainer(l, containers)
}

// end forgets the session of an execution.
func (u *usageReceiver) end(execution string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.endIn(execution)
}

// endIn is end for a caller that holds u.mu.
func (u *usageReceiver) endIn(execution string) {
	one, there := u.sessions[execution]
	if !there {
		return
	}
	u.group.End(one.key)
	if one.over = true; len(one.asks) > 0 {
		u.sessions[execution] = one
	} else {
		delete(u.sessions, execution)
	}
}
