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
	waiting []projects.Record // the latest copy of each series
	old     []projects.Record // copies that went out before
	may     map[string]int64  // what can count at most, by project and account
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
	late       []func(arrived projects.Moment) projects.Point
}

func newHistory(t *testing.T, seed uint64) *history {
	h := &history{
		bench: newBench(t), Rand: rand.New(rand.NewPCG(seed, 1)), store: &memory.Store{},
		may: map[string]int64{}, seen: map[cloud.Verdict]int{}, left: map[projects.Reason]int{},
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
func (h *history) work(s *running) {
	account, whose := "", projects.Own
	if s.service == "claude" {
		if account = []string{"ours", "mine", "theirs"}[h.IntN(3)]; account == "ours" {
			whose = projects.Company
		}
	}
	h.since += time.Duration(1+h.IntN(300)) * second
	n := int64(1 + h.IntN(100))
	h.worked += n
	if s.made += n; account != "theirs" && slices.ContainsFunc(h.terms.Yes, func(y projects.Yes) bool {
		return y.Repositories[0] == h.linked()
	}) && (whose == projects.Company || h.terms.Personal[s.service] != "") {
		h.may[h.place+" "+string(whose)] += n
	}
	end, made, start := h.wall(), s.made, s.last
	s.last = end
	s.late = append(s.late, func(arrived projects.Moment) projects.Point {
		switch s.service {
		case "claude":
			return delta(account, n, start)
		case "codex":
			return s.reads(made, end, arrived)
		}
		return projects.Point{Shape: projects.Call, Counts: total(n)}
	})
}

// say gives what a tool has said by now.
func (h *history) say(s *running) {
	m := projects.Message{Arrived: h.now()}
	for _, point := range s.late {
		m.Points = append(m.Points, point(m.Arrived))
	}
	s.late = nil
	for _, r := range h.Take(s.id, m, m.Arrived) {
		h.waiting = append(slices.DeleteFunc(h.waiting, func(o projects.Record) bool {
			return o.Session == r.Session && o.Run == r.Run && o.Day == r.Day
		}), r)
	}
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
		records[i] = sent(h.t, r)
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
		h.Answer(batch[i], projects.Verdict(v))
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

func (h *history) step() {
	h.since += time.Duration(h.IntN(120_000)) * time.Millisecond
	h.See(h.now())
	switch n := h.IntN(300); {
	case n < 30 && len(h.open) < 4:
		h.start()
	case n < 120 && len(h.open) > 0:
		h.work(h.open[h.IntN(len(h.open))])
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
	case n > 293 && len(h.open) > 0:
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
		for range 400 {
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
