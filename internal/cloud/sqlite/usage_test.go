package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// usageSite is an installation from before usagetest.Monday, which can be opened again.
type usageSite struct {
	usage.ReportStore
	usage.ProjectStore
	t    *testing.T
	path string
	s    *Store
}

func newUsageSite(t *testing.T) *usageSite {
	t.Helper()
	o := options(t)
	o.Clock = clockAt(usagetest.Monday.UnixMilli() - 9*day)
	u := &usageSite{t: t, path: newFolder(t, o)}
	u.open()
	return u
}

func (u *usageSite) open() {
	u.t.Helper()
	u.s = openAt(u.t, u.path, options(u.t))
	u.s.setClock(usagetest.Monday.UnixMilli() - 9*day)
	u.ReportStore, u.ProjectStore = u.s.Usage(), u.s.Usage()
}

func (u *usageSite) reopen() {
	u.t.Helper()
	must(u.t, u.s.Close())
	u.open()
}

// link writes an interval as it is, also one that no change could have made.
func (u *usageSite) link(kind, from, fromKind, to, toKind string, generation int64, i usage.Interval) {
	u.t.Helper()
	must(u.t, u.s.transact(context.Background(), job{reserve: func() bool { return false }, do: func(c sqlitefile.Conn) error {
		for id, kind := range map[string]string{from: fromKind, to: toKind} {
			if _, err := c.Exec("INSERT OR IGNORE INTO node(id, kind, added_at) VALUES (?, ?, 0)", id, kind); err != nil {
				return err
			}
		}
		_, err := c.Exec("INSERT INTO link(id, kind, src, dst, from_at, to_at, generation) VALUES (?, ?, ?, ?, ?, ?, ?)",
			fmt.Sprint(kind, "/", from, "/", to, "/", generation), kind, from, to, i.From.UnixMilli(), when(i.To), generation)
		return err
	}}))
}

func (u *usageSite) SetMembership(project, person string, generation int64, i usage.Interval) {
	u.link(memberOf, person, "person", project, "project", generation, i)
}

func (u *usageSite) SetLink(project, repository string, generation int64, i usage.Interval) {
	u.link(includes, project, "project", repository, "repository", generation, i)
}

// Date makes an ordinary change, which gets its date from the store.
func (u *usageSite) Date(now time.Time) (at time.Time) {
	u.t.Helper()
	u.s.setClock(now.UnixMilli())
	must(u.t, u.s.Write(context.Background(), func(tx Tx) error {
		at = time.UnixMilli(tx.At()).UTC()
		return tx.AddNode(graph.Node{ID: fmt.Sprint("node", tx.At()), Kind: "project"})
	}))
	return at
}

func TestTheUsageContract(t *testing.T) {
	usagetest.Reports(t, func(t *testing.T) (usage.ReportStore, func() usage.ReportStore) {
		u := newUsageSite(t)
		u.s.step = 3 // So that a sum has several steps.
		return u.s.Usage(), func() usage.ReportStore { u.reopen(); return u.s.Usage() }
	})
	usagetest.Projects(t, func(t *testing.T) (usagetest.Place, func() usagetest.Place) {
		u := newUsageSite(t)
		u.s.step = 3
		return u, func() usagetest.Place { u.reopen(); return u }
	})
}

func hours(n int) time.Time { return usagetest.Monday.Add(time.Duration(n) * time.Hour) }

func clockIs(at time.Time) func() (time.Time, error) {
	return func() (time.Time, error) { return at, nil }
}

// startAt starts the rules on a computer whose clock is right.
func startAt(s *Store, boot string, at time.Time) (*usage.Projects, error) {
	return usagetest.Start(context.Background(), s.Usage(), clockIs(at), usage.ClockReading{Boot: boot, Wall: at, Elapsed: at.Sub(hours(-1000))}, "run "+boot)
}

var laptop = usage.Source{Person: "ann", Installation: "laptop"}

// workOf is a record of the hours from 9 on, by a sample of 8 o'clock.
func workOf(session string, length time.Duration, tokens int64) usage.Record {
	return usage.Record{
		Series:  usage.Series{Session: session, Service: "claude", Model: "m", Day: usagetest.Monday, Run: "1", Project: "p", Membership: 1, Repository: "r", Link: 1},
		Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: tokens, usage.Input: 1}, Complete: true},
		Sample: usage.Sample{Clock: "run 1", Server: hours(8)}, First: time.Hour, Last: time.Hour + length,
	}
}

func accept(s *Store, at time.Time, records ...usage.Record) error {
	p, err := startAt(s, "1", at)
	if err != nil {
		return err
	}
	verdicts, err := p.Accept(context.Background(), laptop, records)
	for _, v := range verdicts {
		if v != usage.Accepted {
			err = errors.Join(err, fmt.Errorf("a record is %s", v))
		}
	}
	return err
}

func reportOfTokens(at time.Time, tokens int64) usage.Report {
	return usage.Report{ID: "tokens", Time: at, Fact: usage.Tokens{Service: "claude", Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: tokens}, Complete: true}}}
}

func reportOfLimit(at time.Time) usage.Report {
	used := 41.7
	return usage.Report{ID: "limit", Time: at, Fact: usage.Limit{Service: "claude", Account: usage.Company, Name: "seven_day", Used: &used, ResetsAt: hours(100), Applies: true}}
}

// ready is a site where ann can work in a repository, in the run "run 1".
func ready(t *testing.T) *usageSite {
	t.Helper()
	u := newUsageSite(t)
	u.SetMembership("p", "ann", 1, usage.Interval{From: usagetest.Monday})
	u.SetLink("p", "r", 1, usage.Interval{From: usagetest.Monday})
	_, err := startAt(u.s, "1", hours(8))
	must(t, err)
	return u
}

// Every step of SQLite fails once, and leaves every row as it was.
func TestAStoppedUsageChangesNothing(t *testing.T) {
	keep := func(s *Store, reports ...usage.Report) error {
		refused, err := usage.NewReports(s.Usage()).Keep(context.Background(), "ann", reports)
		if refused != 0 {
			err = errors.Join(err, errors.New("a report is refused"))
		}
		return err
	}
	for name, c := range map[string]struct {
		before, do func(*Store) error
		steps      int
	}{
		"work":                            {nil, func(s *Store) error { return accept(s, hours(12), workOf("a", time.Hour, 5), workOf("b", 0, 1)) }, 15},
		"more work":                       {func(s *Store) error { return accept(s, hours(12), workOf("a", time.Hour, 5)) }, func(s *Store) error { return accept(s, hours(13), workOf("a", 2*time.Hour, 9)) }, 12},
		"a run":                           {nil, func(s *Store) error { _, err := startAt(s, "2", hours(13)); return err }, 8},
		"a run behind one without a date": {func(s *Store) error { _, err := startAt(s, "2", hours(13)); return err }, func(s *Store) error { _, err := startAt(s, "3", hours(14)); return err }, 9},
		"reports":                         {nil, func(s *Store) error { return keep(s, reportOfTokens(hours(9), 5), reportOfLimit(hours(9))) }, 12},
		"another day of a report": {func(s *Store) error { return keep(s, reportOfLimit(hours(9))) },
			func(s *Store) error { return keep(s, reportOfLimit(hours(33))) }, 8},
	} {
		t.Run(name, func(t *testing.T) {
			u := ready(t)
			if c.before != nil {
				must(t, c.before(u.s))
			}
			steps := stopEverywhere(t, u.s, func() error { return c.do(u.s) })
			t.Logf("stopped at %d steps", steps)
			if steps < c.steps {
				t.Errorf("only %d steps", steps)
			}
		})
	}
}

// killedWork is what the child sends: more of one series, and another one.
func killedWork() []usage.Record {
	return []usage.Record{workOf("a", 2*time.Hour, 9), workOf("b", time.Hour, 3)}
}

func TestUsageChild(t *testing.T) {
	path := os.Getenv("HERDSMAN_USAGE_CHILD")
	if path == "" {
		t.Skip("only other tests run it")
	}
	step, err := strconv.Atoi(os.Getenv("HERDSMAN_USAGE_STEP"))
	must(t, err)
	s := openAt(t, path, options(t))
	p, err := startAt(s, "1", hours(13))
	must(t, err)
	real := s.w
	s.w = killer{real, &step}
	verdicts, err := p.Accept(t.Context(), laptop, killedWork())
	s.w = real
	if err != nil || !slices.Equal(verdicts, []usage.Verdict{usage.Accepted, usage.Accepted}) {
		t.Fatal(verdicts, err)
	}
	must(t, s.Close())
}

// The process is killed at each step of an acceptance, and the same work comes again.
func TestKilledWorkIsWholeOrNothing(t *testing.T) {
	u := ready(t)
	must(t, accept(u.s, hours(12), workOf("a", time.Hour, 5)))
	state := func() string { u.reopen(); return dump(t, u.s.w) }
	before, after, kills, late := state(), "", 0, 0
	for step := 1; ; step++ {
		must(t, u.s.Close())
		c := exec.Command(os.Args[0], "-test.run=^TestUsageChild$", "-test.v")
		c.Env = append(os.Environ(), "HERDSMAN_USAGE_CHILD="+u.path, "HERDSMAN_USAGE_STEP="+strconv.Itoa(step))
		out, err := c.CombinedOutput()
		u.open()
		now := state()
		if after == "" && now != before {
			after = now
		}
		if now != before && now != after {
			t.Fatalf("step %d left a part:\n%s", step, now)
		}
		if err == nil {
			break
		}
		if !killed(err) || step > 500 {
			t.Fatalf("step %d: %v\n%s", step, err, out)
		}
		if kills++; now == after {
			late++
		}
	}
	t.Logf("killed at %d steps, %d of them behind the commit", kills, late)
	if kills < 12 || late == 0 {
		t.Errorf("killed at %d steps, %d of them behind the commit", kills, late)
	}
	p, err := startAt(u.s, "1", hours(14))
	must(t, err)
	got, err := usagetest.AskWork(t.Context(), p, "p", usage.Question{May: usage.Filter{All: true}, In: usage.Period{From: usagetest.Monday, To: hours(24)}})
	if err != nil || len(got) != 1 || len(got[0].Tokens) != 1 || got[0].Tokens[0].Counts[usage.Total] != 12 {
		t.Errorf("%+v, %v", got, err)
	}
}

// The links are those that the changes of the graph make, with their dates and generations.
func TestWorkIsInsideTheLinksOfTheGraph(t *testing.T) {
	u := newUsageSite(t)
	s, monday := u.s, usagetest.Monday.UnixMilli()/day
	members(t, s) // ada and bob are in orchard since long ago
	send := func(from string, at time.Time, r usage.Record) usage.Verdict {
		t.Helper()
		p, err := startAt(s, "1", at)
		must(t, err)
		got, err := p.Accept(t.Context(), usage.Source{Person: from, Installation: "laptop"}, []usage.Record{r})
		must(t, err)
		return got[0]
	}
	work := func(session string, link int64) usage.Record {
		r := workOf(session, 0, 5)
		r.Project, r.Repository, r.Link = "orchard", "api", link
		return r
	}
	_, err := startAt(s, "1", hours(-24))
	must(t, err)
	if got := send("ada", hours(12), work("a", 1)); got != usage.Outside {
		t.Errorf("before there is a link: %s", got)
	}
	do(t, s, "link.add", monday-1, "link", "x1", "kind", "includes", "from", "orchard", "to", "api")
	if got := send("ada", hours(12), work("a", 1)); got != usage.Accepted {
		t.Errorf("inside: %s", got)
	}
	if got := send("eve", hours(12), work("a", 1)); got != usage.Outside {
		t.Errorf("somebody who is no member: %s", got)
	}
	do(t, s, "link.end", monday+1, "kind", "includes", "from", "orchard", "to", "api")
	do(t, s, "link.add", monday+2, "link", "x2", "kind", "includes", "from", "orchard", "to", "api")
	for _, c := range []struct {
		session string
		link    int64
		want    usage.Verdict
	}{{"b", 1, usage.Accepted}, {"c", 2, usage.Outside}, {"d", 3, usage.Outside}} {
		if got := send("bob", hours(60), work(c.session, c.link)); got != c.want {
			t.Errorf("Monday's work of link %d on Wednesday: %s, want %s", c.link, got, c.want)
		}
	}
}

// Work and changes of rights share one date, in the order in which they came.
func TestUsageAndRightsShareOneDate(t *testing.T) {
	u := ready(t)
	latest := func() (at int64) {
		t.Helper()
		must(t, u.s.w.Query(qLatest, nil, func(r sqlitefile.Row) error { at = r.Int64(0); return nil }))
		return at
	}
	noon := hours(12).UnixMilli()
	for i := range 3 {
		must(t, accept(u.s, hours(12), workOf(fmt.Sprint(i), 0, 1)))
		if got := latest(); got != noon {
			t.Fatalf("acceptance %d in one millisecond moves the date to %d, want %d", i, got, noon)
		}
	}
	if got := u.Date(hours(12)).UnixMilli(); got != noon+1 {
		t.Errorf("a change of rights behind it has %d, want %d", got, noon+1)
	}
	// Reports have no date of the Cloud, so a clock that is wrong does no harm by them.
	u.s.setClock(hours(9000).UnixMilli())
	_, err := usage.NewReports(u.s.Usage()).Keep(t.Context(), "ann", []usage.Report{reportOfTokens(hours(9), 5)})
	must(t, err)
	_, err = startAt(u.s, "2", hours(9000))
	must(t, err)
	if got := latest(); got != noon+1 {
		t.Errorf("reports and a run move the date to %d", got)
	}
}

func TestOldRunsOfTheClockGo(t *testing.T) {
	u := newUsageSite(t)
	runs := func() (names []string) {
		t.Helper()
		must(t, u.s.w.Query("SELECT name FROM clock_run ORDER BY name", nil, func(r sqlitefile.Row) error { names = append(names, r.Text(0)); return nil }))
		return names
	}
	begin := func(boot string, date time.Time) {
		t.Helper()
		u.Date(date)
		_, err := startAt(u.s, boot, date)
		must(t, err)
	}
	begin("1", hours(1))
	begin("2", hours(2)) // the first one ends here
	begin("3", hours(2+38*24))
	if got := runs(); len(got) != 3 {
		t.Errorf("38 days later there are %q", got)
	}
	begin("4", hours(2+38*24).Add(time.Millisecond))
	if got := runs(); !slices.Equal(got, []string{"run 2", "run 3", "run 4"}) {
		t.Errorf("later than that there are %q", got)
	}
	if err := u.s.Usage().WriteProjects(t.Context(), func(tx usage.ProjectTx) error {
		return tx.(*usageTx).run(qBeginRun, "another", "9", 0, 0)
	}); err == nil {
		t.Error("two runs go on")
	}
}

func TestAFullStoreTakesNoUsage(t *testing.T) {
	u := ready(t)
	must(t, accept(u.s, hours(12), workOf("a", 0, 1)))
	before := dump(t, u.s.w)
	limit := u.s.limit
	u.s.limit = u.s.spare
	if err := accept(u.s, hours(13), workOf("b", 0, 1)); !errors.Is(err, ErrFull) {
		t.Errorf("work: %v", err)
	}
	if _, err := usage.NewReports(u.s.Usage()).Keep(t.Context(), "ann", []usage.Report{reportOfTokens(hours(9), 5)}); !errors.Is(err, ErrFull) {
		t.Errorf("a report: %v", err)
	}
	// The answer to a repeat needs no room.
	if err := accept(u.s, hours(13), workOf("a", 0, 1)); err != nil {
		t.Errorf("a repeat: %v", err)
	}
	if after := dump(t, u.s.w); after != before {
		t.Errorf("something is kept:\n%s", after)
	}
	u.s.limit = limit
	must(t, accept(u.s, hours(13), workOf("b", 0, 1)))
}

// The store is full, and the computer was booted. The Cloud has to start, or nobody could
// make room.
func TestAFullStoreStillStartsAfterABoot(t *testing.T) {
	full := realFull(t)
	for name, noRoom := range map[string]func(*Store){
		"at the limit": func(s *Store) { s.limit = s.spare },
		"on a full disk": func(s *Store) {
			s.spare = 1 << 60 // It cannot be filled again.
			s.w = fullUntilReserveIsGone{Conn: s.w, reserve: s.folder.reserve(), err: full, writesOnly: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := ready(t)
			members(t, u.s)
			must(t, accept(u.s, hours(12), workOf("a", 0, 1)))
			spare := u.s.spare
			noRoom(u.s)
			p, err := startAt(u.s, "2", hours(13))
			if err != nil {
				t.Fatalf("another boot: %v", err)
			}
			if got, err := p.Sample(t.Context()); err != nil || got.Clock != "run 2" {
				t.Errorf("%+v, %v", got, err)
			}
			new := workOf("b", 0, 1)
			new.Sample = usage.Sample{Clock: "run 2", Server: hours(13)}
			new.First, new.Last = 0, 0
			later, err := startAt(u.s, "2", hours(14))
			must(t, err)
			refuses := func(when string) {
				t.Helper()
				if _, err := later.Accept(t.Context(), laptop, []usage.Record{new}); !errors.Is(err, ErrFull) {
					t.Errorf("work %s: %v", when, err)
				}
				if _, err := usage.NewReports(u.s.Usage()).Keep(t.Context(), "ann", []usage.Report{reportOfTokens(hours(9), 5)}); !errors.Is(err, ErrFull) {
					t.Errorf("a report %s: %v", when, err)
				}
				// Work and a run in one change are work.
				if err := u.WriteProjects(t.Context(), func(tx usage.ProjectTx) error {
					return errors.Join(tx.BeginRun(usage.ClockRun{Name: "3"}), tx.PutEntry(usage.Entry{Source: laptop}))
				}); !errors.Is(err, ErrFull) {
					t.Errorf("work beside a run %s: %v", when, err)
				}
				if err := u.WriteProjects(t.Context(), func(tx usage.ProjectTx) error {
					return errors.Join(tx.BeginRun(usage.ClockRun{Name: "3"}), tx.SetLatest(hours(100)))
				}); !errors.Is(err, ErrFull) {
					t.Errorf("a later date beside a run %s: %v", when, err)
				}
			}
			refuses("before the removal")
			do(t, u.s, "person.remove", usagetest.Monday.UnixMilli()/day+1, "person", "ada", "issuer", "i", "subject", "s")
			if got := who(t, u.s, time.Time{}); got != "bob1" {
				t.Errorf("after the removal there are: %s", got)
			}
			later, err = startAt(u.s, "2", hours(25)) // The removal has a later date.
			must(t, err)
			refuses("after the removal")
			u.s.spare = spare
		})
	}
}

// A computer without a name for its boot begins a run at each start, and a server that
// crashes starts all the time. Meanwhile no date is written.
func TestRestartsLeaveTheReserveToARemoval(t *testing.T) {
	u := newUsageSite(t)
	members(t, u.s)
	must(t, u.s.Close())
	o := options(t)
	o.Limit = 3 * smallestReserve
	u.s = openAt(t, u.path, o)
	fill(t, u.s)
	now := hours(8)
	start := func(n int) *usage.Projects {
		t.Helper()
		// As long as a name can be.
		p, err := usagetest.Start(t.Context(), u.s.Usage(), clockIs(now), usage.ClockReading{Wall: now}, fmt.Sprintf("%0256d", n))
		if err != nil {
			t.Fatalf("start %d: %v", n, err)
		}
		return p
	}
	start(0)
	// Other removals have used most of the reserve.
	used, err := u.s.pragma("page_count")
	must(t, err)
	const left = 60 // pages
	must(t, u.s.write(t.Context(), true, func(tx changeTx) error {
		_, err := tx.c.Exec("INSERT INTO fact(person, model) VALUES ('ada', hex(zeroblob(?)))", (o.Limit/pageSize-used-left)*(pageSize-4)/2)
		return err
	}))
	pages, err := u.s.pragma("page_count")
	must(t, err)
	if free := o.Limit/pageSize - pages; free < left/2 || free > left {
		t.Fatalf("%d pages are left, so this shows nothing", free)
	}
	for n := 1; n <= 600; n++ {
		now = now.Add(time.Minute)
		if got, err := start(n).Sample(t.Context()); err != nil || !got.Server.Equal(now) {
			t.Fatalf("start %d: %+v, %v", n, got, err)
		}
	}
	rows := int64(0)
	must(t, u.s.w.Query("SELECT count(*) FROM clock_run", nil, func(r sqlitefile.Row) error { rows = r.Int64(0); return nil }))
	if after, err := u.s.pragma("page_count"); err != nil || rows > 3 || after > pages+2 {
		t.Errorf("600 starts leave %d runs, and %d pages where there were %d (%v)", rows, after, pages, err)
	}
	do(t, u.s, "person.remove", usagetest.Monday.UnixMilli()/day+1, "person", "ada", "issuer", "i", "subject", "s")
	if got := who(t, u.s, time.Time{}); got != "bob1" {
		t.Errorf("after the removal there are: %s", got)
	}
}

// The disk is full while a run begins, so the reserve is given up and the change is made
// again. It must not bring work into that room.
func TestAGivenUpReserveIsNotForWork(t *testing.T) {
	u, full, tries := ready(t), realFull(t), 0
	before := dump(t, u.s.w)
	if err := u.WriteProjects(t.Context(), func(tx usage.ProjectTx) error {
		if err := tx.BeginRun(usage.ClockRun{Name: "3"}); err != nil {
			return err
		}
		if tries++; tries == 1 {
			return full
		}
		return tx.PutEntry(usage.Entry{Source: laptop})
	}); !errors.Is(err, ErrFull) || tries != 2 {
		t.Errorf("%v after %d tries", err, tries)
	}
	if after := dump(t, u.s.w); after != before {
		t.Errorf("something is kept:\n%s\nbefore:\n%s", after, before)
	}
}

// SQLite can roll a transaction back by itself, as after an error of the disk. A statement
// behind that would be kept for itself. The triggers do that at each statement that writes.
func TestNothingIsKeptBehindARollbackOfSQLite(t *testing.T) {
	u := ready(t)
	reports := usage.NewReports(u.s.Usage())
	keep := func(r ...usage.Report) error { _, err := reports.Keep(context.Background(), "ann", r); return err }
	must(t, keep(reportOfTokens(hours(9), 5)))
	must(t, accept(u.s, hours(12), workOf("a", time.Hour, 5)))
	u.Date(hours(12 + 39*24)) // The first run is old when the third one begins.
	_, err := startAt(u.s, "2", hours(12+39*24))
	must(t, err)
	u.Date(hours(12 + 78*24))
	before := dump(t, u.s.w)
	begin := func() error { _, err := startAt(u.s, "3", hours(13+78*24)); return err }
	put := func(e usage.Entry) func() error {
		return func() error {
			return u.WriteProjects(context.Background(), func(tx usage.ProjectTx) error {
				if err := tx.SetLatest(hours(14 + 78*24)); err != nil {
					return err
				}
				return tx.PutEntry(e)
			})
		}
	}
	var kept usage.Entry
	must(t, u.EachEntry(t.Context(), "", usage.Question{May: usage.Filter{All: true}, In: usage.Period{From: usagetest.Monday, To: hours(24)}}, func(e usage.Entry) error { kept = e; return nil }))
	grown, other := kept, kept
	grown.Last, other.Session = grown.Last.Add(time.Hour), "other"
	for on, op := range map[string]func() error{
		"DELETE ON usage_seen":   func() error { return keep(reportOfTokens(hours(10), 9)) },
		"INSERT ON usage_seen":   func() error { return keep(reportOfTokens(hours(10), 9)) },
		"UPDATE ON usage_report": func() error { return keep(reportOfTokens(hours(10), 9)) },
		"INSERT ON usage_report": func() error { return keep(reportOfLimit(hours(10))) },
		"INSERT ON usage_entry":  put(other),
		"UPDATE ON usage_entry":  put(grown),
		"INSERT ON usage_room":   put(other),
		"UPDATE ON usage_room":   func() error { return keep(reportOfLimit(hours(10))) },
		"UPDATE ON installation": put(other),
		"UPDATE ON clock_run":    begin,
		"DELETE ON clock_run":    begin,
		"INSERT ON clock_run":    begin,
	} {
		_, err := u.s.w.Exec("CREATE TEMP TRIGGER stop BEFORE " + strings.Replace(on, "ON ", "ON main.", 1) + " BEGIN SELECT RAISE(ROLLBACK, 'the disk'); END")
		must(t, err)
		if err := op(); err == nil || !strings.Contains(err.Error(), "the disk") {
			t.Errorf("%s: %v", on, err)
		}
		_, err = u.s.w.Exec("DROP TRIGGER stop")
		must(t, err)
		if after := dump(t, u.s.w); after != before {
			t.Fatalf("%s: something is kept:\n%s\nbefore:\n%s", on, after, before)
		}
	}
	must(t, keep(reportOfTokens(hours(10), 9), reportOfLimit(hours(10))))
	must(t, put(grown)())
	must(t, begin())
}

func TestAPurgeTakesTheUsageOfOnePerson(t *testing.T) {
	u := ready(t)
	u.SetMembership("p", "bob", 1, usage.Interval{From: usagetest.Monday})
	const private = "a-session-that-only-ann-had"
	must(t, accept(u.s, hours(12), workOf(private, 0, 1)))
	p, err := startAt(u.s, "1", hours(12))
	must(t, err)
	_, err = p.Accept(t.Context(), usage.Source{Person: "bob", Installation: "pc"}, []usage.Record{workOf("s", 0, 2)})
	must(t, err)
	for _, person := range []string{"ann", "bob"} {
		_, err := usage.NewReports(u.s.Usage()).Keep(t.Context(), person, []usage.Report{reportOfTokens(hours(9), 5), reportOfLimit(hours(9)), reportOfLimit(hours(33))})
		must(t, err)
	}
	rows := func(person string) (n [4]int64) {
		t.Helper()
		for i, table := range []string{"usage_report", "usage_seen", "usage_entry", "usage_room"} {
			must(t, u.s.w.Query("SELECT count(*) FROM "+table+" WHERE person = ?", []any{person}, func(r sqlitefile.Row) error { n[i] = r.Int64(0); return nil }))
		}
		return n
	}
	if want := [4]int64{2, 3, 1, 1}; rows("ann") != want || rows("bob") != want {
		t.Fatalf("before: %v and %v", rows("ann"), rows("bob"))
	}
	must(t, u.s.write(t.Context(), true, func(tx changeTx) error { _, err := tx.Purge("ann"); return err }))
	if rows("ann") != [4]int64{} || rows("bob") != [4]int64{2, 3, 1, 1} {
		t.Errorf("after: %v and %v", rows("ann"), rows("bob"))
	}
	must(t, u.s.Close())
	files, err := filepath.Glob(filepath.Join(u.path, "db", "*"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		must(t, err)
		if strings.Contains(string(b), private) {
			t.Errorf("%s still has it", filepath.Base(name))
		}
	}
}

// Whoever asks about one person in many projects does not read all their work for each.
func TestOnePersonInOneProjectHasItsOwnLookup(t *testing.T) {
	q := usage.Question{Person: "ann", May: usage.Filter{Projects: map[string]time.Time{"p": {}, "q": {}}}}
	all := parts("", q)
	if len(all) != 2 || slices.ContainsFunc(all, func(p part) bool { query, _ := p.query(q.In); return query != qEntriesByBoth }) {
		t.Errorf("%+v", all)
	}
}

// An admin of 100 projects asks for a year of one person who works in five of them.
func BenchmarkAYearOfOnePersonInManyProjects(b *testing.B) {
	const projects, people, daily = 100, 10, 12
	o := Options{Kinds: kinds{}, Clock: clockAt(usagetest.Monday.UnixMilli() - 9*day), ReceiptKey: receiptKey, Program: "v1.0.0"}
	path := b.TempDir()
	if _, err := Init(b.Context(), path, o); err != nil {
		b.Fatal(err)
	}
	s, err := Open(b.Context(), path, o)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	want := 0
	if err := s.Usage().WriteProjects(b.Context(), func(tx usage.ProjectTx) error {
		for d := range 365 {
			for n := range people * daily {
				e := usage.Entry{Source: usage.Source{Person: fmt.Sprint("person ", n%people), Installation: "laptop"}, Account: usage.Company, First: hours(24*d + 9), Last: hours(24*d + 10)}
				e.Series = usage.Series{Session: fmt.Sprint(d, " ", n), Service: "claude", Model: "m", Day: hours(24 * d), Run: "1", Project: fmt.Sprint("project ", n/people%5), Repository: "r"}
				e.Sample = usage.Sample{Clock: "c", Server: hours(24 * d)}
				if e.Person == "person 0" {
					want++
				}
				if err := tx.PutEntry(e); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	q := usage.Question{Person: "person 0", In: usage.Period{From: usagetest.Monday, To: hours(24 * 365)}, May: usage.Filter{Projects: map[string]time.Time{}}}
	for i := range projects {
		q.May.Projects[fmt.Sprint("project ", i)] = usagetest.Monday
	}
	for b.Loop() {
		got := 0
		if err := s.Usage().EachEntry(b.Context(), "", q, func(usage.Entry) error { got++; return nil }); err != nil || got != want {
			b.Fatal(got, want, err)
		}
	}
}

// A kind without a column would be lost without a word.
func TestEveryKindOfTokensHasItsColumn(t *testing.T) {
	var want []string
	for _, prefix := range []string{"", "top_"} {
		for _, kind := range usage.Kinds() {
			want = append(want, prefix+string(kind))
		}
	}
	if got := strings.Join(want, ", "); got != tallyColumns {
		t.Errorf("the columns are %s, want %s", tallyColumns, got)
	}
	u := newUsageSite(t)
	for name, tally := range map[string]usage.Tally{"counts": {Counts: usage.Counts{"thoughts": 1}}, "tops": {Tops: usage.Counts{"thoughts": 1}}} {
		if err := u.WriteProjects(t.Context(), func(tx usage.ProjectTx) error { return tx.PutEntry(usage.Entry{Tally: tally}) }); err == nil {
			t.Errorf("%s: an entry with another kind is taken", name)
		}
		if err := u.WriteReports(t.Context(), func(tx usage.ReportTx) error { return tx.PutReport(usage.Kept{Fact: usage.Tokens{Tally: tally}}) }); err == nil {
			t.Errorf("%s: a report with another kind is taken", name)
		}
	}
	if err := u.WriteReports(t.Context(), func(tx usage.ReportTx) error { return tx.PutReport(usage.Kept{}) }); err == nil {
		t.Error("a report about nothing is taken")
	}
}

// A question that ends stops the reading.
func TestAnEndedQuestionReadsNoFurther(t *testing.T) {
	u := ready(t)
	must(t, accept(u.s, hours(12), workOf("a", 0, 1), workOf("b", 0, 1)))
	_, err := usage.NewReports(u.s.Usage()).Keep(t.Context(), "ann", []usage.Report{reportOfTokens(hours(9), 5), reportOfLimit(hours(9))})
	must(t, err)
	q := usage.Question{May: usage.Filter{All: true}, In: usage.Period{From: usagetest.Monday, To: hours(24)}}
	for name, ask := range map[string]func(context.Context, func()) error{
		"entries": func(ctx context.Context, seen func()) error {
			return u.EachEntry(ctx, "", q, func(usage.Entry) error { seen(); return nil })
		},
		"reports": func(ctx context.Context, seen func()) error {
			return u.EachReport(ctx, q, func(usage.Kept) error { seen(); return nil })
		},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		n := 0
		if err := ask(ctx, func() { n++; cancel() }); !errors.Is(err, context.Canceled) || n != 1 {
			t.Errorf("%s: %d were read, %v", name, n, err)
		}
	}
}

// No question reads a whole table, also not behind a foreign key or for a purge.
func TestEveryQuestionAboutUsageHasAnIndex(t *testing.T) {
	u := newUsageSite(t)
	queries := map[string]string{
		"qReportByID": qReportByID, "qReportsByDay": qReportsByDay, "qReportsOf": qReportsOf, "qSeenAfter": qSeenAfter, "qSeenIn": qSeenIn,
		"qSeenStep": qSeenStep, "qSeenStepOf": qSeenStepOf, "qTokens": qTokens, "qTokensOf": qTokensOf, "qNextMember": qNextMember, "qWorksIn": qWorksIn, "qProjectAfter": qProjectAfter, "qProjectAfterOf": qProjectAfterOf, "qWork": qWork, "qNumberOfReport": qNumberOfReport,
		"qSaveReport": qSaveReport, "qForgetSeen": qForgetSeen, "qSaveSeen": qSaveSeen, "qEntryOf": qEntryOf,
		"qEntriesByDay": qEntriesByDay, "qEntriesByPerson": qEntriesByPerson, "qEntriesByProject": qEntriesByProject, "qEntriesByBoth": qEntriesByBoth, "qSaveEntry": qSaveEntry,
		"qRoomOf": qRoomOf, "qRooms": qRooms, "qMoreRoom": qMoreRoom, "qInterval": qInterval, "qLatest": qLatest, "qSetLatest": qSetLatest, "qClock": qClock, "qRun": qRun, "qEndRun": qEndRun, "qDropRun": qDropRun,
		"qForgetRuns": qForgetRuns, "qBeginRun": qBeginRun,
	}
	source, err := os.ReadFile("usage.go")
	must(t, err)
	for _, m := range regexp.MustCompile(`(?m)^\t(q[A-Z]\w*) +=`).FindAllStringSubmatch(string(source), -1) {
		if _, ok := queries[m[1]]; !ok && m[1] != "qEntry" {
			t.Errorf("%s is not checked", m[1])
		}
	}
	queries["cascade"] = "DELETE FROM usage_seen WHERE report = ?"
	for _, table := range register {
		if table.person != "" {
			queries["purge of "+table.name] = "DELETE FROM " + table.name + " WHERE " + table.person + " = ?"
		}
	}
	// What has to be in the plan of a question about many rows.
	wants := map[string]string{
		"qSeenAfter": "usage_seen_person (person>?)", "qSeenIn": "usage_seen_person (person=? AND at>? AND at<?)",
		"qSeenStep": "usage_seen_at ((at,report)>(?,?) AND at<?)", "qSeenStepOf": "usage_seen_person (person=? AND (at,report)>(?,?) AND at<?)",
		"qTokens": "usage_seen_at ((at,report)>(?,?) AND (at,report)<(?,?))", "qTokensOf": "usage_seen_person (person=? AND (at,report)>(?,?) AND (at,report)<(?,?))",
		"qNextMember": "usage_entry_series (person=? AND project=? AND day>? AND day<?)", "qWorksIn": "usage_entry_series (person=? AND project=? AND day>? AND day<?)",
		"qProjectAfter": "usage_entry_project (project>?)", "qProjectAfterOf": "usage_entry_series (person=? AND project>?)",
		"qWork":         "usage_entry_project (project=? AND day=? AND rowid>?)",
		"qReportsByDay": "usage_seen_at (at>? AND at<?)", "qReportsOf": "usage_seen_person (person=? AND at>? AND at<?)",
		"qEntriesByDay": "usage_entry_day (day>? AND day<?)", "qEntriesByPerson": "usage_entry_person (person=? AND day>? AND day<?)",
		"qEntriesByProject": "usage_entry_project (project=? AND day>? AND day<?)", "qEntriesByBoth": "usage_entry_series (person=? AND project=? AND day>? AND day<?)", "qForgetRuns": "clock_run_end (end_at",
	}
	number := regexp.MustCompile(`\?(\d+)`)
	for name, q := range queries {
		args := strings.Count(q, "?")
		if all := number.FindAllStringSubmatch(q, -1); all != nil {
			args = 0
			for _, m := range all {
				n, err := strconv.Atoi(m[1])
				must(t, err)
				args = max(args, n)
			}
		}
		plan := ""
		must(t, u.s.w.Query("EXPLAIN QUERY PLAN "+q, slices.Repeat([]any{nil}, args), func(r sqlitefile.Row) error {
			step := r.Text(3)
			plan += step + "\n"
			if strings.HasPrefix(step, "SCAN json_each") {
				return nil // the short list that the statement brings
			}
			if name == "qRooms" && step == "SCAN usage_room" {
				return nil // An admin sees everybody: one small row for each person.
			}
			if name == "qNextMember" && step == "SCAN who" || name == "qWork" && step == "SCAN (subquery-1)" {
				return nil // one name at a time, and the rows of one step
			}
			if sum := name == "qTokens" || name == "qTokensOf" || name == "qWork"; sum && step == "USE TEMP B-TREE FOR GROUP BY" {
				return nil // It sorts the rows of one step.
			}
			if strings.Contains(step, "SCAN") || strings.Contains(step, "TEMP B-TREE") || strings.Contains(step, "AUTOMATIC") {
				t.Errorf("%s: %s", name, step)
			}
			return nil
		}))
		if !strings.Contains(plan, wants[name]) {
			t.Errorf("%s does not use %s:\n%s", name, wants[name], plan)
		}
	}
}
