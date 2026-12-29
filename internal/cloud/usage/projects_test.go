package usage_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
)

const hour = time.Hour

// cloud is a small Cloud whose clock a test sets. ann is in project p since six in the
// morning, and repository r is linked to it since then.
type cloud struct {
	*usage.Projects
	*memory.Store
	now   time.Time
	err   error
	boots int
}

// jump begins a run of the Cloud's clock, as after a boot.
func (c *cloud) jump(run string) {
	c.boots++
	if err := c.start(usage.ClockReading{Boot: fmt.Sprint(c.boots), Wall: c.now}, run); err != nil {
		panic(err)
	}
}

func (c *cloud) start(now usage.ClockReading, run string) error {
	p, err := usagetest.Start(ctx, c.Store, func() (time.Time, error) { return c.now, c.err }, now, run)
	if err == nil {
		c.Projects = p
	}
	return err
}

func newCloud() *cloud {
	c := &cloud{Store: &memory.Store{}, now: monday.Add(20 * hour)}
	c.jump("c")
	c.SetMembership("p", "ann", 1, usage.Interval{From: monday.Add(6 * hour)})
	c.SetLink("p", "r", 1, usage.Interval{From: monday.Add(6 * hour)})
	return c
}

// work is dated by an answer of the Cloud at midnight that took no time, so its times are
// those of the day.
func work(first, last time.Duration, total int64) usage.Record {
	return usage.Record{
		Series:  usage.Series{Session: "s", Service: "claude", Model: "m", Day: monday, Project: "p", Membership: 1, Repository: "r", Link: 1, Run: "1"},
		Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: total}, Complete: true},
		Sample: usage.Sample{Clock: "c", Server: monday}, First: first, Last: last,
	}
}

// A clock can be wrong by one part in 2,000. startsAt is the first time that surely is
// not before another, and endsBefore the last one that surely is, when the request of the
// sample took so long. latest is the latest that the end of some work can have been.
func startsAt(at time.Duration) time.Duration {
	return milli(sort.Search(int(2*at/time.Millisecond), func(e int) bool { return milli(e)-milli(e)/2000 >= at }))
}

func endsBefore(at, took time.Duration) time.Duration {
	return milli(sort.Search(int(at/time.Millisecond), func(e int) bool { return latest(milli(e), took) >= at }) - 1)
}

func latest(since, took time.Duration) time.Duration {
	shown := int64(since + took + time.Millisecond) // since was rounded down
	most := shown / 1999 * 2000
	if rest := shown % 1999; rest > 0 {
		most += rest + 1
	}
	return up(time.Duration(most) + time.Millisecond)
}

func milli(n int) time.Duration          { return time.Duration(n) * time.Millisecond }
func up(d time.Duration) time.Duration   { return down(d + time.Millisecond - 1) }
func down(d time.Duration) time.Duration { return d.Truncate(time.Millisecond) }

func with(r usage.Record, change func(*usage.Record)) usage.Record { change(&r); return r }

func (c *cloud) send(t testing.TB, from usage.Source, records ...usage.Record) []usage.Verdict {
	t.Helper()
	verdicts, err := c.Accept(ctx, from, records)
	if err != nil {
		t.Fatal(err)
	}
	return verdicts
}

func (c *cloud) want(t testing.TB, want usage.Verdict, r usage.Record) {
	t.Helper()
	if got := c.send(t, mac, r); got[0] != want {
		t.Errorf("%v to %v with %v: %s, want %s", r.First, r.Last, r.Counts, got[0], want)
	}
}

func (c *cloud) total(t testing.TB, project string) int64 {
	t.Helper()
	got, err := usagetest.AskWork(ctx, c.Projects, project, usage.Question{May: all, In: week})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || len(got[0].Tokens) == 0 {
		return 0
	}
	return got[0].Tokens[0].Counts[usage.Total]
}

var (
	mac = usage.Source{Person: "ann", Installation: "mac"}
	pc  = usage.Source{Person: "ann", Installation: "pc"}
)

func TestTheOrderOfRecordsDoesNotMatter(t *testing.T) {
	type sent struct {
		from usage.Source
		usage.Record
	}
	personal := with(work(9*hour, 10*hour, 900), func(r *usage.Record) { r.Account = usage.Personal })
	for _, c := range []struct {
		name string
		all  []sent
		want string
	}{
		{"100, 150, 100 is 150 once", []sent{{mac, work(9*hour, 10*hour, 100)}, {mac, work(9*hour, 11*hour, 150)}, {mac, work(9*hour, 10*hour, 100)}}, "[{p [{ann [{claude company map[total:150] true}] 0}] [{claude company map[total:150] true}]}]"},
		{"two computers are 250", []sent{{mac, work(9*hour, 10*hour, 100)}, {pc, work(9*hour, 11*hour, 150)}, {mac, work(9*hour, 10*hour, 100)}, {pc, work(9*hour, 9*hour, 1)}}, "[{p [{ann [{claude company map[total:250] true}] 0}] [{claude company map[total:250] true}]}]"},
		{"two accounts are set aside", []sent{{mac, work(9*hour, 10*hour, 100)}, {mac, personal}, {mac, work(9*hour, 11*hour, 150)}}, "[{p [{ann [] 1}] []}]"},
		{"refused ones leave no trace", []sent{{mac, work(9*hour, 10*hour, 100)}, {mac, work(5*hour, 11*hour, 150)}, {mac, work(9*hour, 21*hour, 900)}}, "[{p [{ann [{claude company map[total:100] true}] 0}] [{claude company map[total:100] true}]}]"},
		{"two samples in one run are set aside", []sent{{mac, work(9*hour, 10*hour, 100)}, {mac, with(work(9*hour, 10*hour, 100), func(r *usage.Record) { r.Sample.Took = time.Millisecond })}, {mac, work(9*hour, 11*hour, 150)}}, "[{p [{ann [] 1}] []}]"},
		{"two runs are 250", []sent{{mac, work(9*hour, 10*hour, 100)}, {mac, with(work(1*hour, 2*hour, 150), func(r *usage.Record) {
			r.Run, r.Sample.Server = "2", monday.Add(9*hour)
		})}, {mac, work(9*hour, 10*hour, 100)}}, "[{p [{ann [{claude company map[total:250] true}] 0}] [{claude company map[total:250] true}]}]"},
	} {
		for _, order := range permutations(c.all) {
			cloud := newCloud()
			for _, s := range order {
				cloud.send(t, s.from, s.Record)
			}
			got, err := usagetest.AskWork(ctx, cloud.Projects, "", usage.Question{May: all, In: week})
			if err != nil || fmt.Sprint(got) != c.want {
				t.Fatalf("%s: %v, %v, want %s", c.name, got, err, c.want)
			}
		}
	}
}

// The admin of a project sees a series only when all work in it lies in their term. So
// the earliest start of any snapshot counts, in each order.
func TestTheEarliestStartDecidesWhoSeesASeries(t *testing.T) {
	for _, order := range permutations([]usage.Record{work(9*hour, 10*hour, 100), work(8*hour, 10*hour, 100), work(9*hour, 11*hour, 150)}) {
		c := newCloud()
		c.send(t, mac, order...)
		for since, want := range map[time.Duration]int{8*hour - 8*hour/2000 - time.Millisecond: 1, 8*hour - 8*hour/2000: 0} {
			got, err := usagetest.AskWork(ctx, c.Projects, "p", usage.Question{May: usage.Filter{Projects: map[string]time.Time{"p": monday.Add(since)}}, In: week})
			if err != nil || len(got) != want {
				t.Errorf("an admin since %v: %v, %v", since, got, err)
			}
		}
	}
}

// The repository moves at noon, while the computer is offline and does not know it.
func TestAMoveAtNoon(t *testing.T) {
	for _, moved := range []string{"the repository", "the person"} {
		c := newCloud()
		half := usage.Interval{From: monday.Add(6 * hour), To: monday.Add(12 * hour)}
		if moved == "the person" {
			c.SetMembership("p", "ann", 1, half)
		} else {
			c.SetLink("p", "r", 1, half)
		}
		c.SetMembership("q", "ann", 1, usage.Interval{From: monday.Add(12 * hour)})
		c.SetLink("q", "r", 1, usage.Interval{From: monday.Add(12 * hour)})
		c.want(t, usage.Accepted, work(9*hour, endsBefore(12*hour, 0), 100))
		c.want(t, usage.Outside, work(9*hour, endsBefore(12*hour, 0)+time.Millisecond, 101))
		// The same numbers over a longer time are not what was accepted.
		c.want(t, usage.Outside, work(9*hour, 15*hour, 100))
		c.want(t, usage.Outside, work(5*hour, 10*hour, 100))
		c.want(t, usage.Outside, work(9*hour, 15*hour, 150))
		c.want(t, usage.Outside, work(13*hour, 15*hour, 150))
		in := func(r *usage.Record) { r.Project = "q" }
		c.want(t, usage.Outside, with(work(startsAt(12*hour)-time.Millisecond, 15*hour, 50), in))
		c.want(t, usage.Accepted, with(work(startsAt(12*hour), 15*hour, 50), in))
		if p, q := c.total(t, "p"), c.total(t, "q"); p != 100 || q != 50 {
			t.Errorf("%s moved: p has %d and q has %d", moved, p, q)
		}
	}
}

func TestEachGenerationIsAnother(t *testing.T) {
	c := newCloud()
	c.SetMembership("p", "ann", 1, usage.Interval{From: monday.Add(6 * hour), To: monday.Add(10 * hour)})
	c.SetMembership("p", "ann", 2, usage.Interval{From: monday.Add(12 * hour)})
	second := func(r *usage.Record) { r.Membership = 2 }
	c.want(t, usage.Accepted, work(8*hour, 9*hour, 100))
	c.want(t, usage.Outside, work(13*hour, 14*hour, 200))
	c.want(t, usage.Outside, with(work(8*hour, 9*hour, 200), second))
	c.want(t, usage.Accepted, with(work(13*hour, 14*hour, 150), second))
	c.want(t, usage.Outside, with(work(13*hour, 14*hour, 150), func(r *usage.Record) { r.Membership = 3 }))
	c.want(t, usage.Outside, with(work(8*hour, 9*hour, 150), func(r *usage.Record) { r.Link = 2 }))
	c.want(t, usage.Outside, with(work(8*hour, 9*hour, 150), func(r *usage.Record) { r.Project = "secret" }))
	c.want(t, usage.Outside, with(work(8*hour, 9*hour, 150), func(r *usage.Record) { r.Repository = "secret" }))
	if got := c.send(t, usage.Source{Person: "bob", Installation: "mac"}, work(8*hour, 9*hour, 150)); got[0] != usage.Outside {
		t.Errorf("somebody else's membership: %s", got[0])
	}
	if got := c.total(t, "p"); got != 250 {
		t.Errorf("the sum is %d", got)
	}
}

func TestSevenDaysLateAndNoMore(t *testing.T) {
	c := newCloud()
	c.now = monday.Add(latest(10*hour, 0) + 7*24*hour)
	c.want(t, usage.Accepted, work(9*hour, 10*hour, 100))
	c.want(t, usage.Late, work(9*hour, 10*hour-time.Millisecond, 150))
	c.now = c.now.AddDate(0, 1, 0)
	c.want(t, usage.Late, work(9*hour, 11*hour, 150))
	c.want(t, usage.Late, work(9*hour, 11*hour, 100))
	c.want(t, usage.Late, work(8*hour, 10*hour, 100))
	// The first answer got lost. All of this is counted already, and stays.
	c.want(t, usage.Accepted, work(9*hour, 10*hour, 100))
	c.want(t, usage.Accepted, work(9*hour, 9*hour, 60))
	c.SetLink("p", "r", 1, usage.Interval{From: monday, To: monday})
	c.want(t, usage.Accepted, work(9*hour, 10*hour, 100))
	if got := c.total(t, "p"); got != 100 {
		t.Errorf("the sum is %d", got)
	}
}

func TestWorkAfterNowIsRefused(t *testing.T) {
	c := newCloud()
	last := startsAt(20*hour + time.Millisecond)
	c.want(t, usage.Accepted, work(9*hour, last-time.Millisecond, 100))
	c.want(t, usage.Ahead, work(9*hour, last, 150))
}

// At ten the calendar of the computer is five minutes fast, and later it is set right.
// Nothing of that is in a record: two hours and a minute after the answer is after noon.
func TestSettingTheCalendarMovesNoWork(t *testing.T) {
	c := newCloud()
	c.SetLink("p", "r", 1, usage.Interval{From: monday.Add(6 * hour), To: monday.Add(12 * hour)})
	since := func(first, last time.Duration) usage.Record {
		return with(work(first, last, 5), func(r *usage.Record) { r.Sample.Server = monday.Add(10 * hour) })
	}
	c.want(t, usage.Outside, since(2*hour+time.Minute, 2*hour+2*time.Minute))
	c.want(t, usage.Accepted, since(hour, hour+time.Minute))
}

// computer keeps to the rules for a Sample. Its clock runs up to one part in 2,000 too
// fast or too slow, and stands still while it sleeps.
type computer struct {
	now      time.Time // the true time, which it does not know
	mono     time.Duration
	pace     float64
	run      int
	sampled  bool
	sample   usage.Sample
	answered time.Duration
}

func (c *computer) pass(d time.Duration) {
	c.now, c.mono = c.now.Add(d), c.mono+time.Duration(float64(d)*c.pace)
}

// broken is sleep, a restart, or a calendar that was set.
func (c *computer) broken(d time.Duration) { c.now, c.sampled = c.now.Add(d), false }

func (c *computer) ask(there, back time.Duration) {
	asked := c.mono
	c.pass(there)
	c.sample.Clock, c.sample.Server = "c", c.now.Truncate(time.Millisecond)
	c.pass(back)
	c.sample.Took, c.answered = up(c.mono-asked), c.mono
	c.run, c.sampled = c.run+1, true
}

// The work after joining counts at once, however slow the answer was. What is accepted
// was really inside the membership, whatever happens to the computer.
func TestADateIsNeverWrongOnAComputerThatKeepsToTheRules(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	span := func(most time.Duration) time.Duration { return time.Duration(rng.Int64N(int64(most) + 1)) }
	accepted, refused, undated := 0, 0, 0
	for range 5000 {
		c := newCloud()
		joined := monday.Add(8*hour + span(hour)).Truncate(time.Millisecond)
		left := joined.Add(hour + span(4*hour)).Truncate(time.Millisecond)
		c.SetMembership("p", "ann", 1, usage.Interval{From: joined, To: left})
		pc := &computer{now: joined.Add(span(time.Second)), pace: 1 + (rng.Float64()*2-1)/2000}
		pc.ask(0, span(30*time.Second))
		for i := range 12 {
			pc.pass(span(time.Minute))
			first, from := pc.now, pc.mono
			pc.pass(span(20 * time.Minute))
			switch {
			case !pc.sampled:
				undated++
			default:
				r := with(work(down(from-pc.answered), down(pc.mono-pc.answered), 1), func(r *usage.Record) {
					r.Session, r.Run, r.Sample = fmt.Sprint(i), fmt.Sprint(pc.run), pc.sample
				})
				c.now = pc.now
				inside := !first.Before(joined) && pc.now.Before(left)
				switch got := c.send(t, mac, r)[0]; {
				case i == 0 && got != usage.Accepted:
					t.Fatalf("the first work after joining is %s", got)
				case got == usage.Accepted && !inside:
					t.Fatalf("work from %v to %v is accepted in %v to %v", first, pc.now, joined, left)
				case got == usage.Accepted:
					accepted++
				case got == usage.Outside:
					refused++
				default:
					t.Fatalf("work is %s", got)
				}
			}
			switch rng.IntN(4) {
			case 0:
				pc.broken(span(2 * hour))
			case 1:
				pc.ask(span(15*time.Second), span(15*time.Second))
			}
		}
	}
	if accepted == 0 || refused == 0 || undated == 0 {
		t.Errorf("%d accepted, %d refused, %d without a date", accepted, refused, undated)
	}
}

// This is the limit of the rules: a computer that sleeps and goes on with its old sample
// dates its work too early, and nothing in the record shows it.
func TestTheCloudCannotSeeABrokenRun(t *testing.T) {
	c := newCloud()
	c.SetMembership("p", "ann", 1, usage.Interval{From: monday.Add(6 * hour), To: monday.Add(12 * hour)})
	pc := &computer{now: monday.Add(10 * hour), pace: 1}
	pc.ask(0, 0)
	pc.broken(3 * hour)
	c.want(t, usage.Accepted, with(work(0, 0, 5), func(r *usage.Record) { r.Sample = pc.sample }))
}

// A slow answer makes the Cloud careful about the end of an interval, and is no reason to
// refuse work as after now.
func TestASlowAnswer(t *testing.T) {
	c := newCloud()
	c.SetMembership("p", "ann", 1, usage.Interval{From: monday.Add(6 * hour), To: monday.Add(12 * hour)})
	slow := func(r *usage.Record) { r.Sample.Took = time.Minute }
	c.want(t, usage.Outside, with(work(9*hour, endsBefore(12*hour, time.Minute)+time.Millisecond, 100), slow))
	c.want(t, usage.Accepted, with(work(9*hour, endsBefore(12*hour, time.Minute), 100), slow))
	c = newCloud()
	c.want(t, usage.Accepted, with(work(9*hour, 20*hour, 100), slow))
	// Work can have ended up to a minute later than it says, and late is what surely is.
	late := monday.Add(latest(10*hour, time.Minute) + 7*24*hour)
	c.now = late
	c.want(t, usage.Accepted, with(work(9*hour, 10*hour, 100), func(r *usage.Record) { r.Session, r.Sample.Took = "t", time.Minute }))
	c.now = late.Add(1)
	c.want(t, usage.Late, with(work(9*hour, 10*hour, 100), func(r *usage.Record) { r.Session, r.Sample.Took = "u", time.Minute }))
}

// The computer's clock is as slow as it can be, and the whole request was the answer on
// its way back. The true time is the judge: work at the moment of a move is after it, and
// work of exactly seven days ago is not late.
func TestTheSlowestClock(t *testing.T) {
	shows := func(d time.Duration) time.Duration { return d / 2000 * 1999 }
	for _, x := range []struct{ request, elapsed time.Duration }{
		{2 * time.Millisecond, 10 * hour}, {60030 * time.Millisecond, 30 * 24 * hour},
		{2 * time.Millisecond, 10*hour + 998*time.Microsecond}, {60030 * time.Millisecond, 30*24*hour + 998*time.Microsecond}, {0, 0},
		{1000500, 1999999998},
	} {
		// The answer was made in the last part of the millisecond that it names.
		server := monday.Add(6*hour - x.elapsed.Truncate(24*hour))
		at := server.Add(time.Millisecond - 1 + x.request + x.elapsed)
		r := with(work(down(shows(x.elapsed)), down(shows(x.elapsed)), 5), func(r *usage.Record) {
			r.Sample.Server, r.Sample.Took = server, up(shows(x.request))
		})
		c := newCloud()
		c.SetMembership("p", "ann", 1, usage.Interval{From: monday.AddDate(0, -2, 0)})
		c.now = at.Add(7 * 24 * hour)
		c.SetLink("p", "r", 1, usage.Interval{From: monday.AddDate(0, -2, 0), To: at.Truncate(time.Millisecond)})
		c.want(t, usage.Outside, r)
		c.SetLink("p", "r", 1, usage.Interval{From: monday.AddDate(0, -2, 0)})
		c.want(t, usage.Accepted, r)
	}
}

// The computer rounds both times down, so the last work of a day has that day.
func TestTheLastMomentOfADay(t *testing.T) {
	c := newCloud()
	c.now = monday.Add(30 * hour)
	at := 24*hour - time.Millisecond/2
	c.want(t, usage.Accepted, work(down(at), down(at), 5))
	c.want(t, usage.Unreadable, work(down(at), up(at), 5))
	c.want(t, usage.Unreadable, work(at, at, 5))
	if got := c.total(t, "p"); got != 5 {
		t.Errorf("the sum is %d", got)
	}
}

// The Cloud's clock is five minutes slow. At ten by that clock it answers, and at half past
// ten somebody sets it right. The repository moves at noon.
func TestTheCloudsClockIsSetForward(t *testing.T) {
	c := newCloud()
	since := func(clock string, server, first, last time.Duration) usage.Record {
		return with(work(first, last, 5), func(r *usage.Record) { r.Run, r.Sample.Clock, r.Sample.Server = clock, clock, monday.Add(server) })
	}
	slow := func(r *usage.Record) { r.Session, r.Sample.Took = "t", time.Minute }
	kept := with(since("c", 10*hour, 0, 30*time.Minute), slow)
	c.now = monday.Add(10*hour + 30*time.Minute)
	c.want(t, usage.Accepted, kept)
	c.jump("right")
	c.SetLink("p", "r", 1, usage.Interval{From: monday.Add(6 * hour), To: monday.Add(12 * hour)})
	c.now = monday.Add(14 * hour)
	// Truly it is a minute after noon, and by the old sample four minutes before.
	c.want(t, usage.Stale, since("c", 10*hour, hour+56*time.Minute, hour+56*time.Minute))
	c.want(t, usage.Stale, since("c", 10*hour, 0, endsBefore(30*time.Minute, 0)+time.Millisecond))
	c.want(t, usage.Accepted, since("c", 10*hour, 0, endsBefore(30*time.Minute, 0)))
	c.want(t, usage.Accepted, since("right", 11*hour, 0, 10*time.Minute))
	c.want(t, usage.Outside, since("right", 11*hour, 0, hour))
	c.want(t, usage.Stale, since("unknown", 11*hour, 0, 10*time.Minute))
	// What is kept is a repeat, and the same as new work is not.
	c.want(t, usage.Accepted, kept)
	kept.Repository = "other"
	c.want(t, usage.Stale, kept)
}

// Work of ten past twelve is accepted, and then somebody sets the clock back by an hour.
// What happens after that has no date before the work. The person, the repository or both
// change the project, and each alone keeps the work where it was.
func TestTheCloudsClockIsSetBack(t *testing.T) {
	noon := monday.Add(12 * hour)
	since := usage.Interval{From: monday.Add(6 * hour)}
	for _, moved := range []struct {
		name               string
		person, repository bool
	}{{"the person", true, false}, {"the repository", false, true}, {"both", true, true}} {
		t.Run(moved.name, func(t *testing.T) {
			c := newCloud()
			if !moved.person {
				c.SetMembership("q", "ann", 1, since)
			}
			if !moved.repository {
				c.SetLink("q", "r", 1, since)
			}
			c.now = noon.Add(12 * time.Minute)
			at := 12*hour + 10*time.Minute
			c.want(t, usage.Accepted, work(at, at, 100))
			offline := with(work(at, at, 7), func(r *usage.Record) { r.Session = "offline" })
			after := with(work(at+10*time.Minute, at+10*time.Minute, 9), func(r *usage.Record) { r.Session = "after" })
			c.jump("d")

			// At half past eleven by the clock, bob becomes admin and the project changes.
			c.now = noon.Add(-30 * time.Minute)
			term := c.Date(c.now)
			if moved.person {
				date := c.Date(c.now)
				c.SetMembership("p", "ann", 1, usage.Interval{From: since.From, To: date})
				c.SetMembership("q", "ann", 1, usage.Interval{From: date})
			}
			if moved.repository {
				date := c.Date(c.now)
				c.SetLink("p", "r", 1, usage.Interval{From: since.From, To: date})
				c.SetLink("q", "r", 1, usage.Interval{From: date})
			}
			if _, err := c.Accept(ctx, mac, []usage.Record{offline}); !errors.Is(err, usage.ErrClock) {
				t.Errorf("work without a time: %v", err)
			}
			if got, err := c.Sample(ctx); !errors.Is(err, usage.ErrClock) || got != (usage.Sample{}) {
				t.Errorf("a sample without a time: %v, %v", got, err)
			}

			c.now = noon.Add(hour)
			inQ := func(r *usage.Record) { r.Project = "q" }
			c.want(t, usage.Outside, with(offline, inQ))
			c.want(t, usage.Accepted, offline)
			c.want(t, usage.Stale, after)
			c.want(t, usage.Stale, with(after, inQ))
			fresh, err := c.Sample(ctx)
			if err != nil || fresh != (usage.Sample{Clock: "d", Server: c.now}) {
				t.Fatalf("a fresh sample: %v, %v", fresh, err)
			}
			c.now = noon.Add(2 * hour)
			later := with(work(milli(1), hour/2, 50), func(r *usage.Record) { r.Run, r.Sample = "2", fresh })
			c.want(t, usage.Outside, later)
			c.want(t, usage.Accepted, with(later, inQ))

			bob := usage.Filter{Owner: "bob", Projects: map[string]time.Time{"p": term, "q": term}}
			got, err := usagetest.AskWork(ctx, c.Projects, "", usage.Question{May: bob, In: week})
			if err != nil || fmt.Sprint(got) != "[{q [{ann [{claude company map[total:50] true}] 0}] [{claude company map[total:50] true}]}]" {
				t.Errorf("bob sees %v, %v", got, err)
			}
			if got := c.total(t, "p"); got != 107 {
				t.Errorf("a Platform Admin sees %d", got)
			}
		})
	}
}

func TestWhetherARunGoesOn(t *testing.T) {
	begun := usage.ClockReading{Boot: "1", Wall: monday, Elapsed: hour}
	later := func(boot string, wall, elapsed time.Duration) usage.ClockReading {
		return usage.ClockReading{Boot: boot, Wall: monday.Add(wall), Elapsed: elapsed}
	}
	for _, c := range []struct {
		name string
		now  usage.ClockReading
		want bool
	}{
		{"at once", begun, true},
		{"a day later", later("1", 24*hour, 25*hour), true},
		{"half a minute forward", later("1", 24*hour+time.Minute/2, 25*hour), true},
		{"half a minute back", later("1", 24*hour-time.Minute/2, 25*hour), true},
		{"more than half a minute forward", later("1", 24*hour+time.Minute/2+1, 25*hour), false},
		{"more than half a minute back", later("1", 24*hour-time.Minute/2-1, 25*hour), false},
		{"a time of day that looks plausible", later("1", hour, 3*hour), false},
		{"a boot, and all else is the same", later("2", 24*hour, 25*hour), false},
		{"a computer without a clock of its own, after a boot", later("2", 0, hour), false},
		{"an elapsed time that goes back", later("1", -hour/2, hour/2), false},
		{"an unknown boot", later("", 24*hour, 25*hour), false},
		{"the end of all times", usage.ClockReading{Boot: "1", Wall: time.Unix(1<<61, 0), Elapsed: 1<<63 - 1}, false},
		{"the start of all times", usage.ClockReading{Boot: "1", Wall: time.Time{}, Elapsed: 1<<63 - 1}, false},
	} {
		if got := usage.SameRun(begun, c.now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if none := (usage.ClockReading{Wall: monday}); usage.SameRun(none, none) {
		t.Error("a computer that does not name its boot has the same run")
	}
	if none := (usage.ClockReading{Boot: "1", Wall: monday, Elapsed: -1}); usage.SameRun(none, none) {
		t.Error("a computer that cannot tell the elapsed time has the same run")
	}
}

// Corrections of a quarter of a minute each are too small to see. Together they end the run.
func TestSmallCorrectionsAddUp(t *testing.T) {
	c := newCloud()
	start := func(correction, elapsed time.Duration, fresh string) string {
		t.Helper()
		if err := c.start(usage.ClockReading{Boot: "x", Wall: c.now.Add(elapsed + correction), Elapsed: elapsed}, fresh); err != nil {
			t.Fatal(err)
		}
		got, err := c.Sample(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got.Clock
	}
	got := []string{start(0, 0, "0"), start(-15*time.Second, hour, "1"), start(-30*time.Second, 2*hour, "2"), start(-45*time.Second, 3*hour, "3")}
	if fmt.Sprint(got) != "[0 0 0 3]" {
		t.Errorf("the runs are %v", got)
	}
}

func TestANameOfARunIsUsedOnce(t *testing.T) {
	c := newCloud()
	c.jump("d")
	for _, fresh := range []string{"c", "d"} {
		if err := c.start(usage.ClockReading{Boot: "x", Wall: monday}, fresh); err == nil {
			t.Errorf("%q is taken", fresh)
		}
	}
	if got, err := c.Sample(ctx); err != nil || got.Clock != "d" {
		t.Errorf("the run is %v, %v", got, err)
	}
}

// A clock can jump before the Cloud has written any date. Nothing dated by it is certain.
func TestARunWithoutAnyDateIsOver(t *testing.T) {
	c := newCloud()
	c.jump("d")
	c.want(t, usage.Stale, work(9*hour, 10*hour, 5))
}

// Work of the millisecond in which a term began can be from before it.
func TestWorkOfTheMomentOfATermIsNotShown(t *testing.T) {
	c := newCloud()
	c.now = monday.Add(12 * hour)
	may := usage.Filter{Projects: map[string]time.Time{"p": c.Date(c.now)}}
	c.want(t, usage.Accepted, with(work(0, 0, 100), func(r *usage.Record) { r.Sample.Server = c.now }))
	if got, err := usagetest.AskWork(ctx, c.Projects, "", usage.Question{May: may, In: week}); err != nil || len(got) != 0 {
		t.Errorf("%v, %v", got, err)
	}
}

func TestTwoFiltersThatAreTheSame(t *testing.T) {
	since := func(p string, at time.Time) map[string]time.Time { return map[string]time.Time{p: at} }
	all := []usage.Filter{
		{}, {All: true}, {Owner: "ann"}, {Owner: "bob"}, {Projects: since("p", monday)}, {Projects: since("q", monday)},
		{Projects: since("p", monday.Add(time.Millisecond))}, {Owner: "ann", Projects: since("p", monday)},
	}
	for i, one := range all {
		for j, other := range all {
			if one.Same(other) != (i == j) {
				t.Errorf("%+v and %+v", one, other)
			}
		}
	}
	if !all[4].Same(usage.Filter{Projects: since("p", monday.In(time.FixedZone("", 3600)))}) {
		t.Error("the same moment in another zone")
	}
}

// The Cloud starts again and again, sometimes after a boot, and sometimes somebody set its
// clock before, also back. In between the repository
// moves and bob becomes admin, computers work and send, and the Cloud answers. The true
// order is the judge.
func TestNoJumpOfTheCloudsClockGivesWorkAway(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	span := func(most time.Duration) time.Duration { return milli(1) + time.Duration(rng.Int64N(int64(most))) }
	seen := map[string]int{}
	for range 3000 {
		c, now, wrong := newCloud(), monday.Add(7*hour), time.Duration(0)
		early := usage.Interval{From: monday.Add(6 * hour)}
		c.SetMembership("q", "ann", 1, early)
		type done struct{ moved, appointed bool }
		var (
			truth            = map[string]done{}
			moved, appointed bool
			booted, boot     = now, 100
			term             time.Time
			sample           usage.Sample
			answered         time.Time
			waiting          []usage.Record
			clock            = func() time.Time { c.now = now.Add(wrong); return c.now }
			send             = func() {
				clock()
				verdicts, err := c.Accept(ctx, mac, waiting)
				if errors.Is(err, usage.ErrClock) {
					seen["no time"]++
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for i, r := range waiting {
					if verdicts[i] == usage.Accepted && truth[r.Session].moved != (r.Project == "q") {
						t.Fatalf("work after the move is %v, and %s has it: %+v", truth[r.Session].moved, r.Project, r)
					}
					seen[r.Project+" "+string(verdicts[i])]++
				}
				waiting = nil
			}
		)
		clock()
		if err := c.start(usage.ClockReading{Boot: fmt.Sprint(boot), Wall: c.now}, "run"); err != nil {
			t.Fatal(err)
		}
		for i := range 60 {
			now = now.Add(span(8 * time.Minute))
			switch rng.IntN(12) {
			case 0:
				before := wrong
				switch rng.IntN(3) {
				case 0: // The least that can be seen, up to half an hour.
					wrong = time.Duration(rng.IntN(31)-15) * (2 * time.Minute)
				case 1:
					booted, boot = now, boot+1
				}
				clock()
				if err := c.start(usage.ClockReading{Boot: fmt.Sprint(boot), Wall: c.now, Elapsed: now.Sub(booted)}, fmt.Sprint("run ", i)); err != nil {
					t.Fatal(err)
				}
				if now != booted && wrong == before {
					seen["an ordinary start"]++
				}
			case 1:
				if !moved {
					at := c.Date(clock())
					c.SetLink("p", "r", 1, usage.Interval{From: early.From, To: at})
					c.SetLink("q", "r", 1, usage.Interval{From: at})
					moved = true
				}
			case 2:
				if !appointed {
					term, appointed = c.Date(clock()), true
				}
			case 3, 4, 5:
				clock()
				if fresh, err := c.Sample(ctx); err == nil {
					sample, answered = fresh, now
				} else if !errors.Is(err, usage.ErrClock) {
					t.Fatal(err)
				}
			case 6, 7:
				send()
			default:
				if answered.IsZero() {
					continue
				}
				since := down(now.Sub(answered))
				truth[fmt.Sprint(i)] = done{moved, appointed}
				for _, project := range []string{"p", "q"} {
					waiting = append(waiting, with(work(since, since, 1), func(r *usage.Record) {
						r.Session, r.Run, r.Sample, r.Project = fmt.Sprint(i), answered.String(), sample, project
					}))
				}
			}
		}
		now = now.Add(2 * hour)
		if send(); len(waiting) > 0 {
			t.Fatal("the clock is still behind")
		}
		if !appointed {
			continue
		}
		q := usage.Question{May: usage.Filter{Projects: map[string]time.Time{"p": term, "q": term}}, In: week}
		rows, sum := int64(0), int64(0)
		if err := c.EachEntry(ctx, "", q, func(e usage.Entry) error {
			if rows++; !truth[e.Session].appointed {
				t.Fatalf("bob sees work from before the term: %+v", e)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		got, err := usagetest.AskWork(ctx, c.Projects, "", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, project := range got {
			sum += project.Tokens[0].Counts[usage.Total]
		}
		if sum != rows {
			t.Fatalf("the sum is %d of %d", sum, rows)
		}
		seen["bob"] += int(rows)
	}
	for _, want := range []string{"p accepted", "q accepted", "p outside", "q outside", "p stale", "q stale", "no time", "bob", "an ordinary start"} {
		if seen[want] == 0 {
			t.Errorf("no work is %s: %v", want, seen)
		}
	}
}

func TestTwoClocksOfTheCloudInOneSeriesAreSetAside(t *testing.T) {
	c := newCloud()
	c.want(t, usage.Accepted, work(9*hour, 10*hour, 5))
	c.jump("d")
	c.want(t, usage.Accepted, with(work(9*hour, 10*hour, 5), func(r *usage.Record) { r.Sample.Clock = "d" }))
	got, err := usagetest.AskWork(ctx, c.Projects, "p", usage.Question{May: all, In: week})
	if err != nil || fmt.Sprint(got) != "[{p [{ann [] 1}] []}]" {
		t.Errorf("%v, %v", got, err)
	}
}

func TestWithoutATimeNothingIsKept(t *testing.T) {
	c := newCloud()
	c.err = errors.New("the clock jumped")
	if _, err := c.Accept(ctx, mac, []usage.Record{work(9*hour, 10*hour, 5)}); !errors.Is(err, c.err) {
		t.Errorf("the error is %v", err)
	}
	if got := c.total(t, "p"); got != 0 {
		t.Errorf("the sum is %d", got)
	}
}

// The answer came at half past eleven in the evening. Work is found under the day that it
// has by the Cloud's clock, and a record with the day of a wrong calendar is refused.
func TestTheDayIsTheCloudsDay(t *testing.T) {
	c := newCloud()
	c.now = monday.Add(26 * hour)
	since := func(first, last time.Duration, at time.Time, session string) usage.Record {
		return with(work(first, last, 100), func(r *usage.Record) {
			r.Session, r.Sample.Server, r.Day = session, monday.Add(23*hour+30*time.Minute), at
		})
	}
	tuesday, half := monday.AddDate(0, 0, 1), 30*time.Minute
	c.want(t, usage.Accepted, since(0, half-time.Millisecond, monday, "a"))
	c.want(t, usage.Accepted, since(half, hour, tuesday, "b"))
	c.want(t, usage.Unreadable, since(half-time.Millisecond, hour, monday, "c"))
	c.want(t, usage.Unreadable, since(half-time.Millisecond, hour, tuesday, "c"))
	for name, day := range map[string]time.Time{"an hour behind": monday, "two days behind": tuesday.AddDate(0, 0, -2), "years behind": tuesday.AddDate(-6, 0, 0), "years ahead": tuesday.AddDate(9, 0, 0)} {
		if got := c.send(t, mac, since(half, hour, day, "d")); got[0] != usage.Unreadable {
			t.Errorf("%s: %s", name, got[0])
		}
	}
	for from, want := range []int64{100, 100, 0} {
		in := usage.Period{From: monday.AddDate(0, 0, from), To: monday.AddDate(0, 0, from+1)}
		got, err := usagetest.AskWork(ctx, c.Projects, "p", usage.Question{May: all, In: in})
		sum := int64(0)
		if len(got) > 0 {
			sum = got[0].Tokens[0].Counts[usage.Total]
		}
		if err != nil || sum != want {
			t.Errorf("day %d has %d, %v", from, sum, err)
		}
	}
}

// exactStore refuses every time that a store of whole milliseconds would change.
type exactStore struct {
	*memory.Store
	t *testing.T
}

type exactReports struct {
	usage.ReportTx
	t *testing.T
}

type exactProjects struct {
	usage.ProjectTx
	t *testing.T
}

func exact(t *testing.T, times ...time.Time) {
	t.Helper()
	for _, at := range times {
		if at.Location() != time.UTC || !at.Equal(at.Truncate(time.Millisecond)) {
			t.Errorf("a store gets %v", at)
		}
	}
}

func (x exactStore) WriteReports(ctx context.Context, do func(usage.ReportTx) error) error {
	return x.Store.WriteReports(ctx, func(tx usage.ReportTx) error { return do(exactReports{tx, x.t}) })
}

func (x exactStore) WriteProjects(ctx context.Context, do func(usage.ProjectTx) error) error {
	return x.Store.WriteProjects(ctx, func(tx usage.ProjectTx) error { return do(exactProjects{tx, x.t}) })
}

func (x exactReports) PutReport(k usage.Kept) error {
	exact(x.t, k.Seen...)
	if l, is := k.Fact.(usage.Limit); is {
		exact(x.t, l.ResetsAt)
	}
	return x.ReportTx.PutReport(k)
}

func (x exactProjects) PutEntry(e usage.Entry) error {
	exact(x.t, e.Day, e.First, e.Last, e.Sample.Server)
	return x.ProjectTx.PutEntry(e)
}

func TestAStoreGetsWholeMilliseconds(t *testing.T) {
	east := time.FixedZone("east", 6*3600)
	c := newCloud()
	store := exactStore{c.Store, t}
	r := usage.NewReports(store)
	limit := reading("l", hour+1234567, 5, 90*hour+7654321)
	limit.Time = limit.Time.In(east)
	again := reading("l", 30*hour+999999, 5, 90*hour+7654321)
	keep(t, r, "ann", limit, again, limit)
	if got := ask(t, r, usage.Question{May: all}).People[0]; got.SetAside != 0 || got.Days != 2 {
		t.Errorf("%+v", got)
	}
	p, err := usagetest.Start(ctx, store, func() (time.Time, error) { return c.now, nil }, usage.ClockReading{Boot: "1", Wall: c.now}, "c2")
	if err != nil {
		t.Fatal(err)
	}
	verdicts, err := p.Accept(ctx, mac, []usage.Record{work(9*hour+milli(1), 10*hour+milli(1), 5), work(9*hour+milli(1), 11*hour+milli(7), 6), with(work(9*hour, 10*hour, 5), func(r *usage.Record) { r.Session, r.Sample.Server = "t", r.Sample.Server.In(east) })})
	if err != nil || !slices.Equal(verdicts, []usage.Verdict{usage.Accepted, usage.Accepted, usage.Accepted}) {
		t.Error(verdicts, err)
	}
}

func TestARecordThatCannotBeRightIsRefusedAlone(t *testing.T) {
	good := work(9*hour, 10*hour, 100)
	for name, change := range map[string]func(*usage.Record){
		"no session":                   func(r *usage.Record) { r.Session = "" },
		"no service":                   func(r *usage.Record) { r.Service = "" },
		"a model for a terminal":       func(r *usage.Record) { r.Model = "\x07" },
		"no project":                   func(r *usage.Record) { r.Project = "" },
		"no repository":                func(r *usage.Record) { r.Repository = "" },
		"no account":                   func(r *usage.Record) { r.Account = "" },
		"fewer than none":              func(r *usage.Record) { r.Counts = usage.Counts{usage.Total: -1} },
		"tops from outside":            func(r *usage.Record) { r.Tops = usage.Counts{usage.Total: 1} },
		"no run":                       func(r *usage.Record) { r.Run = "" },
		"an end before the start":      func(r *usage.Record) { r.First, r.Last = r.Last, r.First },
		"work before the answer":       func(r *usage.Record) { r.Sample.Server, r.First, r.Last = monday.Add(9*hour), -time.Millisecond, hour },
		"a day with a time":            func(r *usage.Record) { r.Day = r.Day.Add(1) },
		"the day before":               func(r *usage.Record) { r.Day = r.Day.AddDate(0, 0, -1) },
		"the day after":                func(r *usage.Record) { r.Day = r.Day.AddDate(0, 0, 1) },
		"over midnight":                func(r *usage.Record) { r.Last = 24 * hour },
		"no clock of the Cloud":        func(r *usage.Record) { r.Sample.Clock = "" },
		"a start in microseconds":      func(r *usage.Record) { r.First += time.Microsecond },
		"an end in microseconds":       func(r *usage.Record) { r.Last += time.Microsecond },
		"no sample":                    func(r *usage.Record) { r.Sample = usage.Sample{} },
		"an answer in microseconds":    func(r *usage.Record) { r.Sample.Server = monday.Add(time.Microsecond) },
		"a length in microseconds":     func(r *usage.Record) { r.Sample.Took = time.Microsecond },
		"an answer before asking":      func(r *usage.Record) { r.Sample.Took = -1 },
		"an answer that took too long": func(r *usage.Record) { r.Sample.Took = time.Minute + time.Millisecond },
		"a time without sense":         func(r *usage.Record) { r.Sample.Server = time.Date(9000, 1, 1, 0, 0, 0, 0, time.UTC) },
		"a run that is too long": func(r *usage.Record) {
			r.Sample.Server, r.First, r.Last = monday.AddDate(0, 0, -31), 31*24*hour, 31*24*hour+time.Millisecond
		},
	} {
		c := newCloud()
		if got := c.send(t, mac, good, with(good, change), with(good, func(r *usage.Record) { r.Session = "t" })); !slices.Equal(got, []usage.Verdict{usage.Accepted, usage.Unreadable, usage.Accepted}) {
			t.Errorf("%s: %v", name, got)
		}
		if got := c.total(t, "p"); got != 200 {
			t.Errorf("%s: the sum is %d", name, got)
		}
	}
	for _, from := range []usage.Source{{}, {Person: "ann"}, {Installation: "mac"}} {
		if _, err := newCloud().Accept(ctx, from, []usage.Record{good}); err == nil {
			t.Errorf("a record from %+v is taken", from)
		}
	}
}

// A day in another zone is the same day.
func TestTheZoneOfATimeDoesNotMatter(t *testing.T) {
	c := newCloud()
	east := time.FixedZone("east", 6*3600)
	c.want(t, usage.Accepted, work(9*hour, 10*hour, 100))
	c.want(t, usage.Accepted, with(work(9*hour, 11*hour, 150), func(r *usage.Record) {
		r.Day, r.Sample.Server = r.Day.In(east), r.Sample.Server.In(east)
	}))
	if got := c.total(t, "p"); got != 150 {
		t.Errorf("the sum is %d", got)
	}
}

func TestWhoSeesWhatOfAProject(t *testing.T) {
	c := newCloud()
	c.now = monday.Add(23 * hour)
	c.SetMembership("p", "bob", 1, usage.Interval{From: monday})
	c.SetMembership("q", "bob", 1, usage.Interval{From: monday})
	c.SetLink("q", "r", 1, usage.Interval{From: monday})
	bob := usage.Source{Person: "bob", Installation: "mac"}
	c.send(t, mac, work(9*hour, 10*hour, 100))
	c.send(t, bob, work(14*hour, 15*hour, 150), with(work(9*hour, 10*hour, 7), func(r *usage.Record) { r.Project = "q" }))
	since := func(at time.Duration) usage.Filter {
		return usage.Filter{Owner: "eve", Projects: map[string]time.Time{"p": monday.Add(at)}}
	}
	use := func(n int) string { return fmt.Sprintf("[{claude company map[total:%d] true}]", n) }
	person := func(name string, n int) string { return fmt.Sprintf("{%s %s 0}", name, use(n)) }
	for _, q := range []struct {
		name, project, person string
		may                   usage.Filter
		want                  string
	}{
		{"all", "", "", all, "[{p [" + person("ann", 100) + " " + person("bob", 150) + "] " + use(250) + "} {q [" + person("bob", 7) + "] " + use(7) + "}]"},
		{"all of one person", "", "bob", all, "[{p [" + person("bob", 150) + "] " + use(150) + "} {q [" + person("bob", 7) + "] " + use(7) + "}]"},
		{"all of one project", "q", "", all, "[{q [" + person("bob", 7) + "] " + use(7) + "}]"},
		{"a member sees no sum", "p", "", usage.Filter{Owner: "ann"}, "[{p [" + person("ann", 100) + "] []}]"},
		{"a member asks about another", "p", "bob", usage.Filter{Owner: "ann"}, "[]"},
		{"a member asks about another project", "q", "", usage.Filter{Owner: "ann"}, "[]"},
		{"a project that is none", "x", "", usage.Filter{Owner: "ann"}, "[]"},
		{"an admin from the start", "", "", since(9*hour - 9*hour/2000 - time.Millisecond), "[{p [" + person("ann", 100) + " " + person("bob", 150) + "] " + use(250) + "}]"},
		{"an admin since later", "", "", since(9*hour - 9*hour/2000), "[{p [" + person("bob", 150) + "] " + use(150) + "}]"},
		{"an admin with own work from before", "p", "", usage.Filter{Owner: "ann", Projects: since(12 * hour).Projects}, "[{p [" + person("ann", 100) + " " + person("bob", 150) + "] " + use(150) + "}]"},
		{"an admin with nothing in the term", "p", "", usage.Filter{Owner: "ann", Projects: since(20 * hour).Projects}, "[{p [" + person("ann", 100) + "] []}]"},
		{"nobody", "", "", usage.Filter{}, "[]"},
	} {
		for name, store := range map[string]usage.ProjectStore{"": c.Store, " by a store that forgets the filter": brokenStore{c.Store}} {
			p, err := usagetest.Start(ctx, store, nil, usage.ClockReading{Boot: "x", Wall: c.now}, "x")
			if err != nil {
				t.Fatal(err)
			}
			got, err := usagetest.AskWork(ctx, p, q.project, usage.Question{May: q.may, In: week, Person: q.person})
			if err != nil || fmt.Sprint(got) != q.want {
				t.Errorf("%s%s:\n got %v, %v\nwant %s", q.name, name, got, err, q.want)
			}
		}
	}
	if got, err := usagetest.AskWork(ctx, c.Projects, "", usage.Question{May: all, In: usage.Period{From: monday.AddDate(0, 0, 1), To: week.To}}); len(got) != 0 || err != nil {
		t.Errorf("on other days: %v, %v", got, err)
	}
}
