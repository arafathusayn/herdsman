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

// usageDB is the account database, or nil when it is closed already.
func (d *Daemon) usageDB() store.Conn {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.acctDB
}

// readInfo reads daemon.json as the last daemon left it. When it is there and cannot be read,
// nobody knows whether that daemon counted. Then counts can be missing, and the first write of
// this daemon says so in place of the file.
func (d *Daemon) readInfo() (info DaemonInfo) {
	b, err := readSmall(filepath.Join(d.daemonDir(), "daemon.json"), 4096)
	if errors.Is(err, os.ErrNotExist) {
		return info
	}
	if err == nil {
		err = json.Unmarshal(b, &info)
	}
	if err == nil && info.Version == "" { // Every daemon wrote one.
		err = errors.New("it has no version")
	}
	if err != nil {
		info = DaemonInfo{UsageLostSince: d.lastContact().Unix()}
		d.logf("usage: counts may be missing since the last contact with the daemon before, because daemon.json cannot be read: %v", err)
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
	if err != nil || st.ModTime().Unix() <= 0 { // 0 is no note.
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
// it is used, and those of all other runs with it. A daemon that stops already leaves it as it is.
// Only here a run gets its name. What hangs after its end writes no file of the next one.
func (d *Daemon) takeUsage() {
	u := &d.usage
	if d.cfg.Usage == nil || !u.gate.enter() {
		return
	}
	defer u.gate.leave()
	u.mu.Lock()
	defer u.mu.Unlock()
	before, run, dir := d.info, runtime.NewExecutionID(), d.runDir()
	d.crash("usage.taking")
	var left localfile.Snapshot
	var why error
	if before.UsageRun != "" {
		left, why = localfile.Read(localfile.Aside(localfile.Path(dir, before.UsageRun)), d.cfg.Version)
	}
	if errors.Is(why, os.ErrNotExist) {
		why = errors.New("it did not end properly")
	} else if why == nil && (left.Run != before.UsageRun || before.UsageRun == "" && localfile.Any(dir)) {
		left, why = localfile.Snapshot{}, errors.New("another daemon ran after the one that wrote it")
	}
	d.crash("usage.read")
	db := d.usageDB()
	people := keepPeople(db, left.Orgs)
	whole := len(people) == len(left.Orgs) && why == nil
	if u.unused = len(people) == 0; u.unused {
		// Until this run counts something, the next one finds that nothing is left of it.
		if err := localfile.Write(localfile.Path(dir, run), d.cfg.Version, localfile.Snapshot{Run: run}, func() bool { return true }); err != nil {
			d.logf("usage: the next start can say that counts are missing although none are: %v", err)
		}
	}
	since := before.UsageLostSince
	if !whole && since == 0 {
		since = d.lastContact().Unix()
	}
	written := d.writeInfo(func(i *DaemonInfo) { i.UsageRun, i.UsageLostSince = run, since })
	d.crash("usage.void")
	var gone error
	if written == nil || before.UsageRun != "" { // Else only the files say that counts are missing.
		gone = localfile.Remove(dir, before.UsageRun, run)
	}
	d.crash("usage.removed")
	if u.run = run; written != nil {
		d.logf("usage: the sessions of this daemon will probably not go on after it, because it cannot write its name: %v", written)
		d.info.UsageLostSince = since
	}
	// Without a name before, the next start would not look for anything that is missing.
	if written != nil && (gone != nil || before.UsageRun == "") {
		u.run, u.stale = "", fmt.Errorf("what is counted now could be lost without a note or count twice: %w", errors.Join(gone, written))
		_ = localfile.Clear(dir, run) // Else the next start takes it for a loss.
		d.info.UsageLostSince = cmp.Or(since, d.lastContact().Unix())
		return
	}
	if gone != nil {
		d.logf("usage: the sessions of the last daemon do not count any more, but their file is still there: %v", gone)
	}
	if !whole {
		d.logf("usage: counts may be missing since the last contact with the daemon before, %s: %v", time.Unix(since, 0).UTC().Format(time.RFC3339), why)
	}
	if len(people) > 0 {
		d.putUsage(db, left, people)
	}
}

// keepPeople returns whose the organisations are that still have the same sign-in.
func keepPeople(db store.Conn, orgs map[string]localfile.Org) map[string]usage.Person {
	people := map[string]usage.Person{}
	for name, org := range orgs {
		if held, found, err := store.ReadUsagePerson(db, name); err == nil && found && held.SignIn == org.SignIn {
			people[name] = usage.Person{Issuer: held.Issuer, Subject: held.Subject}
		}
	}
	return people
}

// putUsage makes the trackers for what the last daemon left to these people. They follow the settings and hand
// out nothing until the sign-in is compared with the keychain. The caller holds u.mu.
func (d *Daemon) putUsage(db store.Conn, left localfile.Snapshot, people map[string]usage.Person) {
	u := &d.usage
	u.orgs, u.held, u.sessions = people, map[string]bool{}, map[string]counted{}
	for name := range people {
		t := d.newTracker(db, name, usage.Left(left.Orgs[name].Part), usage.Rules{})
		t.Hold()
		u.group.Put(name, t)
		u.held[name] = true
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

// useRun says on the disk that this run counts, before it does. Without it nobody would see after
// a crash that counts are missing. The caller holds u.mu.
func (d *Daemon) useRun() error {
	u := &d.usage
	if !u.unused {
		return nil
	}
	err := localfile.Clear(d.runDir(), u.run)
	u.unused = err != nil
	return err
}

// leaveUsage gives up the sessions, and leaves them to the next daemon if everything else has
// ended. It says what is lost with them.
func (d *Daemon) leaveUsage(ended bool) {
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
		err := d.writeUsage(u)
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
func (d *Daemon) writeUsage(u *usageReceiver) error {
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
	err = localfile.Write(localfile.Path(d.runDir(), u.run), d.cfg.Version, s, func() bool {
		if late() {
			return false
		}
		d.crash("usage.accepted")
		return true
	})
	d.crash("usage.left")
	return err
}
