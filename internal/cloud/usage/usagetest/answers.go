package usagetest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// Everybody is a whole answer about people, in the order of their ids.
type Everybody struct {
	People []usage.PersonUse
	Tokens []usage.Use // the sum, for somebody who may see all
}

// Member is a row of a project.
type Member struct {
	Person   string
	Tokens   []usage.Use
	SetAside int
}

// Project is a whole answer about one project.
type Project struct {
	Project string
	People  []Member
	Tokens  []usage.Use // the sum of what the reader sees for their role
}

// AskPeople gives all rows and the total.
func AskPeople(ctx context.Context, r *usage.Reports, q usage.Question) (Everybody, error) {
	var out Everybody
	for after := ""; ; {
		one, found, err := r.Next(ctx, q, after)
		if err != nil {
			return Everybody{}, err
		}
		if !found {
			break
		}
		out.People, after = append(out.People, one), one.Person
	}
	var err error
	out.Tokens, err = r.Total(ctx, q)
	return out, err
}

// AskWork gives all rows, with the total of each project.
func AskWork(ctx context.Context, p *usage.Projects, project string, q usage.Question) (out []Project, err error) {
	for after := (usage.Place{}); ; {
		one, found, err := p.Next(ctx, project, q, after)
		if err != nil {
			return nil, err
		}
		if !found {
			return out, nil
		}
		if one.Project != after.Project {
			total, seen, err := p.Total(ctx, one.Project, q)
			if err != nil || !seen {
				return nil, fmt.Errorf("the total of a project that has a row: %v, %w", seen, err)
			}
			out = append(out, Project{Project: one.Project, Tokens: total})
		}
		last := &out[len(out)-1]
		last.People, after = append(last.People, Member{one.Person, one.Tokens, one.SetAside}), one.Place
	}
}

// The rest of this file is the judge of the answers: it keeps all facts and then adds them
// up. That is simple, and needs as much memory as there are facts.

type used struct {
	service string
	account usage.Account
	tally   usage.Tally
}

func judgeSum(all []used) (out []usage.Use) {
	groups := map[[2]string][]usage.Tally{}
	for _, u := range all {
		g := [2]string{u.service, string(u.account)}
		groups[g] = append(groups[g], u.tally)
	}
	for _, g := range slices.SortedFunc(maps.Keys(groups), func(a, b [2]string) int { return slices.Compare(a[:], b[:]) }) {
		sum, large := usage.Use{Service: g[0], Account: usage.Account(g[1]), Counts: usage.Counts{}, Complete: true}, map[usage.Kind]bool{}
		for _, t := range groups[g] {
			_, total := t.Counts[usage.Total]
			sum.Complete = sum.Complete && t.Complete && total && (t.Tops == nil || maps.Equal(t.Counts, t.Tops))
			for kind, n := range t.Counts {
				if large[kind] = large[kind] || n > math.MaxInt64-sum.Counts[kind]; !large[kind] {
					sum.Counts[kind] += n
				}
			}
		}
		for kind, is := range large {
			if is {
				delete(sum.Counts, kind)
				sum.Complete = false
			}
		}
		out = append(out, sum)
	}
	return out
}

func judgeLimits(limits []usage.Reading) (out []usage.Reading) {
	slices.SortFunc(limits, func(a, b usage.Reading) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Account, b.Account),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.Window, b.Window), a.ResetsAt.Compare(b.ResetsAt))
	})
	var first usage.Reading
	for _, r := range limits {
		near := 2 * time.Minute
		if r.Window > 0 {
			near = min(near, r.Window/2)
		}
		same := len(out) > 0 && r.Service == first.Service && r.Account == first.Account && r.Name == first.Name && r.Window == first.Window
		if !same || !r.ResetsAt.Equal(first.ResetsAt) && (first.ResetsAt.IsZero() || r.ResetsAt.Sub(first.ResetsAt) > near) {
			out, first = append(out, r), r
			continue
		}
		p := &out[len(out)-1]
		if r.Used != nil && (p.Used == nil || *r.Used > *p.Used) {
			p.Used = r.Used
		}
		p.ResetsAt, p.Applies = r.ResetsAt, p.Applies && r.Applies
	}
	return out
}

func judgePeople(all []usage.Kept, q usage.Question) (out Everybody) {
	facts := map[string][]usage.Kept{}
	for _, k := range all {
		if q.LetsReport(k) {
			facts[k.Person] = append(facts[k.Person], k)
		}
	}
	var every []used
	for _, person := range slices.Sorted(maps.Keys(facts)) {
		one, days, tokens, limits := usage.PersonUse{Person: person}, map[time.Time]bool{}, []used(nil), []usage.Reading(nil)
		for _, k := range facts[person] {
			if k.SetAside {
				one.SetAside++
				continue
			}
			for _, at := range k.Seen {
				if q.In.Has(at) {
					days[at.Truncate(24*time.Hour)] = true
				}
			}
			switch f := k.Fact.(type) {
			case usage.Tokens:
				tokens = append(tokens, used{f.Service, f.Account, f.Tally})
			case usage.Limit:
				limits = append(limits, usage.Reading(f))
			}
		}
		one.Days, one.Tokens, one.Limits = len(days), judgeSum(tokens), judgeLimits(limits)
		out.People, every = append(out.People, one), append(every, tokens...)
	}
	if q.May.All {
		out.Tokens = judgeSum(every)
	}
	return out
}

func judgeWork(all []usage.Entry, project string, q usage.Question) (out []Project) {
	entries := map[string]map[string][]usage.Entry{}
	for _, e := range all {
		if q.LetsEntry(project, e) {
			if entries[e.Project] == nil {
				entries[e.Project] = map[string][]usage.Entry{}
			}
			entries[e.Project][e.Person] = append(entries[e.Project][e.Person], e)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		one, every := Project{Project: id}, []used(nil)
		since, admin := q.May.Projects[id]
		for _, person := range slices.Sorted(maps.Keys(entries[id])) {
			member, tokens := Member{Person: person}, []used(nil)
			for _, e := range entries[id][person] {
				if e.SetAside {
					member.SetAside++
					continue
				}
				u := used{e.Service, e.Account, e.Tally}
				if tokens = append(tokens, u); q.May.All || admin && e.First.After(since) {
					every = append(every, u)
				}
			}
			member.Tokens = judgeSum(tokens)
			one.People = append(one.People, member)
		}
		one.Tokens = judgeSum(every)
		out = append(out, one)
	}
	return out
}

// written shows an answer with the numbers behind its pointers.
func written(answer any) string {
	text, err := json.Marshal(answer)
	return fmt.Sprintf("%s%v", text, err)
}

// dice makes facts that are often nearly the same.
type dice struct{ *rand.Rand }

func (d dice) tally() usage.Tally {
	counts := func() usage.Counts {
		out := usage.Counts{}
		for _, kind := range usage.Kinds() {
			switch d.IntN(12) {
			case 0:
			case 1:
				out[kind] = math.MaxInt64 - int64(d.IntN(3))
			case 2:
				out[kind] = 1<<49 - 1 + int64(d.IntN(2))
			default:
				out[kind] = int64(d.IntN(4))
			}
		}
		return out
	}
	t := usage.Tally{Counts: counts(), Complete: d.IntN(8) > 0}
	switch d.IntN(4) {
	case 0:
		if t.Tops = counts(); len(t.Tops) == 0 {
			t.Tops = nil // A store does not tell these two apart.
		}
	case 1:
		if len(t.Counts) > 0 {
			t.Tops = maps.Clone(t.Counts)
		}
	}
	return t
}

func (d dice) use() (service string, account usage.Account) {
	return []string{"claude", "claude", "codex"}[d.IntN(3)], []usage.Account{usage.Company, usage.Personal}[d.IntN(2)]
}

// somebody is one of 13 people, and p10 is before p2.
func (d dice) somebody() string { return fmt.Sprint("p", d.IntN(13)) }

func (d dice) at() time.Time {
	return Monday.Add(time.Duration(d.IntN(4*24*60)) * time.Minute)
}

func (d dice) period() usage.Period {
	from := d.IntN(5) - 1
	return days(from, from+1+d.IntN(4))
}

func (d dice) report(i int) usage.Kept {
	k := usage.Kept{Person: d.somebody(), ID: fmt.Sprint("r", i), Seen: []time.Time{d.at()}, SetAside: d.IntN(15) == 0, Fact: usage.Active{}}
	service, account := d.use()
	switch d.IntN(5) {
	case 0:
	case 1, 2:
		l := usage.Limit{Service: service, Account: account, Name: []string{"", "week"}[d.IntN(2)], Window: []time.Duration{0, time.Minute, 24 * 7 * time.Hour}[d.IntN(3)], Applies: d.IntN(6) > 0}
		if d.IntN(4) > 0 {
			n := float64(d.IntN(5))
			l.Used = &n
		}
		if d.IntN(4) > 0 {
			l.ResetsAt = Monday.Add(120*time.Hour + time.Duration(d.IntN(12))*25*time.Second)
		}
		for range d.IntN(3) { // Only a limit is read on several days.
			k.Seen = append(k.Seen, k.Seen[len(k.Seen)-1].AddDate(0, 0, 1))
		}
		k.Fact = l
	default:
		k.Fact = usage.Tokens{Service: service, Account: account, Tally: d.tally()}
	}
	return k
}

func (d dice) entry(i int) usage.Entry {
	service, account := d.use()
	first := d.at()
	return usage.Entry{
		Source: usage.Source{Person: d.somebody(), Installation: "laptop"}, Account: account,
		Series: usage.Series{Session: fmt.Sprint(i), Service: service, Model: "m", Day: first.Truncate(24 * time.Hour), Project: fmt.Sprint("project", d.IntN(12)), Repository: "r", Run: "1"},
		Sample: usage.Sample{Clock: "c", Server: Monday}, First: first, Last: first, SetAside: d.IntN(15) == 0, Tally: d.tally(),
	}
}

func (d dice) filter() usage.Filter {
	f := usage.Filter{All: d.IntN(3) == 0}
	if d.IntN(3) > 0 {
		f.Owner = d.somebody()
	}
	if d.IntN(3) > 0 {
		f.Projects = map[string]time.Time{}
		for range d.IntN(6) {
			f.Projects[fmt.Sprint("project", d.IntN(13))] = d.at()
		}
	}
	return f
}

const rounds, asked = 6, 60

func answersAboutPeople(t *testing.T, fresh Fresh[usage.ReportStore]) {
	d := dice{rand.New(rand.NewPCG(3, 4))}
	rows, sums := 0, 0
	for range rounds {
		s, all := fresh.one(t), []usage.Kept(nil)
		if err := s.WriteReports(t.Context(), func(tx usage.ReportTx) error {
			for i := range 250 {
				all = append(all, d.report(i))
				if err := tx.PutReport(all[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for range asked {
			q := usage.Question{May: d.filter(), In: d.period()}
			if d.IntN(3) == 0 {
				q.Person = d.somebody()
			}
			want := judgePeople(all, q)
			got, err := AskPeople(t.Context(), usage.NewReports(s), q)
			if err != nil || written(got) != written(want) {
				t.Fatalf("%+v: %v\n got %s\nwant %s", q, err, written(got), written(want))
			}
			rows, sums = rows+len(want.People), sums+len(want.Tokens)
		}
	}
	if rows < 500 || sums < 100 {
		t.Errorf("it saw only %d rows and %d sums", rows, sums)
	}
}

func answersAboutWork(t *testing.T, fresh Fresh[Place]) {
	d := dice{rand.New(rand.NewPCG(5, 6))}
	rows, sums := 0, 0
	for range rounds {
		s, all := fresh.one(t), []usage.Entry(nil)
		if err := s.WriteProjects(t.Context(), func(tx usage.ProjectTx) error {
			for i := range 250 {
				all = append(all, d.entry(i))
				if err := tx.PutEntry(all[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		p := begin(t, s, "c", nil)
		for range asked {
			q, project := usage.Question{May: d.filter(), In: d.period()}, ""
			if d.IntN(3) == 0 {
				q.Person = d.somebody()
			}
			if d.IntN(3) == 0 {
				project = fmt.Sprint("project", d.IntN(13))
			}
			want := judgeWork(all, project, q)
			got, err := AskWork(t.Context(), p, project, q)
			if err != nil || written(got) != written(want) {
				t.Fatalf("%q %+v: %v\n got %s\nwant %s", project, q, err, written(got), written(want))
			}
			for _, one := range want {
				rows, sums = rows+len(one.People), sums+len(one.Tokens)
			}
		}
	}
	if rows < 500 || sums < 100 {
		t.Errorf("it saw only %d rows and %d sums", rows, sums)
	}
}

// large are numbers of which two make a sum, and three do not. Whoever adds them up in parts
// has to see that too, and may not fail over it.
var large = usage.Tally{Counts: usage.Counts{usage.Total: 1<<62 - 1, usage.Input: 1}, Complete: true}

func largeNumbersOfPeople(t *testing.T, fresh Fresh[usage.ReportStore]) {
	for n := 2; n <= 3; n++ {
		s, all := fresh.one(t), []usage.Kept(nil)
		if err := s.WriteReports(t.Context(), func(tx usage.ReportTx) error {
			for i := range n {
				all = append(all, usage.Kept{Person: "ann", ID: fmt.Sprint(i), Seen: []time.Time{Monday}, Fact: usage.Tokens{Service: "claude", Account: usage.Company, Tally: large}})
				if err := tx.PutReport(all[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		q := usage.Question{May: usage.Filter{All: true}, In: days(0, 1)}
		got, err := AskPeople(t.Context(), usage.NewReports(s), q)
		if want := judgePeople(all, q); err != nil || written(got) != written(want) {
			t.Errorf("%d numbers: %v\n got %s\nwant %s", n, err, written(got), written(want))
		}
	}
}

func largeNumbersOfWork(t *testing.T, fresh Fresh[Place]) {
	for n := 2; n <= 3; n++ {
		s, all := fresh.one(t), []usage.Entry(nil)
		if err := s.WriteProjects(t.Context(), func(tx usage.ProjectTx) error {
			for i := range n {
				all = append(all, usage.Entry{
					Source: usage.Source{Person: "ann", Installation: "laptop"}, Account: usage.Company,
					Series: usage.Series{Session: fmt.Sprint(i), Service: "claude", Model: "m", Day: Monday, Project: "project", Repository: "r", Run: "1"},
					Sample: usage.Sample{Clock: "c", Server: Monday}, First: Monday, Last: Monday, Tally: large,
				})
				if err := tx.PutEntry(all[i]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		q := usage.Question{May: usage.Filter{All: true}, In: days(0, 1)}
		got, err := AskWork(t.Context(), begin(t, s, "c", nil), "project", q)
		if want := judgeWork(all, "project", q); err != nil || written(got) != written(want) {
			t.Errorf("%d numbers: %v\n got %s\nwant %s", n, err, written(got), written(want))
		}
	}
}
