package projects_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/projects"
)

const (
	second = time.Second
	minute = time.Minute
	hour   = time.Hour
	web    = "git.example.org/team/web"
	api    = "git.example.org/team/api"
)

var ten = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

// bench is one computer, whose time of day a test can set. The clock of the Cloud is right.
type bench struct {
	*projects.Book
	t     *testing.T
	since time.Duration // since ten o'clock
	set   time.Duration // how far somebody set the time of day
	slept time.Duration
	names int
	terms projects.Terms
	look  projects.Look
}

func repository(project, address string) projects.Repository {
	return projects.Repository{Project: project, Membership: 1, ID: "id of " + address, Address: address, Link: 1}
}

func yes(own []string, list ...projects.Repository) projects.Yes {
	return projects.Yes{Project: list[0].Project, Repositories: list, Own: own}
}

func folder(origin string) *projects.Checkout {
	return &projects.Checkout{Device: 1, File: 2, Remotes: map[string][]string{"origin": {origin, origin}}}
}

// newBench has a yes for project p with own use of every service, and no run yet.
func newBench(t *testing.T) *bench {
	b := &bench{t: t}
	b.terms = projects.Terms{
		SignIn: "cloud", Reports: "reports",
		Rules: usage.Rules{
			Endpoints: []string{"https://usage.example.org"}, Services: []string{"claude", "codex", "antigravity"},
			Accounts: []string{"claude:ours"}, Others: []string{"claude:theirs"},
		},
		Personal: map[string]string{"claude": "1", "codex": "1", "antigravity": "1"},
		Yes:      []projects.Yes{yes([]string{"claude", "codex", "antigravity"}, repository("p", web))},
	}
	b.look = projects.Look{SignIn: "cloud", Repositories: []projects.Repository{repository("p", web)}, Clock: "c"}
	b.Book = projects.Open(projects.Kept{}, b.now())
	b.Use(b.terms)
	return b
}

func (b *bench) now() projects.Moment {
	return projects.Moment{Boot: "boot", Wall: ten.Add(b.since + b.set), Elapsed: 5*hour + b.since, Awake: 5*hour + b.since - b.slept}
}

func (b *bench) wall() time.Time { return b.now().Wall }

// looks asks the Cloud, whose answer takes a fifth of a second. The run begins after it.
func (b *bench) looks() {
	b.names++
	b.look.Asked = b.now()
	b.since += 100 * time.Millisecond
	b.look.Server = ten.Add(b.since)
	b.since += 100 * time.Millisecond
	b.look.Answered = b.now()
	b.Look(b.look, fmt.Sprint("run ", b.names))
}

// begin starts a session in the repository of p.
func (b *bench) begin(id, service string) {
	b.Reserve(id, service, service == "claude", b.now())
	b.Confirm(id, folder(web), folder(web))
}

func (b *bench) take(id string, points ...projects.Point) []projects.Record {
	return b.Take(id, projects.Message{Arrived: b.now(), Points: points}, b.now())
}

// running says whether the run is still the one of that number.
func (b *bench) running(n int) bool {
	run, ok := b.Running()
	return ok && run.Name == fmt.Sprint("run ", n)
}

// counted checks the totals of the records, and the only reason for which one was left out.
func (b *bench) counted(got []projects.Record, want string, lost projects.Reason) {
	b.t.Helper()
	text := ""
	for _, r := range got {
		text += fmt.Sprintf("%s %s %d %v; ", r.Project, r.Account, r.Counts[usage.KindTotal], r.Complete)
	}
	reasons := b.Lost()
	if text != want || lost == "" && len(reasons) != 0 || lost != "" && (len(reasons) != 1 || reasons[lost] == 0) {
		b.t.Errorf("counted %q and lost %v, want %q and %q", text, reasons, want, lost)
	}
}

func total(n int64) projects.Counts { return projects.Counts{usage.KindTotal: n} }

func delta(account string, n int64, start time.Time) projects.Point {
	return projects.Point{Account: account, Counts: total(n), Start: start}
}

// counter is a running total as the tracker reads it: the high mark stays.
type counter struct {
	start  time.Time
	high   int64
	before *projects.Before
}

func (c *counter) reads(n int64, end time.Time, arrived projects.Moment) projects.Point {
	p := projects.Point{Shape: projects.Total, Start: c.start, Counts: total(n - c.high), Before: c.before}
	if n >= c.high {
		c.high, c.before = n, &projects.Before{Start: c.start, End: end, Arrived: arrived}
	}
	return p
}
