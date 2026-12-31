package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/localfile"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// lasting is a daemon with one agent that is counted, and that runs longer than the daemon.
type lasting struct {
	*authHarness
	p         *oidctest.Provider
	execution runtime.Execution
	secret    string
	url       string // that it sends to
}

func newLasting(t *testing.T, orgs ...string) *lasting {
	t.Helper()
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage, s.inner.cfg.HoldUsage = true, true
	s.set(func(all map[string]*configv1.UsageOrg) {
		for _, org := range orgs {
			all[org] = proto.CloneOf(all["acme"])
			all[org].CompanyAccounts = []string{"claude:" + org}
		}
	})
	for _, org := range append([]string{"acme"}, orgs...) {
		s.mustLogIn(p, org)
		agreeFor(t, s.d, org, "claude", "https://a.example", "https://b.example")
	}
	process, err := core.Evidence(core.SystemProcs{}, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	l := &lasting{authHarness: s, p: p, execution: executionOf(store.Execution{ID: runtime.NewExecutionID(), Repo: "/srv/proj", Route: "harbor", Agent: "writer", Role: "implementer",
		LaunchIntent: "a launch", Backend: runtime.BackendCore, EndpointID: "core-1", HarnessKind: "claude", PID: int64(process.PID), ProcessStart: process.Start,
		DesiredState: "running", Process: "live", Readiness: "waiting", Program: "idle", Visibility: "verified", Orchestration: "active", ObservedAt: 10})}
	l.put()
	l.url = s.d.usage.url()
	if l.secret, err = s.d.usage.reserve(l.execution.ID, "claude", "writer"); err == nil {
		err = s.d.usage.confirm(l.execution.ID, s.d.usage.url(), s.d.now())
	}
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *lasting) put() {
	l.t.Helper()
	if _, err := (storeRecords{l.d}).Put(context.Background(), l.execution); err != nil {
		l.t.Fatal(err)
	}
}

// uses says over the port that the agent used tokens of the person's own account.
func (l *lasting) uses(tokens int64) int {
	l.t.Helper()
	l.inner.clock.Add(time.Second)
	at := l.d.now()
	u := usageHarness{harness: l.inner, port: int(l.settings.Load().GetReceiverPort())}
	return u.post(l.secret, "v1/metrics", usagetest.Claude(usagetest.Point{Session: "s", Account: "home", Kind: "input", Count: tokens, Start: at.Add(-time.Second), End: at}))
}

// tokens is what an organisation gets to know, and complete whether it says that all is in it.
func (l *lasting) tokens(org string) (n float64, complete bool) {
	l.t.Helper()
	events, err := store.NextUsageEvents(l.d.acctDB, store.UsageQueue{Org: org, Endpoint: "https://a.example"}, 100)
	if err != nil {
		l.t.Fatal(err)
	}
	complete = true
	for _, e := range events {
		var b outbox.Body
		if err := json.Unmarshal(e.Body, &b); err != nil {
			l.t.Fatal(err)
		}
		if v, there := b.Attributes["tokens.total"].(float64); there {
			n += v
			complete = complete && b.Attributes["tokens.complete"] != false
		}
	}
	return n, complete
}

func (l *lasting) known() bool { return l.d.usage.group.Known(usage.KeyOf(l.secret)) }

// lostSince is the note in daemon.json, as the status shows it.
func (l *lasting) lostSince() int64 {
	l.t.Helper()
	res, err := usageRPC{l.d}.Status(l.t.Context(), &daemonv1.UsageServiceStatusRequest{})
	if since := l.d.readInfo().UsageLostSince; err != nil || res.GetCountsMissingSince() != since {
		l.t.Errorf("the status says %d, and daemon.json %d: %v", res.GetCountsMissingSince(), since, err)
	}
	return res.GetCountsMissingSince()
}

// snapshots are the files of all runs.
func (l *lasting) snapshots() (names []string) {
	l.t.Helper()
	all, err := filepath.Glob(filepath.Join(l.d.runDir(), "usage-*"))
	if err != nil {
		l.t.Fatal(err)
	}
	return all
}

// snapshot says whether there is one that is not only of a daemon that counted nothing yet.
func (l *lasting) snapshot() bool {
	unused := l.d.usage.unused
	return slices.ContainsFunc(l.snapshots(), func(name string) bool { return !unused || name != l.file() })
}

// file is what the daemon that daemon.json names left, or will leave.
func (l *lasting) file() string { return localfile.Path(l.d.runDir(), l.d.readInfo().UsageRun) }

func (l *lasting) refuse() (allow func()) {
	return (&usageHarness{harness: l.inner}).refuse("INSERT")
}

func TestASessionGoesOnAfterAStop(t *testing.T) {
	l := newLasting(t)
	if code := l.uses(5); code != http.StatusOK {
		t.Fatal(code)
	}
	allow := l.refuse()
	l.uses(2)
	if waiting := l.d.usage.group.Waiting(); len(waiting) != 1 {
		t.Fatalf("%v wait", waiting)
	}
	for i := range 3 { // Also without a message in between.
		l.restart()
		if !l.known() || l.snapshot() || l.lostSince() != 0 {
			t.Fatalf("start %d: known %v, snapshot %v, lost since %d", i, l.known(), l.snapshot(), l.lostSince())
		}
	}
	allow()
	l.d.retryUsage()
	if n, complete := l.tokens("acme"); n != 7 || complete {
		t.Errorf("%v tokens, complete %v", n, complete)
	}
	if code := l.uses(3); code != http.StatusOK {
		t.Error(code)
	}
	if n, _ := l.tokens("acme"); n != 10 {
		t.Errorf("%v tokens", n)
	}
	if silent := l.d.usage.sessions[l.execution.ID].agent; silent != "writer" {
		t.Errorf("the agent is %q", silent)
	}
}

// The snapshot is of no use, or not for everybody. Nobody is counted wrongly by it, and there
// is a note whenever something can be missing.
func TestWhatDoesNotGoOnAfterAStop(t *testing.T) {
	info := func(l *lasting, change func(*DaemonInfo)) {
		l.d.info = l.d.readInfo()
		if err := l.d.writeInfo(change); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		meanwhile func(l *lasting)
		note      bool
	}{
		"a run of an older version": {func(l *lasting) { info(l, func(i *DaemonInfo) { i.UsageRun = "" }) }, true},
		"another run":               {func(l *lasting) { info(l, func(i *DaemonInfo) { i.UsageRun = "another" }) }, true},
		"one of another run in its place": {func(l *lasting) {
			before := l.file()
			info(l, func(i *DaemonInfo) { i.UsageRun = runtime.NewExecutionID() })
			if err := os.Rename(before, l.file()); err != nil {
				l.t.Fatal(err)
			}
		}, true},
		"no snapshot":  {func(l *lasting) { _ = os.Remove(l.file()) }, true},
		"a broken one": {func(l *lasting) { _ = os.WriteFile(l.file(), []byte("no database"), 0o600) }, true},
		"another sign-in": {func(l *lasting) {
			l.change("UPDATE usage_person SET sign_in = 'another'")
		}, true},
		"nobody is signed in": {func(l *lasting) {
			l.change("UPDATE usage_person SET signed_out = 1, issuer = '', subject = '', email = '', client = ''")
		}, true},
		"another address": {func(l *lasting) {
			next := proto.CloneOf(l.settings.Load())
			next.ReceiverPort = proto.Int32(int32(freePort(l.t)))
			l.settings.Store(next)
		}, false},
		"the tool ended":     {func(l *lasting) { l.change("UPDATE executions SET observed_process_start = 'before'") }, false},
		"its record says so": {func(l *lasting) { l.change("UPDATE executions SET desired_state = 'stopped'") }, false},
		"the record is gone": {func(l *lasting) { l.change("DELETE FROM executions") }, false},
		"another organisation": {func(l *lasting) {
			l.set(func(orgs map[string]*configv1.UsageOrg) { orgs["b"] = orgs["acme"]; delete(orgs, "acme") })
		}, false},
		"reporting is off": {func(l *lasting) {
			next := proto.CloneOf(l.settings.Load())
			next.Enabled = proto.Bool(false)
			l.settings.Store(next)
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLasting(t)
			l.uses(5)
			contact := l.d.lastContact().Unix()
			l.inner.clock.Add(time.Hour)
			l.inner.stop()
			c.meanwhile(l)
			l.start()
			if l.known() || l.snapshot() {
				t.Errorf("known %v, snapshot %v", l.known(), l.snapshot())
			}
			if since := l.lostSince(); (since != 0) != c.note || c.note && since != contact {
				t.Errorf("a note since %d, and the last contact was %d", since, contact)
			}
			if n, complete := l.tokens("acme"); strings.Contains(name, "tool ended") && (n != 5 || complete) {
				t.Errorf("%v tokens, complete %v", n, complete)
			}
			before := l.lostSince()
			l.inner.clock.Add(time.Hour)
			if l.restart(); l.lostSince() != before {
				t.Error("another start changes the note")
			}
			if before != 0 { // Counts are missing since the first of two times.
				l.inner.stop()
				_ = os.Remove(l.file())
				l.inner.clock.Add(time.Hour)
				if l.start(); l.lostSince() != before {
					t.Error("another loss changes the note")
				}
			}
		})
	}
}

func (l *lasting) start() {
	l.t.Helper()
	l.inner.start()
	l.authRPC = authRPC{l.inner.d}
	l.d.auth.tidying.Wait()
}

// change changes the account database while no daemon has it.
func (l *lasting) change(query string) {
	l.t.Helper()
	db, err := store.Open(filepath.Join(l.d.daemonDir(), "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		l.t.Fatal(err)
	}
	defer db.Close()
	if n, err := db.Exec(query); err != nil || n == 0 {
		l.t.Fatalf("%d rows, %v", n, err)
	}
}

// A daemon that is stopped before it serves neither uses the snapshot up nor loses it, and
// neither does one that is stopped before it looks at it.
func TestADaemonThatNeverServesKeepsTheSnapshot(t *testing.T) {
	for _, point := range []string{"", "usage.void"} { // "" is before the start
		l := newLasting(t)
		l.uses(5)
		l.inner.stop()
		d := New(l.inner.cfg)
		d.cfg.Crash = func(at string) {
			if at == point {
				d.beginStop()
			} else if point == "" && strings.HasPrefix(at, "usage.") {
				t.Errorf("it comes to %s", at)
			}
		}
		if point == "" {
			d.beginStop()
		}
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		if err := d.Serve(t.Context()); err != nil {
			t.Fatal(err)
		}
		if l.start(); !l.known() || l.lostSince() != 0 {
			t.Errorf("%q: known %v, lost since %d", point, l.known(), l.lostSince())
		}
		if n := l.uses(2); n != http.StatusOK {
			t.Error(n)
		}
		if n, _ := l.tokens("acme"); n != 7 {
			t.Errorf("%q: %v tokens", point, n)
		}
	}
}

// Of the two steps that make a snapshot void one is enough. With neither, it can count at the
// next start, so this daemon reports nothing.
func TestASnapshotThatCannotBeMadeVoid(t *testing.T) {
	// The first is that it cannot even be moved out of its place. Then it cannot be read there either.
	for name, c := range map[string]struct{ place, file, name, reports, late bool }{
		"the file stays": {false, true, false, true, false}, "the name stays": {false, false, true, true, false}, "both stay": {false, true, true, false, false},
		"the name seems to stay": {false, false, true, true, true},
		"it stays in its place":  {true, true, false, true, false}, "it stays in its place, and the name too": {true, true, true, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLasting(t)
			l.uses(5)
			l.inner.stop()
			var dirs []string
			if c.file {
				dirs = append(dirs, l.d.runDir())
			}
			if c.name {
				dirs = append(dirs, l.d.daemonDir())
			}
			mode := func(m os.FileMode) {
				for _, dir := range dirs {
					if err := os.Chmod(dir, m); err != nil {
						t.Error(err)
					}
				}
			}
			l.inner.cfg.Crash = func(point string) {
				switch point {
				case "usage.taking":
					if c.place {
						mode(0o500)
					}
				case "usage.read":
					if l.snapshot() != c.place {
						t.Error("it is not where it should be")
					}
					mode(0o500)
				case "usage.removed":
					mode(0o700)
				}
			}
			l.start()
			l.inner.cfg.Crash = nil
			if l.known() != (c.reports && !c.place) || l.open() != c.reports {
				t.Fatalf("known %v, open %v", l.known(), l.open())
			}
			if l.known() {
				l.uses(2)
			}
			before := l.snapshots()
			l.inner.stop()
			if after := l.snapshots(); !c.reports && !slices.Equal(after, before) {
				t.Errorf("a daemon that reports nothing leaves %q, and there was %q", after, before)
			}
			if c.late {
				l.d.info = l.d.readInfo()
				if err := l.d.writeInfo(func(i *DaemonInfo) { i.UsageRun = l.d.usage.run }); err != nil {
					t.Fatal(err)
				}
			}
			l.start()
			// What a daemon leaves without its name on the disk is of nobody, and the next one says
			// so. When nothing was done to the snapshot at all, that one has it.
			goesOn := c.name == c.place || c.late
			if l.known() != goesOn || (l.lostSince() == 0) != goesOn || l.snapshot() {
				t.Errorf("the next one: known %v, lost since %d, snapshot %v", l.known(), l.lostSince(), l.snapshot())
			}
			n, _ := l.tokens("acme")
			if want := map[bool]float64{true: 7, false: 5}[c.reports && !c.place]; n != want {
				t.Errorf("%v tokens, want %v", n, want)
			}
		})
	}
}

// A stop that takes too long leaves no snapshot, and what comes late touches nothing of the
// next daemon.
func TestALateSnapshotIsNotPublished(t *testing.T) {
	l := newLasting(t)
	said := l.logs()
	l.uses(5)
	release := l.hangs("usage.leaving")
	if !strings.Contains(said(), "something does not end") {
		t.Errorf("it does not say so:\n%s", said())
	}
	l.start()
	if l.known() || l.lostSince() == 0 {
		t.Errorf("known %v, lost since %d", l.known(), l.lostSince())
	}
	if release(); !strings.Contains(said(), "do not go on") {
		t.Errorf("what comes late does not say so:\n%s", said())
	}
	files, err := os.ReadDir(l.d.runDir())
	if err != nil || slices.ContainsFunc(files, func(f os.DirEntry) bool { return strings.Contains(f.Name(), "usage") }) {
		t.Errorf("%v, %v", files, err)
	}
}

// An organisation whose sign-in cannot be checked waits through heartbeats and another stop,
// and goes on when it can be.
func TestAnOrganisationWaitsForItsCheck(t *testing.T) {
	l := newLasting(t, "late")
	l.uses(5)
	allow := l.refuse()
	l.uses(4) // It waits in the memory.
	secrets := &stuckSecrets{Secrets: l.keychain, stuck: []string{"sign-in/late"}}
	l.inner.cfg.Secrets = secrets
	defer func(before time.Duration) { usageAnswer = before }(usageAnswer)
	usageAnswer = time.Hour
	l.inner.stop()
	l.begin("acme")
	allow()
	if code := l.uses(1); code != http.StatusServiceUnavailable {
		t.Errorf("before the answer: %d", code)
	}
	for range 3 {
		l.d.checkUsage()
		l.d.retryUsage()
	}
	usageAnswer = 10 * time.Millisecond
	l.inner.stop()
	l.begin("acme")
	for deadline := time.Now().Add(10 * time.Second); l.uses(1) != http.StatusOK; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it waits for good")
		}
	}
	if n, _ := l.tokens("late"); n != 5 {
		t.Errorf("%v tokens for the one that waits", n)
	}
	secrets.mu.Lock()
	secrets.stuck = nil
	secrets.mu.Unlock()
	l.inner.stop()
	l.begin("acme")
	l.d.auth.tidying.Wait()
	l.uses(2)
	here, _ := l.tokens("acme")
	there, complete := l.tokens("late")
	if here != 12 || there != 11 || complete {
		t.Errorf("%v and %v tokens, complete %v", here, there, complete)
	}
}

// Nobody who never reported anything gets a note.
func TestNoNoteWithoutUsage(t *testing.T) {
	s, _ := newAuthHarness(t)
	l := &lasting{authHarness: s}
	for range 2 {
		l.restart()
	}
	killed := l.disk()
	l.inner.stop()
	l.inner.cfg.PrivateHome, l.inner.ph = killed, killed
	if l.start(); l.lostSince() != 0 || len(l.snapshots()) != 1 {
		t.Errorf("lost since %d, %q", l.lostSince(), l.snapshots())
	}
}

// What one daemon does while it serves can hang until the next one runs. So nothing of it is in
// daemon.json, where that one has its name.
func TestTheFirstCountTouchesOnlyItsOwnFile(t *testing.T) {
	s, p := newAuthHarness(t)
	l := &lasting{authHarness: s}
	info := func() string {
		raw, err := os.ReadFile(filepath.Join(l.d.daemonDir(), "daemon.json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := info()
	if len(l.snapshots()) != 1 {
		t.Errorf("before the first count: %q", l.snapshots())
	}
	s.mustLogIn(p, "acme")
	if !l.open() || len(l.snapshots()) != 0 {
		t.Errorf("open %v, and a killed daemon would leave %q", l.open(), l.snapshots())
	}
	if l.inner.stop(); info() != before || !slices.Equal(l.snapshots(), []string{l.file()}) {
		t.Errorf("%q\n%s%s", l.snapshots(), before, info())
	}
}

// Nothing is counted while nobody would notice that it is lost.
func TestNothingCountsBeforeTheDiskSaysSo(t *testing.T) {
	s, p := newAuthHarness(t)
	l := &lasting{authHarness: s}
	if err := os.Chmod(l.d.runDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	s.mustLogIn(p, "acme")
	closed := !l.open()
	if err := os.Chmod(l.d.runDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if l.d.checkUsage(); !closed || !l.open() {
		t.Errorf("closed %v before, and open %v after", closed, l.open())
	}
}

// The first daemon with a name cannot write it. Nobody would look for what it counts after a kill.
func TestNothingCountsWithoutAnyName(t *testing.T) {
	l := newLasting(t)
	l.inner.stop()
	l.d.info = l.d.readInfo()
	err := l.d.writeInfo(func(i *DaemonInfo) { i.UsageRun = "" }) // As an older version leaves it.
	for _, name := range l.snapshots() {
		err = errors.Join(err, os.Remove(name))
	}
	if err != nil {
		t.Fatal(err)
	}
	l.startNameless()
	res, err := usageRPC{l.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
	if err != nil || l.open() || !strings.Contains(res.GetProblem(), "lost without a note") {
		t.Errorf("open %v, %q, %v", l.open(), res.GetProblem(), err)
	}
	count := func() {
		if l.secret, err = l.d.usage.reserve("another", "claude", "writer"); err == nil {
			err = l.d.usage.confirm("another", l.d.usage.url(), l.d.now())
		}
		if err != nil {
			t.Fatal(err)
		}
		l.uses(5)
	}
	if l.open() {
		count()
	}
	killed := l.disk()
	l.inner.stop()
	l.inner.cfg.PrivateHome, l.inner.ph = killed, killed
	l.start()
	if n, _ := l.tokens("acme"); n != 0 && l.lostSince() == 0 {
		t.Errorf("%v tokens were counted, and nobody says that the rest is lost", n)
	}
	if count(); l.lostSince() != 0 {
		t.Errorf("lost since %d", l.lostSince())
	}
	if n, _ := l.tokens("acme"); n != 5 {
		t.Errorf("%v tokens", n)
	}
}

// startNameless starts a daemon that cannot write its name.
func (l *lasting) startNameless() {
	l.t.Helper()
	mode := func(m os.FileMode) {
		if err := os.Chmod(l.d.daemonDir(), m); err != nil {
			l.t.Error(err)
		}
	}
	l.inner.cfg.Crash = func(point string) {
		switch point {
		case "usage.read":
			mode(0o500)
		case "usage.void":
			mode(0o700)
		}
	}
	l.start()
	l.inner.cfg.Crash = nil
}

// An older version took the name out of daemon.json. Then only the snapshot says that something
// is lost, and it stays until that is written down.
func TestALossWithoutANameIsNotForgotten(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	l.inner.stop()
	l.d.info = l.d.readInfo()
	if err := l.d.writeInfo(func(i *DaemonInfo) { i.UsageRun = "" }); err != nil {
		t.Fatal(err)
	}
	if l.startNameless(); l.open() {
		t.Error("it counts")
	}
	if l.restart(); l.known() || l.lostSince() == 0 {
		t.Errorf("known %v, lost since %d", l.known(), l.lostSince())
	}
}

// After a kill only daemon.json says that something was counted. What it cannot say any more is
// a loss, from the first write on that takes its place.
func TestADaemonJSONThatCannotBeRead(t *testing.T) {
	for name, c := range map[string]struct {
		body string // empty for no file
		mode os.FileMode
		note bool
	}{
		"nobody may read it": {`{"version":"1.0.0","usage_run":"a run"}`, 0, true},
		"cut off":            {`{"version":"1.0.0","usage_ru`, 0o600, true},
		"other types":        {`{"version":"1.0.0","usage_run":1}`, 0o600, true},
		"nothing in it":      {`{}`, 0o600, true},
		"too large":          {`{"version":"1.0.0"}` + strings.Repeat(" ", 5000), 0o600, true},
		"of an older one":    {`{"version":"0.8.0","protocol":1,"pid":1,"start":1}`, 0o600, false},
		"no file":            {"", 0o600, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLasting(t)
			l.uses(5)
			killed := l.disk()
			l.inner.stop()
			info := filepath.Join(killed, "daemon", "daemon.json")
			err := os.Remove(info)
			if c.body != "" {
				err = errors.Join(err, os.WriteFile(info, []byte(c.body), c.mode), os.Chmod(info, c.mode))
			}
			if err != nil {
				t.Fatal(err)
			}
			again := ""
			l.inner.cfg.Crash = func(point string) {
				if point == "usage.taking" {
					again = l.disk() // It is killed once more, just after the first write.
				}
			}
			l.inner.cfg.PrivateHome, l.inner.ph, l.d.cfg.PrivateHome = killed, killed, killed
			l.start()
			l.inner.cfg.Crash = nil
			if (l.lostSince() != 0) != c.note || l.known() {
				t.Errorf("lost since %d, known %v", l.lostSince(), l.known())
			}
			l.inner.stop()
			l.inner.cfg.PrivateHome, l.inner.ph = again, again
			if l.start(); (l.lostSince() != 0) != c.note {
				t.Errorf("after another kill: lost since %d", l.lostSince())
			}
		})
	}
}

// A copy or a backup can give the heartbeat a time that would be no note.
func TestAHeartbeatWithoutATimeIsStillALoss(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	l.inner.stop()
	if err := errors.Join(os.Remove(l.file()), os.Chtimes(filepath.Join(l.d.daemonDir(), "heartbeat"), time.Unix(0, 0), time.Unix(0, 0))); err != nil {
		t.Fatal(err)
	}
	if l.start(); l.lostSince() == 0 {
		t.Error("nobody says so")
	}
}

// failingLookup is a database in which one look at who is signed in fails.
type failingLookup struct {
	store.Conn
	left atomic.Int32 // until that one
}

func (c *failingLookup) Query(query string, args []any, fn func(store.Row) error) error {
	if strings.Contains(query, "FROM usage_person WHERE org = ? AND signed_out = 0") && c.left.Add(-1) == 0 {
		return errors.New("the disk does not answer")
	}
	return c.Conn.Query(query, args, fn)
}

// One look at a sign-in decides both what goes on and whether something is lost.
func TestALookAtTheSignInThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		which int32
		lost  bool
	}{"the first": {1, true}, "the second": {2, false}} {
		t.Run(name, func(t *testing.T) {
			l := newLasting(t)
			l.uses(5)
			allow := l.refuse()
			l.uses(2) // It waits in the memory.
			l.inner.stop()
			l.inner.cfg.Crash = func(point string) {
				if point == "usage.read" {
					d := l.inner.d
					d.mu.Lock()
					defer d.mu.Unlock()
					failing := &failingLookup{Conn: d.acctDB}
					failing.left.Store(c.which)
					d.acctDB = failing
				}
			}
			l.start()
			l.inner.cfg.Crash = nil
			allow()
			l.d.checkUsage()
			l.d.retryUsage()
			want := 10.0
			if c.lost {
				want = 5
			}
			l.uses(3)
			if n, _ := l.tokens("acme"); n != want || l.known() == c.lost || (l.lostSince() != 0) != c.lost {
				t.Errorf("%v tokens and not %v, known %v, lost since %d", n, want, l.known(), l.lostSince())
			}
		})
	}
}

// disk copies the private home as it is now. A daemon that is killed leaves just that.
func (l *lasting) disk() string {
	l.t.Helper()
	from, to := l.d.cfg.PrivateHome, filepath.Join(shortDir(l.t), "p")
	err := filepath.WalkDir(from, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if e.IsDir() {
			return os.Mkdir(filepath.Join(to, name), 0o700)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, name), raw, 0o600)
	})
	if err != nil {
		l.t.Error(err)
	}
	return to
}

// From the first step that makes the snapshot void until the next one is in its place, a
// daemon that is killed loses the sessions and what waits, and says so. Never does a report
// count twice.
func TestADaemonThatIsKilled(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	allow := l.refuse()
	l.uses(2) // It waits in the memory, also at the stop.
	disks := map[string]string{"while it counts": l.disk()}
	l.inner.cfg.Crash = func(point string) {
		if strings.HasPrefix(point, "usage.") {
			disks[point] = l.disk()
		}
	}
	l.d.cfg.Crash = l.inner.cfg.Crash
	l.inner.stop()
	l.start()
	l.inner.cfg.Crash, l.d.cfg.Crash = nil, nil
	l.inner.stop()
	for point, goesOn := range map[string]bool{"while it counts": false, "usage.leaving": false, "usage.accepted": false, "usage.left": true, "usage.taking": true, "usage.read": false, "usage.removed": false, "usage.void": false} {
		if disks[point] == "" {
			t.Errorf("%s never came", point)
			continue
		}
		l.inner.cfg.PrivateHome, l.inner.ph = disks[point], disks[point]
		l.start()
		if l.known() != goesOn || (l.lostSince() == 0) != goesOn {
			t.Errorf("%s: known %v, lost since %d", point, l.known(), l.lostSince())
		}
		allow()
		l.d.retryUsage()
		want := 5.0
		if goesOn {
			l.uses(3)
			want = 10
		}
		if n, _ := l.tokens("acme"); n != want {
			t.Errorf("%s: %v tokens, want %v", point, n, want)
		}
		l.inner.stop()
	}
}

// An address can get a batch twice when the daemon is killed before it notes the answer. The
// reports have the same ids then.
func TestADaemonThatIsKilledBeforeItNotesAnAnswer(t *testing.T) {
	l := newLasting(t)
	disk := ""
	sink := startReportSink(t, func(http.ResponseWriter) bool {
		if disk == "" {
			disk = l.disk()
		}
		return true
	})
	l.d.cfg.HoldUsage, l.inner.cfg.HoldUsage = false, false
	agreeFor(t, l.d, "acme", "claude", sink.URL)
	l.reportsTo(sink.URL)
	l.d.checkUsage()
	first := l.waits.next(t)
	l.uses(5)
	first.over <- time.Time{}
	l.waits.next(t)
	once := sink.got()
	l.inner.stop()
	l.inner.cfg.PrivateHome, l.inner.ph = disk, disk
	l.start()
	l.waits.next(t)
	twice := sink.got()
	if again := slices.Compact(slices.Clone(twice)); len(once) == 0 || !slices.Equal(again, once) || len(twice) != 2*len(once) {
		t.Errorf("once %q, and then %q", once, twice)
	}
}

// A stop while the queues do not follow the settings yet leaves no snapshot: it could have
// reports that nobody may get any more.
func TestNoSnapshotWhileTheSettingsAreNotFollowed(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	l.d.usage.mu.Lock()
	l.d.usage.passed = map[string]usage.Rules{"acme": {}}
	l.d.usage.mu.Unlock()
	l.restart()
	if l.known() || l.lostSince() == 0 {
		t.Errorf("known %v, lost since %d", l.known(), l.lostSince())
	}
}

// One organisation whose sign-in the keychain cannot show, or does not have any more, does not
// hold up the others.
func TestAFailedCheckLetsTheOthersGoOn(t *testing.T) {
	defer func(before time.Duration) { usageAnswer = before }(usageAnswer)
	usageAnswer = time.Hour
	for name, change := range map[string]func(l *lasting) error{
		"locked": func(l *lasting) error { l.inner.cfg.Secrets = lockedSecret{l.keychain, "sign-in/late"}; return nil },
		"gone":   func(l *lasting) error { return l.keychain.Delete(l.t.Context(), "sign-in/late") },
	} {
		l := newLasting(t, "late")
		if err := change(l); err != nil {
			t.Fatal(err)
		}
		if l.restart(); l.uses(5) != http.StatusOK {
			t.Errorf("%s: the message waits", name)
		}
	}
}

type lockedSecret struct {
	identity.Secrets
	name string
}

func (s lockedSecret) Load(ctx context.Context, name string) ([]byte, error) {
	if name == s.name {
		return nil, errors.New("locked")
	}
	return s.Secrets.Load(ctx, name)
}

// logs keeps what the daemons say from now on.
func (l *lasting) logs() func() string {
	var mu sync.Mutex
	var all strings.Builder
	keep := func(line string) {
		mu.Lock()
		defer mu.Unlock()
		all.WriteString(line + "\n")
	}
	l.d.cfg.Log, l.inner.cfg.Log = keep, keep
	return func() string { mu.Lock(); defer mu.Unlock(); return all.String() }
}

// hangs lets this daemon stop while its snapshot hangs at a point, and says how it goes on.
func (l *lasting) hangs(point string) (release func()) {
	l.t.Helper()
	reached, on, late := make(chan struct{}), make(chan struct{}), l.d
	late.cfg.Crash = func(at string) {
		if at == point {
			close(reached)
			<-on
		}
	}
	late.usage.gate.limit = 3 * time.Second // It has to get to the point in that time.
	stopped := make(chan struct{})
	go func() { defer close(stopped); l.inner.stop() }()
	select {
	case <-reached:
	case <-stopped:
		l.t.Fatalf("the stop ended before %s", point)
	case <-time.After(10 * time.Second):
		l.t.Fatalf("the stop does not get to %s", point)
	}
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		l.t.Error("the stop waits for it")
		close(on)
		<-stopped
		return func() {}
	}
	return func() {
		close(on)
		late.usage.mu.Lock() // It has come to its end then.
		defer late.usage.mu.Unlock()
		if len(late.usage.orgs) != 0 {
			l.t.Error("the end does not go on")
		}
	}
}

// A snapshot that hangs after its yes holds up no stop, and takes nothing from the daemon after
// the next one, also when its folder could not be deleted and it gets to its place in the end.
func TestASnapshotThatHangsAfterItsYes(t *testing.T) {
	for name, stays := range map[string]bool{"its folder is deleted": false, "its folder stays": true} {
		t.Run(name, func(t *testing.T) {
			l := newLasting(t)
			said := l.logs()
			l.uses(5)
			release, late := l.hangs("usage.accepted"), l.file()
			if strings.Contains(said(), "do not go on") {
				t.Errorf("nobody knows that yet:\n%s", said())
			}
			folders, err := filepath.Glob(filepath.Join(l.d.runDir(), ".usage-*"))
			if err != nil || len(folders) != 1 {
				t.Fatalf("%v, %v", folders, err)
			}
			mode := func(m os.FileMode) {
				if err := os.Chmod(folders[0], m); stays && err != nil {
					t.Error(err)
				}
			}
			if stays {
				mode(0o500)
			}
			l.start()
			mode(0o700)
			lost := l.lostSince()
			if l.known() || lost == 0 {
				t.Errorf("known %v, lost since %d", l.known(), lost)
			}
			// Another agent starts now. Its process is one that is there.
			process, err := core.Evidence(core.SystemProcs{}, os.Getppid())
			if err != nil {
				t.Fatal(err)
			}
			l.execution.ID, l.execution.LaunchIntent = runtime.NewExecutionID(), "another launch"
			l.execution.Evidence.PID, l.execution.Evidence.Start = process.PID, process.Start
			l.put()
			if l.secret, err = l.d.usage.reserve(l.execution.ID, "claude", "writer"); err == nil {
				err = l.d.usage.confirm(l.execution.ID, l.d.usage.url(), l.d.now())
			}
			if err != nil {
				t.Fatal(err)
			}
			l.uses(4)
			l.inner.stop()
			release()
			if _, err := os.Lstat(late); (err == nil) != stays {
				t.Errorf("the late one: %v", err)
			}
			if l.start(); !l.known() || l.lostSince() != lost || l.snapshot() {
				t.Errorf("known %v, lost since %d and not %d, snapshot %v\n%s", l.known(), l.lostSince(), lost, l.snapshot(), said())
			}
			l.uses(3)
			if n, _ := l.tokens("acme"); n != 12 {
				t.Errorf("%v tokens", n)
			}
		})
	}
}

// One that is in its place already is there for the next daemon, whatever hangs after that.
func TestASnapshotThatHangsInItsPlace(t *testing.T) {
	l := newLasting(t)
	said := l.logs()
	l.uses(5)
	release := l.hangs("usage.left")
	if strings.Contains(said(), "do not go on") || strings.Contains(said(), "lost") {
		t.Errorf("it is there:\n%s", said())
	}
	if l.start(); !l.known() || l.lostSince() != 0 {
		t.Errorf("known %v, lost since %d", l.known(), l.lostSince())
	}
	release()
	l.uses(3)
	if l.restart(); !l.known() {
		t.Error("the old one took it away")
	}
	if n, _ := l.tokens("acme"); n != 8 {
		t.Errorf("%v tokens", n)
	}
}

// The time that is kept for what closes is not for a snapshot.
func TestNoSnapshotAfterTheTimeOfTheStop(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	l.d.usage.gate.close()
	l.d.usage.gate.mu.Lock()
	l.d.usage.gate.until = time.Now() // The rest of the stop took it all.
	l.d.usage.gate.mu.Unlock()
	if l.inner.stop(); l.snapshot() {
		t.Error("there is one")
	}
	if l.start(); l.known() || l.lostSince() == 0 {
		t.Errorf("known %v, lost since %d", l.known(), l.lostSince())
	}
}

// A tool that ended counts nowhere any more, also while an organisation still waits for its
// check. That one notes later that something is missing.
func TestAnEndCountsForEveryOrganisation(t *testing.T) {
	defer func(before time.Duration) { usageAnswer = before }(usageAnswer)
	for name, c := range map[string]struct {
		answer time.Duration
		late   func(l *lasting) identity.Secrets
	}{
		"the check fails": {time.Hour, func(l *lasting) identity.Secrets { return lockedSecret{l.keychain, "sign-in/late"} }},
		"the check hangs": {time.Millisecond, func(l *lasting) identity.Secrets {
			return &stuckSecrets{Secrets: l.keychain, stuck: []string{"sign-in/late"}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			usageAnswer = c.answer
			l := newLasting(t, "late")
			l.uses(5)
			l.inner.stop()
			l.change("UPDATE executions SET desired_state = 'stopped'")
			l.inner.cfg.Secrets = c.late(l)
			for range 2 { // Also after one more restart.
				l.begin("acme")
				time.Sleep(20 * time.Millisecond) // The wait is over.
				if code := l.uses(3); code != http.StatusNotFound || l.known() {
					t.Errorf("%d, known %v", code, l.known())
				}
				if n, complete := l.tokens("acme"); n != 5 || complete {
					t.Errorf("%v tokens, complete %v", n, complete)
				}
				if n, complete := l.tokens("late"); n != 5 || !complete {
					t.Errorf("the one that waits: %v tokens, complete %v", n, complete)
				}
				l.inner.stop()
			}
			l.inner.cfg.Secrets = l.keychain
			l.start()
			if n, complete := l.tokens("late"); n != 5 || complete || len(l.d.usage.sessions) != 0 {
				t.Errorf("%v tokens, complete %v, %d sessions", n, complete, len(l.d.usage.sessions))
			}
		})
	}
}

// What was said about a session holds for the next daemon too, whatever changes back meanwhile.
func TestAnEndHoldsAfterAnotherStop(t *testing.T) {
	port := func(l *lasting, port int32) {
		next := proto.CloneOf(l.settings.Load())
		next.ReceiverPort = &port
		l.settings.Store(next)
	}
	process := "UPDATE executions SET observed_process_start = "
	for name, c := range map[string]struct{ no, yes func(l *lasting) }{
		"another address": {func(l *lasting) { port(l, int32(freePort(l.t))) }, func(l *lasting) {
			var own int32
			if _, err := fmt.Sscanf(l.url, "http://127.0.0.1:%d", &own); err != nil {
				l.t.Fatal(err)
			}
			port(l, own)
		}},
		"another process": {func(l *lasting) { l.change(process + "'before'") },
			func(l *lasting) { l.change(process + "'" + l.execution.Evidence.Start + "'") }},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLasting(t, "late")
			l.uses(5)
			l.inner.stop()
			c.no(l)
			l.inner.cfg.Secrets = lockedSecret{l.keychain, "sign-in/late"}
			for range 2 { // It is handed on more than once.
				if l.begin("acme"); l.known() {
					t.Error("it goes on")
				}
				l.inner.stop()
			}
			c.yes(l)
			l.begin("acme")
			if code := l.uses(3); code != http.StatusNotFound {
				t.Errorf("before the check of the last one: %d", code)
			}
			l.inner.stop()
			l.inner.cfg.Secrets = l.keychain
			l.start()
			if code := l.uses(3); code != http.StatusNotFound || len(l.d.usage.sessions) != 0 {
				t.Errorf("%d, %d sessions", code, len(l.d.usage.sessions))
			}
			for _, org := range []string{"acme", "late"} {
				if n, complete := l.tokens(org); n != 5 || complete {
					t.Errorf("%s: %v tokens, complete %v", org, n, complete)
				}
			}
		})
	}
}

// begin starts a daemon, and does not wait for the checks of the others.
func (l *lasting) begin(org string) {
	l.t.Helper()
	l.inner.start()
	l.authRPC = authRPC{l.inner.d}
	for deadline := time.Now().Add(10 * time.Second); !l.d.signInChecked(org) || !l.open(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			l.t.Fatal("it does not begin")
		}
	}
	l.d.checkUsage()
}

// An organisation that is there but gets nothing keeps no session open at another one.
func TestAPausedOrganisationHoldsNoEndUp(t *testing.T) {
	l := newLasting(t, "late")
	l.uses(5)
	l.inner.stop()
	l.change("UPDATE executions SET desired_state = 'stopped'")
	if err := l.keychain.Delete(t.Context(), "sign-in/late"); err != nil {
		t.Fatal(err)
	}
	l.start()
	if n, complete := l.tokens("acme"); n != 5 || complete || len(l.d.usage.sessions) != 0 {
		l.d.usage.mu.Lock()
		defer l.d.usage.mu.Unlock()
		t.Errorf("%v tokens, complete %v, sessions %+v, held %v, checked %v", n, complete, l.d.usage.sessions, l.d.usage.held, l.d.signInChecked("late"))
	}
}

// Somebody who signs out before the check leaves nothing to check.
func TestASignOutBeforeTheCheckClosesThePort(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	l.inner.cfg.Secrets = lockedSecret{l.keychain, "sign-in/acme"}
	if l.restart(); !l.open() {
		t.Fatal("nobody waits for the check")
	}
	_, _ = l.Logout(t.Context(), &daemonv1.AuthServiceLogoutRequest{Org: "acme"})
	if l.open() || l.known() {
		t.Errorf("open %v, known %v", l.open(), l.known())
	}
}

// A file that ends its reader is not there for the start after it.
func TestTheSnapshotIsAsideWhileItIsRead(t *testing.T) {
	l := newLasting(t)
	l.uses(5)
	l.inner.stop()
	l.inner.cfg.Crash = func(point string) {
		if point == "usage.read" && l.snapshot() {
			t.Error("it is still in its place")
		}
	}
	if l.start(); !l.known() {
		t.Error("it does not go on")
	}
	l.inner.cfg.Crash, l.d.cfg.Crash = nil, nil
}
