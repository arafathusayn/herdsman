package projects_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	cloud "github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/projects"
)

// history is a computer and a real server. A test does random things to both, and notes
// what is true about each piece of work when it is done.
type history struct {
	*bench
	*rand.Rand
	server  *cloud.Projects
	store   *memory.Store
	link    int64
	place   string // the project that the repository is in
	open    []*running
	waiting []copied // the latest copy of each series
	old     []copied // copies that went out before
	wrong   map[string]bool
	may     map[string]int64 // what can count at most, by project and account
	worked  int64
	seen    map[cloud.Verdict]int
	left    map[projects.Reason]int // by the books before a restart
}

// running is a session with a tool that says later what it did.
type running struct {
	id, service string
	counter
	made, told int64
	last       time.Time // the end of the last difference
	late       []chunk
}

// chunk is one piece of work that the tool has not told yet, and what is true about it.
type chunk struct {
	point func(arrived projects.Moment) projects.Point
	link  int64          // of the repository, when it was done
	yes   []projects.Yes // what the person had said yes to then
	may   bool           // whose it was could count then
}

// covers says whether the person had said yes to the link when the work was done.
func (c chunk) covers(link int64) bool {
	return c.may && slices.ContainsFunc(c.yes, func(y projects.Yes) bool { return y.Repositories[0].Link == link })
}

// copied is a record. It is wrong when it has work from outside its link.
type copied struct {
	projects.Record
	wrong bool
}

func newHistory(t *testing.T, seed uint64) *history {
	h := &history{
		bench: newBench(t), Rand: rand.New(rand.NewPCG(seed, 1)), store: &memory.Store{},
		may: map[string]int64{}, wrong: map[string]bool{}, seen: map[cloud.Verdict]int{}, left: map[projects.Reason]int{},
	}
	h.set = time.Duration(h.IntN(7200)-3600) * second
	h.Book = projects.Open(projects.Kept{}, h.now())
	clock := func() (time.Time, error) { return ten.Add(h.since), nil }
	var err error
	if h.server, err = cloud.StartProjects(context.Background(), h.store, clock, cloud.ClockReading{Boot: "server", Wall: ten}); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"p", "q"} {
		h.store.SetMembership(project, "ann", 1, cloud.Interval{From: h.store.Date(ten)})
	}
	h.move("p")
	h.agree()
	return h
}

func (h *history) linked() projects.Repository {
	r := repository(h.place, web)
	r.Link = h.link
	return r
}

// move links the repository to a project from now on.
func (h *history) move(to string) {
	date := h.store.Date(ten.Add(h.since))
	if h.place != "" {
		from, _, err := h.interval()
		if err != nil {
			h.t.Fatal(err)
		}
		h.store.SetLink(h.place, h.linked().ID, h.link, cloud.Interval{From: from.From, To: date})
	}
	h.link++
	h.place = to
	h.store.SetLink(to, h.linked().ID, h.link, cloud.Interval{From: date})
}

func (h *history) interval() (i cloud.Interval, found bool, err error) {
	err = h.store.WriteProjects(context.Background(), func(tx cloud.ProjectTx) error {
		i, found, err = tx.Link(h.place, h.linked().ID, h.link)
		return err
	})
	return i, found, err
}

// agree says yes for the project in which the repository is now.
func (h *history) agree() {
	own := []string{"claude", "codex", "antigravity"}
	h.terms.Yes = slices.DeleteFunc(slices.Clone(h.terms.Yes), func(y projects.Yes) bool { return y.Project == h.place })
	h.terms.Yes = append(h.terms.Yes, yes(own, h.linked()))
	h.Use(h.terms)
}

func (h *history) looks() {
	sample, err := h.server.Sample(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	h.look.Repositories, h.look.Clock = []projects.Repository{h.linked()}, sample.Clock
	h.bench.looks()
}

func (h *history) start() {
	h.names++
	s := &running{id: fmt.Sprint("s", h.names), service: []string{"claude", "codex", "antigravity"}[h.IntN(3)]}
	h.begin(s.id, s.service)
	h.since += second
	s.start, s.last = h.wall(), h.wall()
	h.open = append(h.open, s)
}

// work lets a tool use some tokens. It says so at once, later, or after more of them.
func (h *history) work(s *running, took time.Duration) {
	account, whose := "", projects.Own
	if s.service == "claude" {
		if account = []string{"ours", "mine", "theirs"}[h.IntN(3)]; account == "ours" {
			whose = projects.Company
		}
	}
	h.since += took
	n := int64(1 + h.IntN(100))
	h.worked += n
	s.made += n
	c := chunk{link: h.link, yes: h.terms.Yes, may: account != "theirs" && (whose == projects.Company || h.terms.Personal[s.service] != "")}
	if c.covers(h.link) {
		h.may[h.place+" "+string(whose)] += n
	}
	end, made, start := h.wall(), s.made, s.last
	s.last = end
	c.point = func(arrived projects.Moment) projects.Point {
		switch s.service {
		case "claude":
			return delta(account, n, start)
		case "codex":
			return s.reads(made, end, arrived)
		}
		return projects.Point{Shape: projects.Call, Counts: total(n)}
	}
	s.late = append(s.late, c)
}

// say gives what a tool has said by now.
func (h *history) say(s *running) {
	now := h.now()
	for _, c := range s.late {
		point, before := c.point(now), h.missing()
		for _, r := range h.Take(s.id, projects.Message{Arrived: now, Points: []projects.Point{point}}, now) {
			series := r.Session + r.Run + r.Day
			if h.missing() == before { // It has the work, and not only a new gap.
				if !c.covers(r.Link) {
					h.t.Errorf("work without a yes counts: %+v", r)
				}
				h.wrong[series] = h.wrong[series] || c.link != r.Link
			}
			h.waiting = append(slices.DeleteFunc(h.waiting, func(o copied) bool { return o.Session+o.Run+o.Day == series }), copied{r, h.wrong[series]})
		}
	}
	s.late = nil
}

// missing says how many numbers were left out by now.
func (h *history) missing() (n int) {
	for _, some := range h.Lost() {
		n += some
	}
	return n
}

// send gives the server what waits, and some of what it had already.
func (h *history) send() {
	batch := slices.Clone(h.waiting)
	for range min(len(h.old), 3) {
		batch = append(batch, h.old[h.IntN(len(h.old))])
	}
	h.Shuffle(len(batch), func(i, j int) { batch[i], batch[j] = batch[j], batch[i] })
	h.old, h.waiting = append(h.old, h.waiting...), nil
	records := make([]cloud.Record, len(batch))
	for i, r := range batch {
		records[i] = sent(h.t, r.Record)
	}
	verdicts, err := h.server.Accept(context.Background(), cloud.Source{Person: "ann", Installation: "mac"}, records)
	if err != nil {
		h.t.Fatal(err)
	}
	for i, v := range verdicts {
		h.seen[v]++
		if v == cloud.Unreadable || v == cloud.Ahead || v == cloud.Stale {
			h.t.Errorf("%s: %+v", v, batch[i])
		}
		if v == cloud.Accepted && batch[i].wrong {
			h.t.Errorf("work from outside its link was accepted: %+v", batch[i])
		}
		h.Answer(batch[i].Record, projects.Verdict(v))
	}
}

// sent is a record as the server reads it.
func sent(t *testing.T, r projects.Record) cloud.Record {
	date, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		t.Fatal(err)
	}
	counts := cloud.Counts{}
	for kind, n := range r.Counts {
		counts[cloud.Kind(kind)] = n
	}
	return cloud.Record{
		Series: cloud.Series{
			Session: r.Session, Service: r.Service, Day: date, Run: r.Run,
			Project: r.Project, Membership: r.Membership, Repository: r.Repository, Link: r.Link,
		},
		Account: cloud.Account(r.Account), Tally: cloud.Tally{Counts: counts, Complete: r.Complete},
		Sample: cloud.Sample(r.Sample), First: r.First, Last: r.Last,
	}
}

// steps lets a tool work before a yes or a move while the clock is a little ahead. After it
// the clock is a little behind. No single step is noticed.
func (h *history) steps(s *running) {
	small := func(sign int) {
		h.set += time.Duration(sign*h.IntN(950)) * time.Millisecond
		h.since += time.Duration(h.IntN(100)) * time.Millisecond
		h.See(h.now())
	}
	h.End()
	h.looks() // The next steps are compared with this moment.
	if h.IntN(2) == 0 {
		h.terms.Yes, h.waiting = nil, nil
		h.Use(h.terms)
	}
	small(1)
	s.last = h.wall()
	h.work(s, 50*time.Millisecond)
	h.say(s) // The next reading of a running total begins here.
	h.work(s, 50*time.Millisecond)
	small(-1)
	h.move([]string{"p", "q"}[h.IntN(2)])
	h.agree()
	h.looks()
	small(-1)
	h.agree()
	h.End()
	h.looks()
	h.since += time.Duration(h.IntN(5000)) * time.Millisecond
	h.say(s)
}

// unseen begins a session on one side of the second that is allowed. Then the clock goes
// anywhere within it, the tool works before a yes or a move, and nobody looks at the clock.
func (h *history) unseen() {
	h.End()
	h.looks()
	base := h.set
	within := func() { h.set = base + time.Duration(h.IntN(1900)-950)*time.Millisecond }
	within()
	h.start()
	s := h.open[len(h.open)-1]
	if h.IntN(2) == 0 {
		h.terms.Yes, h.waiting = nil, nil
		h.Use(h.terms)
	}
	within()
	s.last = h.wall()
	h.work(s, 50*time.Millisecond)
	within()
	h.See(h.now())
	h.move([]string{"p", "q"}[h.IntN(2)])
	h.agree()
	h.looks()
	h.since += time.Duration(h.IntN(5000)) * time.Millisecond
	h.say(s)
}

func (h *history) step() {
	h.since += time.Duration(h.IntN(120_000)) * time.Millisecond
	h.See(h.now())
	switch n := h.IntN(300); {
	case n < 30 && len(h.open) < 4:
		h.start()
	case n < 120 && len(h.open) > 0:
		h.work(h.open[h.IntN(len(h.open))], time.Duration(1+h.IntN(300))*second)
	case n < 220 && len(h.open) > 0:
		h.say(h.open[h.IntN(len(h.open))])
	case n < 260:
		h.looks()
	case n < 282:
		h.send()
	case n < 284:
		h.move([]string{"p", "q"}[h.IntN(2)])
	case n < 288:
		h.agree()
	case n == 288: // Off: what waits is deleted.
		h.terms.Yes, h.waiting = nil, nil
		h.Use(h.terms)
	case n == 289:
		h.terms.Personal = nil
		h.Use(h.terms)
	case n == 290:
		h.terms.Personal = map[string]string{"claude": fmt.Sprint(h.since), "codex": "2", "antigravity": "3"}
		h.Use(h.terms)
	case n == 291:
		h.set += time.Duration(h.IntN(1200)-600) * second
		h.See(h.now())
	case n == 292:
		h.since += 10 * minute
		h.slept += 10 * minute
		h.See(h.now())
	case n == 293:
		for why, n := range h.Lost() {
			h.left[why] += n
		}
		h.Book = projects.Open(h.Kept(), h.now())
		h.Use(h.terms)
		for _, s := range h.open {
			h.Check(s.id, folder(web))
		}
	case n == 294 && len(h.open) > 0:
		h.steps(h.open[h.IntN(len(h.open))])
	case n == 295:
		h.unseen()
	case n > 295 && len(h.open) > 0:
		h.Close(h.open[0].id)
		h.open = h.open[1:]
	}
}

// Whatever happens, a project never has more than was used in it while its repository was
// there and the person's yes covered it.
func TestTheServerNeverCountsTooMuch(t *testing.T) {
	seen, left := map[cloud.Verdict]int{}, map[projects.Reason]int{}
	var worked, counted int64
	for seed := range uint64(300) {
		h := newHistory(t, seed)
		for range 500 {
			h.step()
		}
		for _, s := range h.open {
			h.say(s)
		}
		h.send()
		week := cloud.Period{From: ten.Truncate(24 * hour), To: ten.Truncate(24*hour).AddDate(0, 0, 7)}
		q := cloud.Question{May: cloud.Filter{All: true}, In: week}
		for _, project := range []string{"p", "q"} {
			row, _, err := h.server.Next(context.Background(), project, q, cloud.Place{})
			if err != nil || row.SetAside != 0 {
				t.Fatalf("seed %d: %d are set aside, %v", seed, row.SetAside, err)
			}
			got := map[cloud.Account]int64{}
			for _, u := range row.Tokens {
				got[u.Account] += u.Counts[cloud.Total]
			}
			for account, n := range got {
				counted += n
				if most := h.may[project+" "+string(account)]; n > most {
					t.Fatalf("seed %d: %s has %d of a %s account, and at most %d can be right", seed, project, n, account, most)
				}
			}
		}
		worked += h.worked
		for v, n := range h.seen {
			seen[v] += n
		}
		for _, lost := range []map[projects.Reason]int{h.left, h.Lost()} {
			for why, n := range lost {
				left[why] += n
			}
		}
	}
	t.Logf("%d of %d counted; %v; %v", counted, worked, seen, left)
	if counted < worked/20 || seen[cloud.Accepted] == 0 || seen[cloud.Outside] == 0 {
		t.Error("too little counts to prove anything")
	}
	for _, why := range []projects.Reason{projects.SetBack, projects.BeforeRun, projects.Midnight, projects.NotCovered, projects.OtherOrganisation, projects.OwnWithoutYes, projects.NoYes, projects.NoLook} {
		if left[why] == 0 {
			t.Errorf("it never happened that %s", why)
		}
	}
}

// The words for the numbers and the verdicts are the same on both sides.
func TestTheServerHasTheSameWords(t *testing.T) {
	for ours, its := range map[string]string{
		string(usage.KindTotal): string(cloud.Total), string(usage.KindInput): string(cloud.Input), string(usage.KindOutput): string(cloud.Output),
		string(usage.KindCacheRead): string(cloud.CacheRead), string(usage.KindCacheWrite): string(cloud.CacheWrite),
		string(projects.Company): string(cloud.Company), string(projects.Own): string(cloud.Personal),
		string(projects.Accepted): string(cloud.Accepted), string(projects.Unreadable): string(cloud.Unreadable), string(projects.Outside): string(cloud.Outside),
		string(projects.Late): string(cloud.Late), string(projects.Ahead): string(cloud.Ahead), string(projects.Stale): string(cloud.Stale),
	} {
		if ours != its {
			t.Errorf("%q is %q there", ours, its)
		}
	}
}

// Small steps of the clock stay under a second against the moment that they are compared
// with. A look brings a new moment, so more than a second can add up. Work from before a
// yes, or from before a move, then seems to be from after it. The server cannot see that.
func TestSmallStepsHideNoOldWork(t *testing.T) {
	for _, moves := range []bool{false, true} {
		for _, shape := range []projects.Shape{projects.Difference, projects.Total} {
			for _, restart := range []bool{false, true} {
				for _, looks := range []int{0, 5} { // Before the work, and between it and the yes.
					h := newHistory(t, 1)
					h.set = 0
					h.Book = projects.Open(projects.Kept{}, h.now())
					h.terms.Yes = nil
					if looks > 0 {
						h.terms.Yes = []projects.Yes{yes(nil, repository("other", api))}
					}
					h.Use(h.terms)
					h.begin("s", "codex")
					h.since += 10 * second
					for range looks {
						h.set += 600 * time.Millisecond
						h.See(h.now())
						h.End() // So that the next look begins another run.
						h.looks()
					}
					h.set += 900 * time.Millisecond
					h.See(h.now())
					old := delta("", 40, h.wall())
					if shape == projects.Total {
						start := h.wall().Add(-second)
						old = projects.Point{Shape: shape, Counts: total(40), Start: start, Before: &projects.Before{Start: start, End: h.wall(), Arrived: h.now()}}
					}
					h.since += 100 * time.Millisecond
					if looks == 0 {
						h.set = -900 * time.Millisecond
						h.See(h.now())
					}
					for range looks {
						h.End()
						h.looks()
						h.set -= 600 * time.Millisecond
						h.See(h.now())
					}
					if restart {
						h.Book = projects.Open(h.Kept(), h.now())
						h.Check("s", folder(web))
					}
					if moves {
						h.move("q")
						h.since += 10 * time.Millisecond
					}
					h.agree()
					h.looks()
					h.since += 2 * second
					s := &running{id: "s", late: []chunk{{point: func(projects.Moment) projects.Point { return old }, may: true, link: h.link, yes: h.terms.Yes}}}
					h.say(s)
					h.send()
					if h.Why("s") != "" || h.seen[cloud.Accepted] > 0 || h.Lost()[projects.BeforeRun] != 1 {
						t.Errorf("moves %v, shape %v, restart %v, %d looks: %v, lost %v, %q", moves, shape, restart, looks, h.seen, h.Lost(), h.Why("s"))
					}
					// The session goes on, and its later work counts.
					h.since += minute
					start := h.wall()
					h.since += minute
					s.late = append(s.late, chunk{point: func(projects.Moment) projects.Point { return delta("", 7, start) }, may: true, link: h.link, yes: h.terms.Yes})
					h.say(s)
					h.send()
					if h.seen[cloud.Accepted] != 1 {
						t.Errorf("moves %v, shape %v, restart %v, %d looks: the later work is %v", moves, shape, restart, looks, h.seen)
					}
				}
			}
		}
	}
}

// A session is reserved while the time of day is a little behind that of the start of the
// run. It goes ahead and back again between two looks at the clock, and stays within the
// second that is allowed. Work from then is still from before the yes, or the move.
func TestASessionThatBeganOnTheSlowSide(t *testing.T) {
	for _, moves := range []bool{false, true} {
		for _, restart := range []bool{false, true} {
			h := newHistory(t, 1)
			h.terms.Yes = []projects.Yes{yes(nil, repository("other", api))}
			h.Use(h.terms)
			h.since = second
			h.looks()
			base := h.set
			h.set = base - 900*time.Millisecond
			h.begin("s", "codex")
			h.since += 10 * second
			h.set = base + 900*time.Millisecond // Nobody looks at the clock now.
			old, link := delta("", 40, h.wall()), h.link
			h.since += 100 * time.Millisecond
			h.set = base - 900*time.Millisecond
			h.See(h.now())
			if restart {
				h.Book = projects.Open(h.Kept(), h.now())
				h.Check("s", folder(web))
			}
			if moves {
				h.move("q")
			}
			h.since += 10 * time.Millisecond
			h.agree()
			h.looks()
			h.since += 2 * second
			h.say(&running{id: "s", late: []chunk{{point: func(projects.Moment) projects.Point { return old }, link: link}}})
			h.send()
			if h.Why("s") != "" || h.seen[cloud.Accepted] > 0 || h.Lost()[projects.BeforeRun] != 1 {
				t.Errorf("moves %v, restart %v: %v, lost %v, %q", moves, restart, h.seen, h.Lost(), h.Why("s"))
			}
		}
	}
}
