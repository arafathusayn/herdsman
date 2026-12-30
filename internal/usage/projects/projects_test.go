package projects_test

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/projects"
)

// Each change of what counts ends the run, and the next one begins at zero.
func TestWhatEndsARun(t *testing.T) {
	use := func(change func(*projects.Terms)) func(*bench) {
		return func(b *bench) { change(&b.terms); b.Use(b.terms) }
	}
	move := func(change func(*projects.Repository)) func(*bench) {
		return func(b *bench) {
			b.look.Repositories = slices.Clone(b.look.Repositories)
			change(&b.look.Repositories[0])
			b.looks()
		}
	}
	other := repository("q", api)
	for name, c := range map[string]struct {
		change func(*bench)
		goesOn bool
	}{
		"nothing": {func(*bench) {}, true},
		"the same in another order": {use(func(t *projects.Terms) {
			t.Services = []string{"codex", "antigravity", "claude", "codex"}
		}), true},
		"a look that is the same": {(*bench).looks, true},
		"a project on":            {use(func(t *projects.Terms) { t.Yes = append(slices.Clone(t.Yes), yes(nil, other)) }), false},
		"a project off":           {use(func(t *projects.Terms) { t.Yes = nil }), false},
		"a covered repository": {use(func(t *projects.Terms) {
			t.Yes = []projects.Yes{yes(t.Yes[0].Own, repository("p", web), repository("p", api))}
		}), false},
		"own use covered": {use(func(t *projects.Terms) { t.Yes = []projects.Yes{yes(nil, repository("p", web))} }), false},
		"a personal yes": {use(func(t *projects.Terms) {
			t.Personal = map[string]string{"claude": "2", "codex": "1", "antigravity": "1"}
		}), false},
		"the sign-in at the Cloud": {use(func(t *projects.Terms) { t.SignIn = "another" }), false},
		"it ran out":               {use(func(t *projects.Terms) { t.SignIn = "" }), false},
		"the sign-in for reports":  {use(func(t *projects.Terms) { t.Reports = "another" }), false},
		"an account":               {use(func(t *projects.Terms) { t.Accounts = nil }), false},
		"an account of others":     {use(func(t *projects.Terms) { t.Others = nil }), false},
		"an address":               {use(func(t *projects.Terms) { t.Endpoints = nil }), false},
		"a service, or a pause":    {use(func(t *projects.Terms) { t.Services = nil }), false},
		"a link":                   {move(func(r *projects.Repository) { r.Link++ }), false},
		"a membership":             {move(func(r *projects.Repository) { r.Membership++ }), false},
		"a move":                   {move(func(r *projects.Repository) { r.Project = "q" }), false},
		"another repository there": {func(b *bench) { b.look.Repositories = append(b.look.Repositories, other); b.looks() }, false},
		"the Cloud's clock":        {func(b *bench) { b.look.Clock = "d"; b.looks() }, false},
		"a look before a day":      {func(b *bench) { b.since += 24*hour - 2*minute; b.looks() }, true},
		"a look after a day":       {func(b *bench) { b.since += 24 * hour; b.looks() }, false},
		"a day without a look":     {func(b *bench) { b.since += 31*24*hour - 2*minute; b.See(b.now()) }, true},
		"31 days":                  {func(b *bench) { b.since += 31*24*hour + 1; b.See(b.now()) }, false},
		"a sleep":                  {func(b *bench) { b.since += minute; b.slept += second + 1; b.See(b.now()) }, false},
		"a clock set back":         {func(b *bench) { b.since += minute; b.set = -second - 1; b.See(b.now()) }, false},
		"a clock set forward":      {func(b *bench) { b.since += minute; b.set = second + 1; b.See(b.now()) }, false},
		"a second, and no more":    {func(b *bench) { b.since += minute; b.set = second; b.See(b.now()) }, true},
		"many small steps": {func(b *bench) {
			for range 3 {
				b.since += minute
				b.set -= 400 * time.Millisecond
				b.See(b.now())
			}
		}, false},
		"no clock":               {func(b *bench) { b.See(projects.Moment{}) }, false},
		"a deleted record":       {func(b *bench) { b.End() }, false},
		"the daemon":             {func(b *bench) { b.Book = projects.Open(b.Kept(), b.now()) }, false},
		"another sign-in's look": {func(b *bench) { b.look.SignIn, b.look.Repositories = "another", nil; b.looks() }, true},
	} {
		b := newBench(t)
		b.looks()
		b.begin("s", "claude")
		b.since += minute
		if got := b.take("s", delta("ours", 100, b.wall().Add(-second))); len(got) != 1 {
			t.Fatalf("%s: nothing counts before it", name)
		}
		c.change(b)
		if b.running(1) != c.goesOn {
			t.Errorf("%s: the run goes on: %v", name, b.running(1))
		}
	}
}

func TestVerdicts(t *testing.T) {
	for _, c := range []struct {
		run, clock string
		verdict    projects.Verdict
		goesOn     bool
	}{
		{"run 1", "c", projects.Accepted, true},
		{"run 1", "c", projects.Unreadable, true},
		{"run 1", "c", projects.Late, true},
		{"run 1", "c", "", true},
		{"run 1", "c", "new word", true},
		{"run 1", "c", projects.Outside, false},
		{"run 1", "c", projects.Ahead, false},
		{"run 1", "c", projects.Stale, false},
		{"run 0", "c", projects.Outside, true},
		{"run 0", "c", projects.Ahead, true},
		{"run 0", "c", projects.Stale, false},
		{"run 0", "b", projects.Stale, true},
	} {
		b := newBench(t)
		b.looks()
		b.Answer(projects.Record{Run: c.run, Sample: projects.Sample{Clock: c.clock}}, c.verdict)
		if b.running(1) != c.goesOn {
			t.Errorf("%+v: the run goes on: %v", c, b.running(1))
		}
	}
}

func TestWhatIsASample(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*projects.Look)
		took   time.Duration // 0 is none
	}{
		"rounded up":            {func(l *projects.Look) { l.Answered.Elapsed += 1; l.Answered.Awake += 1 }, 201 * time.Millisecond},
		"a minute":              {func(l *projects.Look) { l.Asked = earlier(l.Answered, minute) }, minute},
		"over a minute":         {func(l *projects.Look) { l.Asked = earlier(l.Answered, minute+1) }, 0},
		"a clock set meanwhile": {func(l *projects.Look) { l.Asked.Wall = l.Asked.Wall.Add(-2 * second) }, 0},
		"no clock before":       {func(l *projects.Look) { l.Asked = projects.Moment{} }, 0},
		"no clock after":        {func(l *projects.Look) { l.Answered = projects.Moment{} }, 0},
		"no time":               {func(l *projects.Look) { l.Server = time.Time{} }, 0},
		"a part of a milli":     {func(l *projects.Look) { l.Server = l.Server.Add(1) }, 0},
		"no name of its clock":  {func(l *projects.Look) { l.Clock = "" }, 0},
		"another sign-in":       {func(l *projects.Look) { l.SignIn = "another" }, 0},
	} {
		b := newBench(t)
		b.since += 2 * minute
		b.look.Asked, b.look.Answered, b.look.Server = b.now(), earlier(b.now(), -200*time.Millisecond), b.wall()
		c.change(&b.look)
		b.Look(b.look, "run 1")
		if run, ok := b.Running(); ok != (c.took > 0) || run.Sample.Took != c.took {
			t.Errorf("%s: %v, %v", name, run.Sample, ok)
		}
	}
	b := newBench(t)
	b.terms.Yes = nil
	b.Use(b.terms)
	if b.looks(); b.running(1) {
		t.Error("a run began before any yes")
	}
}

func earlier(m projects.Moment, by time.Duration) projects.Moment {
	m.Wall, m.Elapsed, m.Awake = m.Wall.Add(-by), m.Elapsed-by, m.Awake-by
	return m
}

// 100 was counted and deleted. Neither it nor the next look brings it back.
func TestWhatWasDeletedDoesNotComeBack(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "claude")
	b.since += minute
	first := b.take("s", delta("ours", 100, b.wall().Add(-second)))
	b.End()
	b.looks()
	b.since += minute
	next := b.take("s", delta("ours", 30, b.wall().Add(-second)))
	b.counted(append(first, next...), "p company 100 true; p company 30 true; ", "")
	if first[0].Run == next[0].Run || first[0].Session != next[0].Session {
		t.Errorf("%+v and %+v", first[0], next[0])
	}
}

// The person switches the project off and on. Work of the time between has no record, also
// when it is in a running total that arrives later.
func TestOffAndOnInOneSession(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "codex")
	on := b.terms.Yes
	c := &counter{start: b.wall()}
	step := func(n int64) []projects.Record {
		b.since += minute
		return b.take("s", c.reads(n, b.wall(), b.now()))
	}
	b.counted(step(100), "p personal 100 true; ", "")
	b.terms.Yes = nil
	b.Use(b.terms)
	b.counted(step(140), "", projects.NoYes)
	b.terms.Yes = on
	b.Use(b.terms)
	b.looks()
	if got := step(150); len(got) != 0 || b.Lost()[projects.BeforeRun] != 1 {
		t.Errorf("%v, %v", got, b.Lost())
	}
	if got := step(170); len(got) != 1 || got[0].Counts[usage.KindTotal] != 20 || got[0].Run != "run 2" {
		t.Errorf("%v", got)
	}
}

func TestWhoseWorkItIs(t *testing.T) {
	without := func(change func(*projects.Terms)) func(*bench) {
		return func(b *bench) { change(&b.terms) }
	}
	noPersonal := without(func(t *projects.Terms) { t.Personal = nil })
	notCovered := without(func(t *projects.Terms) { t.Yes = []projects.Yes{yes([]string{"codex"}, repository("p", web))} })
	for _, c := range []struct {
		name, service, account string
		change                 func(*bench)
		want                   string
		lost                   projects.Reason
	}{
		{"a company account", "claude", "ours", nil, "p company 7 true; ", ""},
		{"a company account needs no personal yes", "claude", "ours", noPersonal, "p company 7 true; ", ""},
		{"an account of another organisation", "claude", "theirs", nil, "", projects.OtherOrganisation},
		{"one of two organisations", "claude", "ours", without(func(t *projects.Terms) { t.Others = []string{"claude:ours"} }), "", projects.OtherOrganisation},
		{"no account", "claude", "", nil, "", projects.NoAccount},
		{"own", "claude", "mine", nil, "p personal 7 true; ", ""},
		{"own without a personal yes", "claude", "mine", noPersonal, "", projects.OwnWithoutYes},
		{"own that is not covered", "claude", "mine", notCovered, "", projects.OwnWithoutYes},
		{"a tool without accounts", "codex", "", nil, "p personal 7 true; ", ""},
		{"the same without a personal yes", "codex", "", noPersonal, "", projects.OwnWithoutYes},
	} {
		b := newBench(t)
		if c.change != nil {
			c.change(b)
			b.Use(b.terms)
		}
		b.looks()
		b.begin("s", c.service)
		b.since += minute
		t.Log(c.name)
		b.counted(b.take("s", delta(c.account, 7, b.wall().Add(-second))), c.want, c.lost)
	}
}

// The kind of account is in the id of the session, or the Cloud would set both aside.
func TestTwoAccountsInOneSession(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "claude")
	b.since += minute
	start := b.wall().Add(-second)
	got := b.take("s", delta("ours", 20, start), delta("mine", 10, start), delta("mine too", 1, start), delta("theirs", 99, start))
	if len(got) != 2 || got[0].Session == got[1].Session || got[0].Counts[usage.KindTotal]+got[1].Counts[usage.KindTotal] != 31 || !got[0].Complete || !got[1].Complete {
		t.Fatalf("%+v", got)
	}
	for _, r := range got {
		if own := r.Account == projects.Own; own != (r.Personal == "1") || own != (len(r.Accounts) == 2) {
			t.Errorf("%+v", r)
		}
	}
	// Nobody knows whose this is, so both have a gap, and nothing else is in the numbers.
	got = b.take("s", delta("", 5, start))
	if len(got) != 2 || got[0].Complete || got[1].Complete || got[0].Counts[usage.KindTotal]+got[1].Counts[usage.KindTotal] != 31 {
		t.Errorf("%+v", got)
	}
}

func TestACompanyAccountNeverBecomesOwnInASession(t *testing.T) {
	b := newBench(t)
	b.begin("old", "claude")
	b.terms.Accounts, b.terms.Others = nil, nil
	b.Use(b.terms)
	b.looks()
	b.begin("new", "claude")
	b.since += minute
	for _, account := range []string{"ours", "theirs"} {
		if got := b.take("old", delta(account, 7, b.wall().Add(-second))); len(got) != 0 {
			t.Errorf("%s: %+v", account, got)
		}
	}
	b.counted(b.take("new", delta("ours", 7, b.wall().Add(-second))), "p personal 7 true; ", projects.OtherOrganisation)
}

func TestLostNumbers(t *testing.T) {
	for _, c := range []struct {
		name         string
		lost         func(*bench) projects.Point
		reason       projects.Reason
		there, later bool // whether the series is complete, when it is there already and when it begins later
	}{
		{"one that nobody can tell", func(b *bench) projects.Point { return projects.Point{Account: "ours", Lost: true} }, projects.Unclear, false, false},
		{"one that went back", func(b *bench) projects.Point { return delta("ours", -1, b.wall()) }, projects.WentBack, false, false},
		{"one without a time", func(b *bench) projects.Point { return delta("ours", 9, time.Time{}) }, projects.NoTime, false, false},
		{"one from before the run", func(b *bench) projects.Point { return delta("ours", 9, ten) }, projects.BeforeRun, false, true},
		{"one of another organisation", func(b *bench) projects.Point { return delta("theirs", 9, ten) }, projects.OtherOrganisation, true, true},
	} {
		for _, first := range []bool{true, false} {
			b := newBench(t)
			b.begin("s", "claude")
			b.looks()
			b.since += minute
			if first {
				b.take("s", delta("ours", 1, b.wall().Add(-second)))
			}
			b.take("s", c.lost(b))
			got := b.take("s", delta("ours", 1, b.wall().Add(-second)))
			want := c.later
			if first {
				want = c.there
			}
			if len(got) != 1 || got[0].Complete != want || b.Lost()[c.reason] != 1 || len(b.Lost()) != 1 {
				t.Errorf("%s, after a series %v: %+v, %v", c.name, first, got, b.Lost())
			}
		}
	}
}

// All numbers of a point stand or fall together.
func TestASumThatIsTooLarge(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "claude")
	b.since += minute
	point := func(input, all int64) projects.Point {
		p := delta("ours", all, b.wall().Add(-second))
		p.Counts[usage.KindInput] = input
		return p
	}
	b.take("s", point(1, math.MaxInt64-1))
	got := b.take("s", point(1, 2))
	if len(got) != 1 || got[0].Complete || fmt.Sprint(got[0].Counts) != fmt.Sprintf("map[input:1 total:%d]", int64(math.MaxInt64-1)) || b.Lost()[projects.TooLarge] != 1 {
		t.Errorf("%+v, %v", got, b.Lost())
	}
	if got = b.take("s", point(0, 1)); len(got) != 1 || got[0].Counts[usage.KindTotal] != math.MaxInt64 {
		t.Errorf("%+v", got)
	}
}

func TestAccountsOfARecordAreAllKnown(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "claude")
	b.since += minute
	var got []projects.Record
	for i := range 257 {
		got = b.take("s", delta(fmt.Sprint("mine ", i), 1, b.wall().Add(-second)))
	}
	b.counted(got, "p personal 256 false; ", projects.TooManyAccounts)
	if len(got[0].Accounts) != 256 {
		t.Errorf("%d accounts", len(got[0].Accounts))
	}
}

// What was given out does not change, and what is given in is not kept.
func TestRecordsAreCopies(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "claude")
	b.since += minute
	point := delta("ours", 5, b.wall().Add(-second))
	first := b.take("s", point)
	point.Counts[usage.KindTotal] = 6
	second := b.take("s", point)
	b.counted(append(first, second...), "p company 5 true; p company 11 true; ", "")
	b.Close("s")
	b.counted(b.take("s", point), "", projects.NotConfirmed)
}

// While Git gives no answer, a number that is not meant to be counted leaves no gap, or
// others would see that there is another account or a no.
func TestExcludedWorkLeavesNoGap(t *testing.T) {
	for _, c := range []struct {
		name, account string
		complete      bool
		lost          projects.Reason
	}{
		{"another organisation", "theirs", true, projects.OtherOrganisation},
		{"own use without a yes", "mine", true, projects.OwnWithoutYes},
		{"a company account", "ours", false, projects.NotChecked},
		{"no account", "", false, projects.NoAccount},
	} {
		for _, stopped := range []bool{false, true} {
			for _, first := range []bool{true, false} { // The series is there already, or begins later.
				b := newBench(t)
				b.terms.Personal = nil
				b.Use(b.terms)
				b.looks()
				b.begin("s", "claude")
				b.since += minute
				point := func(account string) projects.Point { return delta(account, 7, b.wall().Add(-second)) }
				if first {
					b.take("s", point("ours"))
				}
				lost := c.lost
				if b.Check("s", nil); stopped {
					if b.Check("s", folder(api)); lost == projects.NotChecked {
						lost = projects.RemotesChanged
					}
				}
				got := b.take("s", point(c.account))
				if (len(got) == 0) != (c.complete || !first) || b.Lost()[lost] != 1 {
					t.Errorf("%s, stopped %v, first %v: %+v, %v", c.name, stopped, first, got, b.Lost())
				}
				if stopped {
					continue
				}
				b.Check("s", folder(web))
				if got = b.take("s", point("ours")); len(got) != 1 || got[0].Complete != c.complete {
					t.Errorf("%s, first %v, after it: %+v", c.name, first, got)
				}
			}
		}
	}
}

// What arrives while Git gives no answer is left out. What was done then and arrives after
// the same answer came again counts.
func TestWorkWhileGitGaveNoAnswer(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "codex")
	b.since += minute
	b.Check("s", nil)
	during := delta("", 7, b.wall())
	b.since += minute
	b.Check("s", folder(web))
	b.counted(b.take("s", during), "p personal 7 true; ", "")
}
