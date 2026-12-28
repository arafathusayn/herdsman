package usage_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
)

const hour = time.Hour

// cloud is a small Cloud whose clock a test sets. ann is in project p since six in the
// morning, and repository r is linked to it since then.
type cloud struct {
	*usage.Projects
	*memory.Store
	now time.Time
}

func newCloud() *cloud {
	c := &cloud{Store: &memory.Store{}, now: monday.Add(20 * hour)}
	c.Projects = usage.NewProjects(c.Store, func() time.Time { return c.now })
	c.SetMembership("p", "ann", 1, usage.Interval{From: monday.Add(6 * hour)})
	c.SetLink("p", "r", 1, usage.Interval{From: monday.Add(6 * hour)})
	return c
}

// exact is the clock of a computer that is right.
var exact = usage.Clock{Sent: monday, Received: monday, Server: monday}

func work(first, last time.Duration, total int64) usage.Record {
	return usage.Record{
		Series:  usage.Series{Session: "s", Service: "claude", Model: "m", Day: monday, Project: "p", Membership: 1, Repository: "r", Link: 1},
		Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: total}, Complete: true},
		First: monday.Add(first), Last: monday.Add(last), Clock: exact,
	}
}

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
	got, err := c.Ask(ctx, project, usage.Question{May: all, In: week})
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
	} {
		for _, order := range permutations(c.all) {
			cloud := newCloud()
			for _, s := range order {
				cloud.send(t, s.from, s.Record)
			}
			got, err := cloud.Ask(ctx, "", usage.Question{May: all, In: week})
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
		for since, want := range map[time.Duration]int{8 * hour: 1, 8*hour + 1: 0} {
			got, err := c.Ask(ctx, "p", usage.Question{May: usage.Filter{Projects: map[string]time.Time{"p": monday.Add(since)}}, In: week})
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
		c.want(t, usage.Accepted, work(9*hour, 12*hour-1, 100))
		c.want(t, usage.Outside, work(9*hour, 12*hour, 101))
		c.want(t, usage.Outside, work(9*hour, 15*hour, 150))
		c.want(t, usage.Outside, work(13*hour, 15*hour, 150))
		in := func(r *usage.Record) { r.Project = "q" }
		c.want(t, usage.Outside, with(work(12*hour-1, 15*hour, 50), in))
		c.want(t, usage.Accepted, with(work(12*hour, 15*hour, 50), in))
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
	c.now = monday.Add(10*hour + 7*24*hour)
	c.want(t, usage.Accepted, work(9*hour, 10*hour, 100))
	c.want(t, usage.Late, work(9*hour, 10*hour-1, 150))
	c.now = c.now.AddDate(0, 1, 0)
	c.want(t, usage.Late, work(9*hour, 11*hour, 150))
	// The first answer got lost. The numbers are counted already, and stay.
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
	c.want(t, usage.Accepted, work(9*hour, 20*hour, 100))
	c.want(t, usage.Ahead, work(9*hour, 20*hour+1, 150))
}

// Whatever the clock of a computer says and however slow the answer was: the work after
// joining counts, and work from before it never does.
func TestAClockThatIsWrongNeedsNoTolerance(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	span := func(most time.Duration) time.Duration { return time.Duration(rng.Int64N(int64(most) + 1)) }
	accepted, refused := 0, 0
	for range 20000 {
		c := newCloud()
		joined := monday.Add(8*hour + span(hour))
		c.SetMembership("p", "ann", 1, usage.Interval{From: joined})
		// The computer hears of it. All these are true times, and wrong moves them.
		wrong := span(2*hour) - hour
		server := joined.Add(span(time.Second))
		sent, received := server.Add(-span(10*time.Second)), server.Add(span(10*time.Second))
		clock := usage.Clock{Sent: sent.Add(wrong), Received: received.Add(wrong), Server: server}
		send := func(first, last time.Time) usage.Verdict {
			r := work(0, 0, 100)
			r.First, r.Last, r.Clock = first.Add(wrong), last.Add(wrong), clock
			c.now = last.Add(span(time.Minute))
			return c.send(t, mac, r)[0]
		}
		first := received.Add(span(time.Minute))
		if got := send(first, first.Add(span(hour))); got != usage.Accepted {
			t.Fatalf("work after joining is %s; wrong by %v", got, wrong)
		}
		// Near the moment of joining the answer can be no, and never a wrong yes.
		first = joined.Add(span(30*time.Second) - 15*time.Second)
		c = newCloud()
		c.SetMembership("p", "ann", 1, usage.Interval{From: joined})
		switch got := send(first, first.Add(hour)); {
		case got == usage.Accepted && first.Before(joined):
			t.Fatalf("work from %v before joining is accepted; wrong by %v", joined.Sub(first), wrong)
		case got == usage.Accepted:
			accepted++
		default:
			refused++
		}
	}
	if accepted == 0 || refused == 0 {
		t.Errorf("%d accepted and %d refused near the moment", accepted, refused)
	}
}

// The same for the end: a yes is never wrong, however slow the answer was.
func TestTheEndOfAnIntervalNeedsNoToleranceEither(t *testing.T) {
	c := newCloud()
	c.SetMembership("p", "ann", 1, usage.Interval{From: monday.Add(6 * hour), To: monday.Add(12 * hour)})
	slow := func(r *usage.Record) {
		r.Clock = usage.Clock{Sent: monday.Add(7 * hour), Received: monday.Add(7*hour + time.Minute), Server: monday.Add(7*hour + time.Minute)}
	}
	c.want(t, usage.Outside, with(work(9*hour, 12*hour-time.Minute, 100), slow))
	c.want(t, usage.Accepted, with(work(9*hour, 12*hour-time.Minute-1, 100), slow))
	// About now the slow answer is no reason to refuse.
	c = newCloud()
	c.want(t, usage.Accepted, with(work(9*hour, 20*hour, 100), slow))
}

func TestARecordThatCannotBeRightIsRefusedAlone(t *testing.T) {
	good := work(9*hour, 10*hour, 100)
	for name, change := range map[string]func(*usage.Record){
		"no session":              func(r *usage.Record) { r.Session = "" },
		"no service":              func(r *usage.Record) { r.Service = "" },
		"a model for a terminal":  func(r *usage.Record) { r.Model = "\x07" },
		"no project":              func(r *usage.Record) { r.Project = "" },
		"no repository":           func(r *usage.Record) { r.Repository = "" },
		"no account":              func(r *usage.Record) { r.Account = "" },
		"fewer than none":         func(r *usage.Record) { r.Counts = usage.Counts{usage.Total: -1} },
		"tops from outside":       func(r *usage.Record) { r.Tops = usage.Counts{usage.Total: 1} },
		"an end before the start": func(r *usage.Record) { r.First, r.Last = r.Last, r.First },
		"a day with a time":       func(r *usage.Record) { r.Day = r.Day.Add(1) },
		"the day before":          func(r *usage.Record) { r.Day = r.Day.AddDate(0, 0, -1) },
		"the day after":           func(r *usage.Record) { r.Day = r.Day.AddDate(0, 0, 1) },
		"over midnight":           func(r *usage.Record) { r.Last = r.Day.Add(24 * hour) },
		"no clock":                func(r *usage.Record) { r.Clock = usage.Clock{} },
		"an answer first":         func(r *usage.Record) { r.Clock.Received = r.Clock.Sent.Add(-1) },
		"a time without sense":    func(r *usage.Record) { r.Clock.Server = time.Date(9000, 1, 1, 0, 0, 0, 0, time.UTC) },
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
		r.Day, r.First, r.Last = r.Day.In(east), r.First.In(east), r.Last.In(east)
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
		{"an admin from the start", "", "", since(9 * hour), "[{p [" + person("ann", 100) + " " + person("bob", 150) + "] " + use(250) + "}]"},
		{"an admin since later", "", "", since(9*hour + 1), "[{p [" + person("bob", 150) + "] " + use(150) + "}]"},
		{"nobody", "", "", usage.Filter{}, "[]"},
	} {
		for name, store := range map[string]usage.ProjectStore{"": c.Store, " by a store that forgets the filter": brokenStore{c.Store}} {
			got, err := usage.NewProjects(store, nil).Ask(ctx, q.project, usage.Question{May: q.may, In: week, Person: q.person})
			if err != nil || fmt.Sprint(got) != q.want {
				t.Errorf("%s%s:\n got %v, %v\nwant %s", q.name, name, got, err, q.want)
			}
		}
	}
	if got, err := c.Ask(ctx, "", usage.Question{May: all, In: usage.Period{From: monday.AddDate(0, 0, 1), To: week.To}}); len(got) != 0 || err != nil {
		t.Errorf("on other days: %v, %v", got, err)
	}
}
