package projects_test

import (
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/projects"
)

// The run begins at 0.2 seconds after ten, and the session of each case at one minute past,
// or at a minute before ten.
func TestTheTimeOfANumber(t *testing.T) {
	at := func(d time.Duration) time.Time { return ten.Add(d) }
	const begun = 200 * time.Millisecond
	read := func(start, end, arrived time.Duration) *projects.Before {
		return &projects.Before{Start: at(start), End: at(end), Arrived: projects.Moment{Wall: at(arrived)}}
	}
	running := func(start time.Duration, before *projects.Before) projects.Point {
		return projects.Point{Shape: projects.Total, Start: at(start), Counts: total(5), Before: before}
	}
	call := projects.Point{Shape: projects.Call, Counts: total(5)}
	for _, c := range []struct {
		name        string
		early       bool // the session began before the run
		point       projects.Point
		first, last time.Duration
		lost        projects.Reason
	}{
		{"a difference", false, delta("", 5, at(2*minute)), 2*minute - second - begun, 5*minute - begun, ""},
		{"a difference without a start", false, delta("", 5, time.Time{}), 0, 0, projects.NoTime},
		{"a difference from before the session", false, delta("", 5, at(minute-1)), 0, 0, projects.BeforeSession},
		{"a difference as old as the session", false, delta("", 5, at(minute)), minute - begun, 5*minute - begun, ""},
		{"a difference from before the run", true, delta("", 5, at(begun)), 0, 0, projects.BeforeRun},
		{"one by a part of a millisecond", true, delta("", 5, at(begun+second-1)), 0, 0, projects.BeforeRun},
		{"one that is just after it", true, delta("", 5, at(begun+second)), 0, 5*minute - begun, ""},
		{"a difference that began after its arrival", false, delta("", 5, at(5*minute+second+1)), 0, 0, projects.AfterArrival},
		{"a new total", false, running(2*minute, nil), 2*minute - second - begun, 5*minute - begun, ""},
		{"a new total from before the session", false, running(0, nil), 0, 0, projects.BeforeSession},
		{"a total that goes on", true, running(-minute, read(-minute, 3*minute, 4*minute)), 3*minute - second - begun, 5*minute - begun, ""},
		{"a total that goes on from before the run", true, running(-minute, read(-minute, -second, 4*minute)), 0, 0, projects.BeforeRun},
		{"a total after one that was read in its future", false, running(2*minute, read(2*minute, 4*minute, 4*minute-1)), 0, 0, projects.NoTime},
		{"a total that began again", false, running(4*minute, read(2*minute, 3*minute, 3*minute)), 4*minute - second - begun, 5*minute - begun, ""},
		{"a call", false, call, minute - begun, 5*minute - begun, ""},
		{"a call of a session from before the run", true, call, 0, 0, projects.BeforeRun},
	} {
		b := newBench(t)
		b.since = -minute
		b.Book = projects.Open(projects.Kept{}, b.now())
		b.Use(b.terms)
		if c.early {
			b.begin("s", "codex")
		}
		b.since = 0
		b.looks()
		if !c.early {
			b.since = minute
			b.begin("s", "codex")
		}
		b.since = 5 * minute
		got := b.take("s", c.point)
		if c.lost != "" {
			if len(got) != 0 || b.Lost()[c.lost] != 1 {
				t.Errorf("%s: %+v, %v", c.name, got, b.Lost())
			}
			continue
		}
		if len(got) != 1 || got[0].First != c.first.Truncate(time.Millisecond) || got[0].Last != c.last.Truncate(time.Millisecond) {
			t.Errorf("%s: %+v, %v, want %v to %v", c.name, got, b.Lost(), c.first, c.last)
		}
	}
}

// A counter that was read at 09:00 arrives at 09:10. The repository moved at 09:05, and the
// next reading has work from before that. Its time begins at 09:00 and not at 09:10.
func TestADelayedReadingOverAMove(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "codex")
	c := &counter{start: b.wall()}
	b.since += minute
	b.take("s", c.reads(100, b.wall(), b.now()))
	late := b.wall() // Read here, and it arrives after the move.
	b.since += 5 * minute
	b.look.Repositories = []projects.Repository{repository("q", web)}
	b.terms.Yes = append(b.terms.Yes, yes([]string{"codex"}, repository("q", web)))
	b.Use(b.terms)
	b.looks()
	b.since += 5 * minute
	if got := b.take("s", c.reads(120, late, b.now())); len(got) != 0 {
		t.Errorf("work of before the move: %+v", got)
	}
	b.since += minute
	if got := b.take("s", c.reads(150, b.wall(), b.now())); len(got) != 0 {
		t.Errorf("work from both sides of the move: %+v", got)
	}
	b.since += minute
	b.counted(b.take("s", c.reads(170, b.wall(), b.now())), "q personal 20 true; ", projects.BeforeRun)
}

// 100, 80, 100, 130 is 130.
func TestACounterThatGoesBack(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "codex")
	c := &counter{start: b.wall()}
	var got []projects.Record
	for _, n := range []int64{100, 80, 100, 130} {
		b.since += minute
		got = append(got, b.take("s", c.reads(n, b.wall(), b.now()))...)
	}
	b.counted(got, "p personal 100 true; p personal 100 false; p personal 130 false; ", projects.WentBack)
}

// The last check is at 10:00. The tool works from 10:03 to 10:04. The clock is set back to
// 10:01, and then the person says yes and the Cloud answers. The work arrives when the
// clock shows 10:05 for the second time.
func TestTheClockWasSetBack(t *testing.T) {
	for _, restart := range []bool{false, true} {
		b := newBench(t)
		terms := b.terms
		b.terms.Yes = nil
		b.Use(b.terms)
		b.begin("old", "codex")
		b.See(b.now())
		b.since = 3 * minute
		old := delta("", 40, b.wall())
		b.since, b.set = 4*minute, -3*minute
		if restart {
			b.Book = projects.Open(b.Kept(), b.now())
			b.Check("old", folder(web))
		}
		b.terms = terms
		b.Use(b.terms)
		b.looks()
		b.begin("new", "codex")
		b.since += 4 * minute
		b.counted(b.take("old", old), "", projects.SetBack)
		b.since += minute
		b.take("old", delta("", 1, b.wall().Add(-second)))
		b.counted(b.take("new", delta("", 7, b.wall().Add(-second))), "p personal 7 true; ", projects.SetBack)
	}
}

func TestAClockThatCannotBeCompared(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*projects.Moment)
		counts bool
	}{
		"the same boot":         {func(*projects.Moment) {}, true},
		"set forward":           {func(m *projects.Moment) { m.Wall = m.Wall.Add(hour) }, true},
		"another boot":          {func(m *projects.Moment) { m.Boot = "another" }, false},
		"elapsed time is less":  {func(m *projects.Moment) { m.Elapsed = 0 }, false},
		"set back while it was": {func(m *projects.Moment) { m.Wall = m.Wall.Add(-hour) }, false},
	} {
		b := newBench(t)
		b.begin("s", "codex")
		b.since += minute
		now := b.now()
		c.change(&now)
		b.Book = projects.Open(b.Kept(), now)
		b.Use(b.terms)
		if why := b.Why("s"); (why == projects.SetBack) == c.counts {
			t.Errorf("%s: %q", name, why)
		}
	}
	// A clock that cannot be read once says nothing about what was before.
	b := newBench(t)
	b.begin("s", "codex")
	b.See(projects.Moment{})
	if b.looks(); b.Why("s") != "" {
		t.Errorf("after one bad reading: %q", b.Why("s"))
	}
	// Without the moment of its reservation, nobody can say what is from before it.
	b.Reserve("blind", "codex", false, projects.Moment{})
	b.Confirm("blind", folder(web), folder(web))
	b.looks()
	b.since += minute
	b.counted(b.take("blind", delta("", 7, b.wall().Add(-second))), "", projects.BeforeRun)
}

// A day is one of the Cloud. This computer thinks that it is an hour later.
func TestMidnight(t *testing.T) {
	b := newBench(t)
	b.set = hour
	b.Book = projects.Open(projects.Kept{}, b.now())
	b.Use(b.terms)
	b.since = 13 * hour
	b.looks()
	b.begin("s", "codex")
	b.begin("a", "antigravity")
	c := &counter{start: b.wall()}
	call := projects.Point{Shape: projects.Call, Counts: total(3)}
	b.since = 14*hour - 1
	got := b.take("s", c.reads(100, b.wall(), b.now()))
	got = append(got, b.take("a", call)...)
	b.since = 14*hour + minute
	got = append(got, b.take("s", c.reads(130, b.wall(), b.now()))...)
	got = append(got, b.take("a", call)...)
	b.since += minute
	got = append(got, b.take("s", c.reads(150, b.wall(), b.now()))...)
	b.counted(got, "p personal 100 true; p personal 3 true; p personal 100 false; p personal 3 false; p personal 20 false; ", projects.Midnight)
	if got[0].Day != "2026-12-28" || got[4].Day != "2026-12-29" || got[0].Run != got[4].Run || got[0].Session != got[4].Session {
		t.Errorf("%+v and %+v", got[0], got[4])
	}
}

// Work over midnight is missing on both days, and on no day after them.
func TestAGapOverMidnight(t *testing.T) {
	b := newBench(t)
	b.since = 13*hour + 59*minute
	b.looks()
	b.begin("s", "codex")
	over := delta("", 7, b.wall())
	b.since += 2 * minute
	b.take("s", over)
	b.counted(b.take("s", delta("", 1, b.wall().Add(-second))), "p personal 1 false; ", projects.Midnight)
	b.since += 24 * hour
	b.counted(b.take("s", delta("", 1, b.wall().Add(-second))), "p personal 1 true; ", projects.Midnight)
	// After a loss that can be of any time, one over midnight does not end the gap.
	b.take("s", projects.Point{Lost: true})
	over = delta("", 7, b.wall())
	b.since += 24 * hour
	b.take("s", over)
	b.since += 24 * hour
	if got := b.take("s", delta("", 1, b.wall().Add(-second))); len(got) != 1 || got[0].Complete {
		t.Errorf("%+v", got)
	}
}

// Two calls end before the yes, and their lines arrive after it. The last line is no
// evidence of when a call began.
func TestCallsFromBeforeAYes(t *testing.T) {
	b := newBench(t)
	b.begin("s", "antigravity")
	call := projects.Point{Shape: projects.Call, Counts: total(3)}
	b.looks()
	b.since += minute
	b.take("s", call)
	b.since += minute
	b.counted(b.take("s", call), "", projects.BeforeRun)
}

// What the tool says before the start is confirmed waits, and keeps the time at which it
// came.
func TestAMessageThatWaitedForTheConfirmation(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.Reserve("s", "codex", false, b.now())
	b.since += minute
	waited := projects.Message{Arrived: b.now(), Points: []projects.Point{delta("", 7, b.wall().Add(-second))}}
	b.since += minute
	b.Confirm("s", folder(web), folder(web))
	got := b.Take("s", waited, b.now())
	if b.counted(got, "p personal 7 true; ", ""); got[0].Last != minute {
		t.Errorf("it came at %v", got[0].Last)
	}
	b.End()
	b.looks()
	b.counted(b.Take("s", waited, b.now()), "", projects.BeforeRun)
}

// The time of day is 0.9 seconds ahead when the work begins and 0.9 seconds behind when it
// arrives. Each is even with the start of the run, and the two are not with each other.
func TestTheErrorGoesByTheStartOfTheRun(t *testing.T) {
	b := newBench(t)
	b.begin("s", "codex")
	b.looks()
	b.since += 500 * time.Millisecond
	b.set = 900 * time.Millisecond
	start := b.wall()
	b.since += minute
	b.set = -900 * time.Millisecond
	got := b.take("s", delta("", 7, start))
	if b.counted(got, "p personal 7 true; ", ""); got[0].First != 400*time.Millisecond {
		t.Errorf("the work began at 500ms, and First is %v", got[0].First)
	}
}

// A clock that is a little too slow or too fast ends no session, also after days.
func TestAClockThatDriftsALittle(t *testing.T) {
	for _, drift := range []time.Duration{-300 * time.Millisecond, 300 * time.Millisecond} {
		b := newBench(t)
		b.looks()
		b.begin("s", "codex")
		for range 10 {
			b.since += 24 * hour
			b.set += drift
			b.looks()
			b.since += minute
			start := b.wall()
			b.since += minute
			b.counted(b.take("s", delta("", 7, start)), "p personal 7 true; ", "")
		}
	}
}

// The same for the day: work from just before midnight does not get wholly into the next one.
func TestMidnightOfASessionThatBeganOnTheSlowSide(t *testing.T) {
	b := newBench(t)
	b.since = 13 * hour
	b.looks()
	b.set = -900 * time.Millisecond
	b.begin("s", "codex")
	b.since = 14*hour - 400*time.Millisecond
	b.set = 900 * time.Millisecond // Nobody looks at the clock now.
	start := b.wall()
	b.since += 2 * second
	b.set = -900 * time.Millisecond
	b.counted(b.take("s", delta("", 7, start)), "", projects.Midnight)
}
