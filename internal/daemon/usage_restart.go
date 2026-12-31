package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/localfile"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
)

// usageAnswer is how long the messages of a session that goes on wait for the sign-ins of all
// its organisations. A variable for the tests.
var usageAnswer = 30 * time.Second

// usageSnapshot is where a daemon that stops leaves its usage sessions to the next one.
func (d *Daemon) usageSnapshot() string { return filepath.Join(d.runDir(), "usage.db") }

// usageDB is the account database, or nil when it is closed already.
func (d *Daemon) usageDB() store.Conn {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.acctDB
}

// readInfo reads daemon.json as the last daemon left it. Nothing is in it when it cannot be
// read.
func (d *Daemon) readInfo() (info DaemonInfo) {
	if b, err := readSmall(filepath.Join(d.daemonDir(), "daemon.json"), 4096); err == nil {
		_ = json.Unmarshal(b, &info)
	}
	return info
}

// writeInfo changes daemon.json. After an error nobody knows which of the two is on the disk.
func (d *Daemon) writeInfo(change func(*DaemonInfo)) error {
	info := d.info
	change(&info)
	b, err := encode(info)
	if err != nil {
		return err
	}
	if err := writeDurable(filepath.Join(d.daemonDir(), "daemon.json"), append(b, '\n'), 0o600); err != nil {
		return err
	}
	d.info = info
	return nil
}

// lastContact is when a daemon last said that it runs.
func (d *Daemon) lastContact() time.Time {
	st, err := os.Lstat(filepath.Join(d.daemonDir(), "heartbeat"))
	if err != nil {
		return d.now()
	}
	return st.ModTime()
}

// newTracker makes the tracker of an organisation. The caller holds u.mu.
func (d *Daemon) newTracker(db store.Conn, org string, memory usage.Memory, rules usage.Rules) *usage.Tracker {
	t := usage.New(d.usage.changes.Outbox(db, org), memory, tools.All(), rules, d.now)
	t.Elapsed = func() (string, time.Duration, error) {
		elapsed, err := sys.Elapsed()
		if err != nil {
			return "", 0, err
		}
		boot, err := sys.BootName()
		return boot, elapsed, err
	}
	return t
}

// takeUsage takes over what the last daemon left when it stopped. That counts only once, and
// only while daemon.json has the run that wrote it: one that was written by a daemon before
// the last would count again what was reported since. So it is gone from the disk before any of
// it is used. A daemon that stops already leaves it as it is.
func (d *Daemon) takeUsage() {
	u := &d.usage
	if d.cfg.Usage == nil || !u.gate.enter() {
		return
	}
	defer u.gate.leave()
	u.mu.Lock()
	defer u.mu.Unlock()
	left, err := localfile.Read(localfile.Aside(d.usageSnapshot()), d.cfg.Version)
	d.crash("usage.read")
	before, none := d.info, errors.Is(err, os.ErrNotExist)
	if none && before.UsageRun == "" {
		return // Nobody reported anything.
	}
	why := err
	if err == nil && (before.UsageRun == "" || left.Run != before.UsageRun) {
		why = errors.New("another daemon ran after the one that wrote it")
	}
	if why != nil {
		left = localfile.Snapshot{}
	}
	db := d.usageDB()
	whole := keepPeople(db, left.Orgs) && why == nil
	gone := localfile.Remove(d.usageSnapshot())
	d.crash("usage.removed")
	run := ""
	if len(left.Orgs) > 0 {
		run = runtime.NewExecutionID()
	}
	since := before.UsageLostSince
	if !whole && since == 0 {
		since = d.lastContact().Unix()
	}
	written := d.writeInfo(func(i *DaemonInfo) { i.UsageRun, i.UsageLostSince = run, since })
	d.crash("usage.void")
	if u.run = run; written != nil {
		u.run, u.nameless, d.info.UsageLostSince = "", true, since
		d.logf("usage: the sessions of this daemon will not go on after it, because it cannot write its name: %v", written)
	}
	if gone != nil && written != nil {
		u.stale = fmt.Errorf("the sessions of the last daemon cannot be put away: %w", gone)
		d.info.UsageLostSince = cmp.Or(since, d.lastContact().Unix())
		return
	}
	if gone != nil {
		d.logf("usage: the sessions of the last daemon do not count any more, but their file is still there: %v", gone)
	}
	if !whole {
		if none {
			why = errors.New("it did not end properly")
		}
		d.logf("usage: counts may be missing since the last contact with the daemon before, %s: %v", time.Unix(since, 0).UTC().Format(time.RFC3339), why)
	}
	if len(left.Orgs) > 0 {
		d.putUsage(db, left)
	}
}

// keepPeople deletes the organisations whose sign-in is another one by now, and says whether
// all of them stay.
func keepPeople(db store.Conn, orgs map[string]localfile.Org) (all bool) {
	before := len(orgs)
	maps.DeleteFunc(orgs, func(name string, org localfile.Org) bool {
		held, found, err := store.ReadUsagePerson(db, name)
		return err != nil || !found || held.SignIn != org.SignIn
	})
	return len(orgs) == before
}

// putUsage makes the trackers for what the last daemon left. They follow the settings and hand
// out nothing until the sign-in is compared with the keychain. The caller holds u.mu.
func (d *Daemon) putUsage(db store.Conn, left localfile.Snapshot) {
	u := &d.usage
	u.orgs, u.held, u.sessions = map[string]usage.Person{}, map[string]bool{}, map[string]counted{}
	for name, org := range left.Orgs {
		held, _, err := store.ReadUsagePerson(db, name)
		if err != nil {
			continue
		}
		t := d.newTracker(db, name, usage.Left(org.Part), usage.Rules{})
		t.Hold()
		u.group.Put(name, t)
		u.held[name] = true
		u.orgs[name] = usage.Person{Issuer: held.Issuer, Subject: held.Subject}
	}
	links := map[usage.SessionKey]usage.Link{}
	for _, l := range left.Links {
		links[l.Tool] = l.Members
		u.sessions[l.Execution] = counted{key: l.Tool, service: l.Service, url: l.Address, begun: true, over: l.Over, asks: slices.Collect(maps.Keys(l.Members))}
	}
	u.group.Take(links)
	for _, l := range left.Links {
		if l.Over {
			u.group.End(l.Tool) // What was said about it once holds, also when its tool could go on now.
		}
	}
	names := slices.Collect(maps.Keys(u.orgs))
	u.answer = time.AfterFunc(usageAnswer, func() { u.group.Proceed(names...) })
}

// resumeUsage takes the sessions of the last daemon up for the organisations that get reports.
// It decides for all organisations of a session at once, before any of them takes it up: one
// whose tool runs no more, or sends to another address, is over for all of them. It is taken up
// all the same, so that its days say that something is missing. The caller holds u.mu.
func (d *Daemon) resumeUsage(u *usageReceiver, db store.Conn, people map[string]usage.Person) {
	for execution, one := range u.sessions {
		if len(one.asks) == 0 {
			continue
		}
		if !one.over {
			e, goes, err := d.goesOn(db, execution, one)
			if err != nil {
				d.logf("usage: the session of %s waits: %v", execution, err)
				continue // The next check asks again.
			}
			one.agent = e.Agent
			if !goes {
				one.over = true
				u.group.End(one.key)
			}
		}
		one.asks = slices.DeleteFunc(slices.Clone(one.asks), func(org string) bool {
			if _, there := people[org]; !there {
				return !u.held[org] // Nobody asks for it there any more.
			}
			err := u.group.Resume(one.key, org)
			return err == nil || errors.Is(err, usage.ErrOff) || errors.Is(err, usage.ErrUnknown)
		})
		u.sessions[execution] = one
		if len(one.asks) == 0 && !u.group.Known(one.key) {
			u.endIn(execution)
		}
	}
}

// goesOn says whether the tool of a session still runs and sends to this daemon. It reads the
// record under u.mu: an end writes the record first and takes u.mu after that.
func (d *Daemon) goesOn(db store.Conn, execution string, one counted) (e runtime.Execution, goes bool, err error) {
	row, found, err := store.ExecutionByID(db, execution)
	if err != nil || !found {
		return e, false, err
	}
	e = executionOf(row)
	if ended(e) || e.HarnessKind != one.service || one.url != d.usage.url() {
		return e, false, nil
	}
	goes, err = core.Alive(d.usageApp.procs(), e.Evidence)
	return e, goes, err
}

// nameRun gives this run its name, by which the next start knows that what it leaves is of the
// last daemon. It has to be on the disk before anything is counted: without it nobody would
// see after a crash that counts are missing. The caller holds u.mu.
func (d *Daemon) nameRun() {
	u := &d.usage
	if u.run != "" || u.nameless {
		return
	}
	u.run = runtime.NewExecutionID()
	if err := d.writeInfo(func(i *DaemonInfo) { i.UsageRun = u.run }); err != nil {
		u.run, u.nameless = "", true
		d.logf("usage: the sessions of this daemon will not go on after it, because it cannot write its name: %v", err)
	}
}

// publication is the one answer to whether a snapshot may still take its place. Nobody waits for
// it: one that got a yes and hangs after that belongs to the daemon that ends. The next start
// deletes the folder with its file first, and so it cannot come later.
type publication struct {
	mu                sync.Mutex
	accepted, dropped bool
}

func (p *publication) wanted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accepted = !p.dropped
	return p.accepted
}

// drop says whether there was a yes before.
func (p *publication) drop() (accepted bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropped = true
	return p.accepted
}

// leaveUsage gives up the sessions, and leaves them to the next daemon if everything else has
// ended. It says what is lost with them.
func (d *Daemon) leaveUsage(ended bool, file *publication) {
	u := &d.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.answer != nil {
		u.answer.Stop()
	}
	u.close()
	waiting := strings.Join(u.group.Waiting(), ", ")
	kept := false
	if ended && u.run != "" {
		err := d.writeUsage(u, file)
		if kept = err == nil; !kept {
			d.logf("usage: the sessions do not go on after the next start: %v", err)
		}
	}
	if waiting != "" && kept {
		d.logf("usage: the daemon stops with reports that still wait, and they are tried again after the next start: %s", waiting)
	} else if waiting != "" {
		d.logf("usage: the daemon stops with reports that still wait, and they are lost: %s", waiting)
	}
	for name := range u.orgs {
		u.group.Remove(name)
		u.senders.Interrupt(name)
	}
	clear(u.orgs)
	clear(u.sessions)
}

// writeUsage writes the snapshot. The caller holds u.mu, so that the sessions of the group and
// the executions that they are of fit each other.
func (d *Daemon) writeUsage(u *usageReceiver, file *publication) error {
	if len(u.passed) > 0 {
		return errors.New("they do not follow the settings yet")
	}
	// The rest of the time is for what has to close.
	late := func() bool { return u.gate.left() <= 0 }
	if late() {
		return errors.New("the time of the stop is over")
	}
	db := d.usageDB()
	if db == nil {
		return errors.New("the database is closed already")
	}
	parts, links, err := u.group.Leave()
	if err != nil {
		return err
	}
	s := localfile.Snapshot{Run: u.run, Orgs: map[string]localfile.Org{}}
	for name, who := range u.orgs {
		held, found, err := store.ReadUsagePerson(db, name)
		if err != nil {
			return err
		}
		if found && who == (usage.Person{Issuer: held.Issuer, Subject: held.Subject}) {
			s.Orgs[name] = localfile.Org{SignIn: held.SignIn, Part: parts[name]}
		}
	}
	for execution, one := range u.sessions {
		members := maps.Clone(links[one.key])
		maps.DeleteFunc(members, func(org string, _ usage.SessionKey) bool { _, there := s.Orgs[org]; return !there })
		if len(members) > 0 {
			s.Links = append(s.Links, localfile.Link{Tool: one.key, Execution: execution, Service: one.service, Address: one.url, Over: one.over, Members: members})
		}
	}
	d.crash("usage.leaving")
	err = localfile.Write(d.usageSnapshot(), d.cfg.Version, s, func() bool {
		if late() || !file.wanted() {
			return false
		}
		d.crash("usage.accepted")
		return true
	})
	d.crash("usage.left")
	return err
}
