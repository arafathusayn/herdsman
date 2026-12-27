package daemon

import (
	"slices"
	"sync"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/subusage"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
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
	rules usageRules

	mu      sync.Mutex
	stopped bool
	person  usage.Person
	tracker *usage.Tracker // nil until somebody is signed in
	server  *receiver.Server
	port    int // that server listens on
	// problem says why the port is not open although it should be.
	problem string
}

// usageRules is the usage.Rules of the settings that were read last.
type usageRules struct {
	mu       sync.Mutex
	settings *configv1.Usage
}

func (r *usageRules) set(settings *configv1.Usage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settings = settings
}

func (r *usageRules) Reports(service string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settings.GetEnabled() && slices.Contains(r.settings.GetServices(), service)
}

func (r *usageRules) Company(service, account string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.settings.GetCompanyAccounts(), service+":"+account)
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
	u.rules.set(settings)
	if !settings.GetEnabled() {
		u.forget()
		return ""
	}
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
		u.person, u.tracker = person, usage.New(outbox.New(db), subusage.Tools, &u.rules, d.now)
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
		u.tracker.Forget()
		u.tracker = nil
	}
}

func (u *usageReceiver) stop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.stopped = true
	u.forget()
}
