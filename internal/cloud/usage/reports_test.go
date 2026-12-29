package usage_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
	"github.com/arafathusayn/herdsman/internal/usage/report"
)

var (
	ctx    = context.Background()
	monday = usagetest.Monday
	week   = usage.Period{From: monday, To: monday.AddDate(0, 0, 7)}
	all    = usage.Filter{All: true}
)

func TestTheMemoryIsAStore(t *testing.T) {
	usagetest.Reports(t, func(*testing.T) (usage.ReportStore, func() usage.ReportStore) {
		s := &memory.Store{}
		return s, func() usage.ReportStore { return s }
	})
	usagetest.Projects(t, func(*testing.T) (usagetest.Place, func() usagetest.Place) {
		s := &memory.Store{}
		return s, func() usagetest.Place { s = s.Again(); return s }
	})
}

func tokens(id string, at time.Duration, total, input int64, complete bool) usage.Report {
	return usage.Report{ID: id, Time: monday.Add(at), Fact: usage.Tokens{Service: "claude", Account: usage.Personal,
		Tally: usage.Tally{Counts: usage.Counts{usage.Total: total, usage.Input: input}, Complete: complete}}}
}

func reading(id string, at time.Duration, used float64, reset time.Duration) usage.Report {
	return usage.Report{ID: id, Time: monday.Add(at), Fact: usage.Limit{Service: "claude", Account: usage.Company, Name: "seven_day",
		Window: 7 * 24 * time.Hour, Used: &used, ResetsAt: monday.Add(reset), Applies: true}}
}

func keep(t testing.TB, r *usage.Reports, person string, reports ...usage.Report) {
	t.Helper()
	if refused, err := r.Keep(ctx, person, reports); refused != 0 || err != nil {
		t.Fatalf("%d refused, %v", refused, err)
	}
}

func ask(t testing.TB, r *usage.Reports, q usage.Question) usagetest.Everybody {
	t.Helper()
	if q.In == (usage.Period{}) {
		q.In = week
	}
	got, err := usagetest.AskPeople(ctx, r, q)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// text shows an answer with the numbers behind its pointers.
func text(e usagetest.Everybody) string {
	var b strings.Builder
	for _, p := range e.People {
		fmt.Fprintf(&b, "%s: %d days, %d aside, %v", p.Person, p.Days, p.SetAside, p.Tokens)
		for _, l := range p.Limits {
			used := "?"
			if l.Used != nil {
				used = fmt.Sprint(*l.Used)
			}
			fmt.Fprintf(&b, " [%s %s %q %s %s until %s %v]", l.Service, l.Account, l.Name, l.Window, used, l.ResetsAt.Format(time.RFC3339Nano), l.Applies)
		}
		b.WriteString("; ")
	}
	return fmt.Sprintf("%sall %v", &b, e.Tokens)
}

func permutations[T any](all []T) [][]T {
	if len(all) < 2 {
		return [][]T{all}
	}
	var out [][]T
	for i := range all {
		rest := slices.Delete(slices.Clone(all), i, i+1)
		for _, p := range permutations(rest) {
			out = append(out, append([]T{all[i]}, p...))
		}
	}
	return out
}

func TestTheOrderOfArrivalDoesNotMatter(t *testing.T) {
	hour := time.Hour
	other := tokens("a", 9*hour, 500, 5, true)
	other.Fact = usage.Tokens{Service: "codex", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 500}}}
	company := tokens("a", 9*hour, 500, 5, true)
	company.Fact = usage.Tokens{Service: "claude", Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 500}}}
	active := usage.Report{ID: "a", Time: monday, Fact: usage.Active{}}
	notTheLimit := reading("l", 9*hour, 40, 90*hour)
	changed := notTheLimit.Fact.(usage.Limit)
	changed.Applies = false
	notTheLimit.Fact = changed
	use := func(total, input int64, complete bool) string {
		sum := fmt.Sprintf("[{claude personal map[input:%d total:%d] %v}]", input, total, complete)
		return "ann: 1 days, 0 aside, " + sum + "; all " + sum
	}
	aside := "ann: 0 days, 1 aside, []; all []"
	for _, c := range []struct {
		name    string
		reports []usage.Report
		want    string
	}{
		{"100, 150, 100 is 150 once", []usage.Report{tokens("a", 9*hour, 100, 10, true), tokens("a", 10*hour, 150, 15, true), tokens("a", 9*hour, 100, 10, true)}, use(150, 15, true)},
		{"two computers are two", []usage.Report{tokens("mac", 9*hour, 100, 10, true), tokens("pc", 9*hour, 150, 15, true), tokens("mac", 9*hour, 100, 10, true)}, use(250, 25, true)},
		{"missing once is missing", []usage.Report{tokens("a", 9*hour, 100, 10, false), tokens("a", 10*hour, 150, 15, true), tokens("a", 11*hour, 160, 16, true)}, use(160, 16, false)},
		{"the larger total wins whole", []usage.Report{tokens("a", 9*hour, 100, 99, true), tokens("a", 10*hour, 150, 15, true), tokens("a", 11*hour, 120, 98, true)}, use(150, 15, true)},
		{"one total with other parts is not sure", []usage.Report{
			{ID: "a", Time: monday.Add(9 * hour), Fact: usage.Tokens{Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 150, usage.Input: 20, usage.Output: 1}, Complete: true}}},
			{ID: "a", Time: monday.Add(9 * hour), Fact: usage.Tokens{Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 150, usage.Input: 10, usage.Output: 7}, Complete: true}}},
			tokens("a", 8*hour, 100, 99, true),
		}, "ann: 1 days, 0 aside, [{claude personal map[input:20 output:1 total:150] false}]; all [{claude personal map[input:20 output:1 total:150] false}]"},
		{"another service is set aside", []usage.Report{tokens("a", 9*hour, 100, 10, true), other, tokens("a", 10*hour, 150, 15, true)}, aside},
		{"another account is set aside", []usage.Report{tokens("a", 9*hour, 100, 10, true), company, tokens("a", 10*hour, 150, 15, true)}, aside},
		{"another kind is set aside", []usage.Report{tokens("a", 9*hour, 100, 10, true), active, tokens("a", 10*hour, 150, 15, true)}, aside},
		{"another day is set aside", []usage.Report{tokens("a", 9*hour, 100, 10, true), tokens("a", 30*hour, 150, 15, true), tokens("a", 60*hour, 1, 1, true)}, aside},
		{"activity on another day too", []usage.Report{active, active, {ID: "a", Time: monday.Add(24 * hour), Fact: usage.Active{}}}, aside},
		{"a limit is read again on another day", []usage.Report{reading("l", 9*hour, 40, 90*hour), reading("l", 33*hour, 40, 90*hour), reading("l", 10*hour, 40, 90*hour), active},
			"ann: 2 days, 0 aside, [] [claude company \"seven_day\" 168h0m0s 40 until 2026-12-31T18:00:00Z true]; all []"},
		{"a limit with another number is set aside", []usage.Report{reading("l", 9*hour, 40, 90*hour), reading("l", 9*hour, 41, 90*hour), reading("l", 10*hour, 40, 90*hour)}, aside},
		{"a limit with another reset too", []usage.Report{reading("l", 9*hour, 40, 90*hour), reading("l", 9*hour, 40, 91*hour)}, aside},
		{"a limit with another state too", []usage.Report{reading("l", 9*hour, 40, 90*hour), notTheLimit}, aside},
		{"near resets are one period", []usage.Report{reading("k", 9*hour, 40, 90*hour), reading("l", 10*hour, 60, 90*hour+time.Minute), reading("m", 11*hour, 50, 90*hour+3*time.Minute), reading("n", 11*hour, 30, 90*hour+2*time.Minute)},
			"ann: 1 days, 0 aside, [] [claude company \"seven_day\" 168h0m0s 60 until 2026-12-31T18:02:00Z true] [claude company \"seven_day\" 168h0m0s 50 until 2026-12-31T18:03:00Z true]; all []"},
	} {
		for _, order := range permutations(c.reports) {
			one, each := usage.NewReports(&memory.Store{}), usage.NewReports(&memory.Store{})
			keep(t, one, "ann", order...)
			for _, r := range order {
				keep(t, each, "ann", r)
			}
			for _, r := range []*usage.Reports{one, each} {
				if got := text(ask(t, r, usage.Question{May: all})); got != c.want {
					t.Fatalf("%s:\n got %s\nwant %s\nfor %+v", c.name, got, c.want, order)
				}
			}
		}
	}
}

// What is set aside shows on each of its days, whichever copy came first.
func TestWhatIsSetAsideHasTheSameDaysInEachOrder(t *testing.T) {
	for _, order := range permutations([]usage.Report{tokens("a", time.Hour, 1, 1, true), tokens("a", 30*time.Hour, 2, 1, true), tokens("a", 60*time.Hour, 3, 1, true)}) {
		r := usage.NewReports(&memory.Store{})
		keep(t, r, "ann", order...)
		for i := range 3 {
			from := monday.AddDate(0, 0, i)
			if got := ask(t, r, usage.Question{May: all, In: usage.Period{From: from, To: from.AddDate(0, 0, 1)}}); len(got.People) != 1 || got.People[0].SetAside != 1 {
				t.Fatalf("day %d of %+v: %s", i, order, text(got))
			}
		}
	}
}

// events is a report.Events.
type events []report.Event

func (e events) Each(take func(report.Event)) (report.Skipped, error) {
	for _, each := range e {
		take(each)
	}
	return report.Skipped{}, nil
}

type nobody struct{}

func (nobody) Emails() ([]string, error) { return nil, nil }

// local writes a report as the Collector on the own computer would have kept it.
func local(person string, r usage.Report) report.Event {
	e := report.Event{ID: r.ID, Email: person + "@example.com", Subject: person, Time: r.Time}
	switch f := r.Fact.(type) {
	case usage.Active:
		e.Fact = report.Active{}
	case usage.Limit:
		e.Fact = report.Limit{Service: f.Service, Company: f.Account == usage.Company, Name: f.Name, Window: f.Window, Used: f.Used, ResetsAt: f.ResetsAt, Applies: f.Applies}
	case usage.Tokens:
		counts := map[report.Kind]int64{}
		for kind, n := range f.Counts {
			counts[report.Kind(kind)] = n
		}
		e.Fact = report.Tokens{Service: f.Service, Personal: f.Account == usage.Personal, Counts: counts, Complete: f.Complete}
	}
	return e
}

// The Cloud and the report on the own computer were written apart. For the same facts,
// with repeats, growth, contradictions and any order, they give the same numbers.
func TestTheCloudAddsUpAsTheLocalReportDoes(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func(n int) int { return rng.IntN(n) }
	contradictions, notSure, shared := 0, 0, 0
	for round := range 4000 {
		store := usage.NewReports(&memory.Store{})
		var kept events
		for range 1 + pick(14) {
			person := []string{"ann", "bob"}[pick(2)]
			r := usage.Report{ID: fmt.Sprint(pick(5)), Time: monday.Add(time.Duration(pick(10)) * 5 * time.Hour)}
			account := []usage.Account{usage.Personal, usage.Personal, usage.Company}[pick(3)]
			service := []string{"claude", "claude", "codex"}[pick(3)]
			switch pick(4) {
			case 0:
				r.ID, r.Fact = "active"+r.ID, usage.Active{}
			case 1:
				l := usage.Limit{Service: service, Account: usage.Company, Name: "x", Window: []time.Duration{0, time.Minute, 7 * 24 * time.Hour}[pick(3)], Applies: pick(5) > 0}
				if pick(4) > 0 {
					used := float64(pick(4))
					l.Used = &used
				}
				if pick(4) > 0 {
					l.ResetsAt = monday.Add(100*time.Hour + time.Duration(pick(9))*30*time.Second)
				}
				r.Fact = l
			default:
				counts := usage.Counts{}
				for _, kind := range usage.Kinds() {
					if pick(4) > 0 {
						counts[kind] = int64(pick(3))
					}
				}
				r.Fact = usage.Tokens{Service: service, Account: account, Tally: usage.Tally{Counts: counts, Complete: pick(6) > 0}}
			}
			kept = append(kept, local(person, r))
			keep(t, store, person, r)
		}
		rng.Shuffle(len(kept), func(i, j int) { kept[i], kept[j] = kept[j], kept[i] })
		year, number := monday.ISOWeek()
		want, err := report.Make(kept, nobody{}, report.Week{Year: year, Number: number}, report.Bounds{Near: 0, Low: math.Inf(1)})
		if err != nil {
			t.Fatal(err)
		}
		got := ask(t, store, usage.Question{May: all})

		days, uses, near, aside := []string{}, []string{}, []string{}, 0
		for _, p := range got.People {
			if p.Days > 0 {
				days = append(days, fmt.Sprint(p.Person, p.Days))
			}
			aside += p.SetAside
			for _, u := range p.Tokens {
				if u.Account == usage.Personal {
					uses = append(uses, fmt.Sprint(p.Person, u.Service, u.Counts, u.Complete))
					if !u.Complete {
						notSure++
					}
				}
			}
			for _, l := range p.Limits {
				if l.Used != nil {
					near = append(near, fmt.Sprint(p.Person, l.Service, l.Name, l.Window, *l.Used, l.ResetsAt))
				}
			}
		}
		wantDays, wantUses, wantNear := []string{}, []string{}, []string{}
		person := func(email string) string { return strings.TrimSuffix(email, "@example.com") }
		for _, p := range want.Seen {
			wantDays = append(wantDays, fmt.Sprint(person(p.Email), p.Days))
		}
		for _, u := range want.Personal {
			wantUses = append(wantUses, fmt.Sprint(person(u.Email), u.Service, u.Counts, u.Complete))
		}
		for _, l := range want.Close {
			wantNear = append(wantNear, fmt.Sprint(person(l.Email), l.Service, l.Name, l.Window, *l.Used, l.ResetsAt))
		}
		if !reflect.DeepEqual([][]string{days, uses, near}, [][]string{wantDays, wantUses, wantNear}) || aside != want.Contradictory {
			t.Fatalf("round %d:\n got %q %q %q %d\nwant %q %q %q %d\nof %+v", round, days, uses, near, aside, wantDays, wantUses, wantNear, want.Contradictory, kept)
		}
		contradictions += aside
		shared += len(near)
	}
	if contradictions == 0 || notSure == 0 || shared == 0 {
		t.Errorf("the rounds showed %d contradictions, %d sums that are not sure and %d limits", contradictions, notSure, shared)
	}
}

func TestASumThatIsTooLargeIsNotKnown(t *testing.T) {
	r := usage.NewReports(&memory.Store{})
	var many []usage.Report
	for i := range 1 << 13 { // 2^13 times 2^50 is one more than a sum can hold
		many = append(many, tokens(fmt.Sprint(i), time.Hour, 1<<50, 1, true))
	}
	keep(t, r, "ann", many...)
	if got := text(ask(t, r, usage.Question{May: all})); !strings.HasSuffix(got, "all [{claude personal map[input:8192] false}]") {
		t.Error(got)
	}
}

func TestWhatCannotBeRightIsRefusedAlone(t *testing.T) {
	limit := func(change func(*usage.Limit)) usage.Report {
		r := reading("x", time.Hour, 5, 90*time.Hour)
		l := r.Fact.(usage.Limit)
		change(&l)
		r.Fact = l
		return r
	}
	use := func(change func(*usage.Tokens)) usage.Report {
		r := tokens("x", time.Hour, 5, 5, true)
		f := r.Fact.(usage.Tokens)
		change(&f)
		r.Fact = f
		return r
	}
	number := func(n float64) *float64 { return &n }
	counts := tokens("x", time.Hour, 5, 5, true).Fact.(usage.Tokens)
	for name, bad := range map[string]usage.Report{
		"no id":                                 {Time: monday, Fact: usage.Active{}},
		"a long id":                             {ID: strings.Repeat("x", 321), Time: monday, Fact: usage.Active{}},
		"an id for a terminal":                  {ID: "\x1b[2J", Time: monday, Fact: usage.Active{}},
		"no fact":                               {ID: "x", Time: monday},
		"a pointer to a fact":                   {ID: "x", Time: monday, Fact: &counts},
		"a pointer to nothing":                  {ID: "x", Time: monday, Fact: (*usage.Tokens)(nil)},
		"a pointer to a limit":                  {ID: "x", Time: monday, Fact: &usage.Limit{Service: "claude", Account: usage.Company}},
		"no time":                               {ID: "x", Fact: usage.Active{}},
		"a time before 1970":                    {ID: "x", Time: time.Unix(0, 0), Fact: usage.Active{}},
		"no service":                            use(func(f *usage.Tokens) { f.Service = "" }),
		"no account":                            use(func(f *usage.Tokens) { f.Account = "" }),
		"another account":                       use(func(f *usage.Tokens) { f.Account = "shared" }),
		"fewer than none":                       use(func(f *usage.Tokens) { f.Counts = usage.Counts{usage.Input: -1} }),
		"an unknown kind":                       use(func(f *usage.Tokens) { f.Counts = usage.Counts{"x": 1} }),
		"tops from outside":                     use(func(f *usage.Tokens) { f.Tops = usage.Counts{} }),
		"a limit of nothing":                    limit(func(l *usage.Limit) { l.Service = "" }),
		"a limit of nobody":                     limit(func(l *usage.Limit) { l.Account = "" }),
		"a name for a terminal":                 limit(func(l *usage.Limit) { l.Name = "a\nb" }),
		"a name with a letter that nobody sees": limit(func(l *usage.Limit) { l.Name = "a\u200bb" }),
		"a name with half a letter":             limit(func(l *usage.Limit) { l.Name = "a\xc3" }),
		"a negative window":                     limit(func(l *usage.Limit) { l.Window = -1 }),
		"a negative use":                        limit(func(l *usage.Limit) { l.Used = number(-0.1) }),
		"a use without end":                     limit(func(l *usage.Limit) { l.Used = number(math.Inf(1)) }),
		"no number":                             limit(func(l *usage.Limit) { l.Used = number(math.NaN()) }),
		"a reset in the past":                   limit(func(l *usage.Limit) { l.ResetsAt = monday.Add(time.Hour) }),
		"a reset in year 10000":                 limit(func(l *usage.Limit) { l.ResetsAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }),
	} {
		r := usage.NewReports(&memory.Store{})
		refused, err := r.Keep(ctx, "ann", []usage.Report{tokens("good", time.Hour, 7, 7, true), bad, tokens("good", time.Hour, 8, 8, true)})
		if refused != 1 || err != nil {
			t.Errorf("%s: %d refused, %v", name, refused, err)
		}
		if got := ask(t, r, usage.Question{May: all}); len(got.Tokens) != 1 || got.Tokens[0].Counts[usage.Total] != 8 || got.People[0].SetAside != 0 {
			t.Errorf("%s: %s", name, text(got))
		}
	}
	if _, err := usage.NewReports(&memory.Store{}).Keep(ctx, "", []usage.Report{tokens("x", 0, 1, 1, true)}); err == nil {
		t.Error("a report of nobody is kept")
	}
}

// rc.1 bounds each number that a tool sends, and not their sum over a day. It loses what
// is refused, so every number that can be written counts.
func TestALargeNumberIsNotRefused(t *testing.T) {
	r := usage.NewReports(&memory.Store{})
	keep(t, r, "ann", tokens("a", time.Hour, 1<<50+1, 1<<50, true), tokens("b", time.Hour, math.MaxInt64-(1<<50+1), 0, true))
	if got := ask(t, r, usage.Question{May: all}); got.Tokens[0].Counts[usage.Total] != math.MaxInt64 || !got.Tokens[0].Complete {
		t.Error(text(got))
	}
}

// The names of two limits can differ after any number of bytes.
func TestALongNameOfALimitCountsWhole(t *testing.T) {
	long := func(id, end string, used float64) usage.Report {
		r := reading(id, time.Hour, used, 90*time.Hour)
		l := r.Fact.(usage.Limit)
		l.Name = strings.Repeat("x", 1<<20) + end
		r.Fact = l
		return r
	}
	r := usage.NewReports(&memory.Store{})
	keep(t, r, "ann", long("a", "1", 42), long("b", "2", 43))
	got := ask(t, r, usage.Question{May: all}).People[0].Limits
	if len(got) != 2 || *got[0].Used != 42 || *got[1].Used != 43 {
		t.Errorf("%d limits", len(got))
	}
}

// The same id under another person is another report, so nobody can touch what others sent.
func TestNobodyReachesTheReportsOfOthers(t *testing.T) {
	r := usage.NewReports(&memory.Store{})
	keep(t, r, "ann", tokens("a", time.Hour, 100, 10, true))
	keep(t, r, "bob", tokens("a", time.Hour, 900, 10, false), usage.Report{ID: "a", Time: monday, Fact: usage.Active{}})
	if got := text(ask(t, r, usage.Question{May: usage.Filter{Owner: "ann"}})); got != "ann: 1 days, 0 aside, [{claude personal map[input:10 total:100] true}]; all []" {
		t.Error(got)
	}
}

// brokenStore forgets the filter and every other condition.
type brokenStore struct{ *memory.Store }

func (s brokenStore) EachReport(ctx context.Context, _ usage.Question, take func(usage.Kept) error) error {
	return s.Store.EachReport(ctx, usage.Question{May: all, In: usage.Period{To: monday.AddDate(100, 0, 0)}}, take)
}

func (s brokenStore) EachEntry(ctx context.Context, _ string, _ usage.Question, take func(usage.Entry) error) error {
	return s.Store.EachEntry(ctx, "", usage.Question{May: all, In: usage.Period{To: monday.AddDate(100, 0, 0)}}, take)
}

func (s brokenStore) NextPerson(ctx context.Context, _ usage.Question, after string) (string, bool, error) {
	return s.Store.NextPerson(ctx, usage.Question{May: all, In: usage.Period{To: monday.AddDate(100, 0, 0)}}, after)
}

func (s brokenStore) NextWork(ctx context.Context, _ string, _ usage.Question, after usage.Place) (usage.Place, bool, error) {
	return s.Store.NextWork(ctx, "", usage.Question{May: all, In: usage.Period{To: monday.AddDate(100, 0, 0)}}, after)
}

func (s brokenStore) EachWork(ctx context.Context, project string, q usage.Question, take func(usage.Use, time.Time) error) error {
	return s.Store.EachWork(ctx, project, usage.Question{May: all, In: q.In, Person: q.Person}, take)
}

// Whatever others did, somebody's answer is the one of a Cloud that has only what they
// may see: no number, no person and no count tells them about the rest.
func TestAnAnswerShowsNothingOfWhatItLeavesOut(t *testing.T) {
	full := &memory.Store{}
	r := usage.NewReports(full)
	keep(t, r, "ann", tokens("a", time.Hour, 100, 10, true), reading("l", time.Hour, 5, 90*time.Hour))
	alone := usage.NewReports(&memory.Store{})
	keep(t, alone, "ann", tokens("a", time.Hour, 100, 10, true), reading("l", time.Hour, 5, 90*time.Hour))
	keep(t, r, "bob", tokens("b", time.Hour, 150, 15, true), tokens("c", time.Hour, 1, 1, true), usage.Report{ID: "c", Time: monday, Fact: usage.Active{}})
	for name, store := range map[string]usage.ReportStore{"a store": full, "a store that forgets the filter": brokenStore{full}} {
		r := usage.NewReports(store)
		for _, may := range []usage.Filter{{Owner: "ann"}, {Owner: "ann", Projects: map[string]time.Time{"p": {}}}} {
			for _, person := range []string{"", "ann", "bob"} {
				q := usage.Question{May: may, Person: person}
				if got, want := text(ask(t, r, q)), text(ask(t, alone, q)); got != want {
					t.Errorf("%s, %+v:\n got %s\nwant %s", name, q, got, want)
				}
			}
		}
		if got := ask(t, r, usage.Question{}); len(got.People) != 0 || got.Tokens != nil {
			t.Errorf("%s without rights: %s", name, text(got))
		}
		if got := ask(t, r, usage.Question{May: all, Person: "bob"}); len(got.People) != 1 || got.Tokens[0].Counts[usage.Total] != 150 || got.People[0].SetAside != 1 {
			t.Errorf("%s about bob: %s", name, text(got))
		}
		if got := ask(t, r, usage.Question{May: all, In: usage.Period{From: monday.AddDate(0, 0, 1), To: week.To}}); len(got.People) != 0 {
			t.Errorf("%s on other days: %s", name, text(got))
		}
	}
	// A sum is there only for somebody who may see all.
	if got := ask(t, r, usage.Question{May: usage.Filter{Owner: "ann"}}); got.Tokens != nil {
		t.Errorf("a sum for one person: %s", text(got))
	}
}

func TestAPeriodEndsBeforeItsLastMidnight(t *testing.T) {
	r := usage.NewReports(&memory.Store{})
	keep(t, r, "ann", usage.Report{ID: "a", Time: monday.AddDate(0, 0, 1), Fact: usage.Active{}})
	for from, want := range []int{0, 1, 0} {
		in := usage.Period{From: monday.AddDate(0, 0, from), To: monday.AddDate(0, 0, from+1)}
		if got := ask(t, r, usage.Question{May: all, In: in}); len(got.People) != want {
			t.Errorf("day %d: %s", from, text(got))
		}
	}
}

func TestAPeriodIsWholeDays(t *testing.T) {
	for _, in := range []usage.Period{{}, {From: monday, To: monday}, {From: monday, To: monday.AddDate(0, 0, -1)}, {From: monday.Add(1), To: week.To}, {From: monday, To: week.To.Add(time.Hour)}} {
		if _, err := usagetest.AskPeople(ctx, usage.NewReports(&memory.Store{}), usage.Question{May: all, In: in}); !errors.Is(err, usage.ErrPeriod) {
			t.Errorf("reports in %v: %v", in, err)
		}
		if _, err := usagetest.AskWork(ctx, newCloud().Projects, "", usage.Question{May: all, In: in}); !errors.Is(err, usage.ErrPeriod) {
			t.Errorf("projects in %v: %v", in, err)
		}
	}
}

// fullStore cannot write, or cannot read, once it is full.
type fullStore struct {
	*memory.Store
	full bool
}

var errFull = errors.New("full")

func (*fullStore) WriteReports(context.Context, func(usage.ReportTx) error) error { return errFull }
func (s *fullStore) WriteProjects(ctx context.Context, do func(usage.ProjectTx) error) error {
	if s.full {
		return errFull
	}
	return s.Store.WriteProjects(ctx, do)
}
func (*fullStore) EachReport(context.Context, usage.Question, func(usage.Kept) error) error {
	return errFull
}
func (*fullStore) EachEntry(context.Context, string, usage.Question, func(usage.Entry) error) error {
	return errFull
}

func (*fullStore) NextPerson(context.Context, usage.Question, string) (string, bool, error) {
	return "", false, errFull
}
func (*fullStore) NextWork(context.Context, string, usage.Question, usage.Place) (usage.Place, bool, error) {
	return usage.Place{}, false, errFull
}

func TestTheTroubleOfAStoreIsAnError(t *testing.T) {
	store := &fullStore{Store: &memory.Store{}}
	start := func() (*usage.Projects, error) {
		return usagetest.Start(ctx, store, func() (time.Time, error) { return monday, nil }, usage.ClockReading{Boot: "1", Wall: monday}, "c")
	}
	p, err := start()
	if err != nil {
		t.Fatal(err)
	}
	store.full = true
	none, errStart := start()
	if none != nil {
		t.Error("there are rules without a start")
	}
	r := usage.NewReports(store)
	_, errKeep := r.Keep(ctx, "ann", []usage.Report{tokens("a", 0, 1, 1, true)})
	_, errAsk := usagetest.AskPeople(ctx, r, usage.Question{May: all, In: week})
	verdicts, errAccept := p.Accept(ctx, usage.Source{Person: "ann", Installation: "mac"}, make([]usage.Record, 1))
	_, errProject := usagetest.AskWork(ctx, p, "", usage.Question{May: all, In: week})
	for _, err := range []error{errStart, errKeep, errAsk, errAccept, errProject} {
		if !errors.Is(err, errFull) {
			t.Errorf("the error is %v", err)
		}
	}
	if verdicts != nil {
		t.Errorf("verdicts without a write: %v", verdicts)
	}
}

// The sums of one answer have a limit too. The same reading again and again needs no room.
func TestAnAnswerKeepsOnlySoMuch(t *testing.T) {
	store := &memory.Store{}
	r := usage.NewReports(store)
	put := func(person string, n int, fact func(i int) usage.Fact) {
		if err := store.WriteReports(ctx, func(tx usage.ReportTx) error {
			for i := range n {
				if err := tx.PutReport(usage.Kept{Person: person, ID: fmt.Sprint(i), Fact: fact(i), Seen: []time.Time{monday}}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	name := strings.Repeat("x", 100_000)
	put("ann", 1000, func(i int) usage.Fact {
		return usage.Limit{Service: "claude", Account: usage.Company, Name: name + "same"}
	})
	one, found, err := r.Next(ctx, usage.Question{May: all, In: week}, "")
	if err != nil || !found || len(one.Limits) != 1 {
		t.Errorf("one limit a thousand times: %d, %v", len(one.Limits), err)
	}
	if total, err := r.Total(ctx, usage.Question{May: all, In: week}); err != nil || total != nil {
		t.Errorf("no tokens: %v, %v", total, err)
	}
	put("bob", 1000, func(i int) usage.Fact {
		return usage.Limit{Service: "claude", Account: usage.Company, Name: name + fmt.Sprint(i)}
	})
	put("eve", 20_000, func(i int) usage.Fact {
		return usage.Tokens{Service: fmt.Sprint("service ", i), Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 1}}}
	})
	for _, before := range []string{"ann", "bob"} {
		if one, found, err := r.Next(ctx, usage.Question{May: all, In: week}, before); !errors.Is(err, usage.ErrTooMuch) || found || one.Person != "" {
			t.Errorf("after %s: %s, %v", before, one.Person, err)
		}
	}
	if total, err := r.Total(ctx, usage.Question{May: all, In: week}); !errors.Is(err, usage.ErrTooMuch) || total != nil {
		t.Errorf("a total of %d services, %v", len(total), err)
	}
}

// madeUp has these reports for each of so many people, in this order.
type madeUp struct {
	usage.ReportStore
	people int
	facts  func(take func(usage.Fact) error) error
	read   int // so many were taken
}

func (m *madeUp) NextPerson(_ context.Context, _ usage.Question, after string) (string, bool, error) {
	n, _ := strconv.Atoi(after)
	return fmt.Sprintf("%04d", n+1), n < m.people, nil
}

func (m *madeUp) EachReport(_ context.Context, q usage.Question, take func(usage.Kept) error) error {
	return m.facts(func(f usage.Fact) error {
		m.read++
		return take(usage.Kept{Person: q.Person, Fact: f, Seen: []time.Time{monday}})
	})
}

// asReading is a weekly limit with this name.
func asReading(name string, reset time.Time, used float64) usage.Limit {
	return usage.Limit{Service: "claude", Account: usage.Company, Name: name, Window: 7 * 24 * time.Hour, Used: &used, ResetsAt: reset, Applies: true}
}

// The largest page has 500 people. Of each, half a year of readings is left whose resets are
// never quite the same: 24 readings of 2,400. What was joined into them is gone.
func TestThePageKeepsOnlyWhatIsInIt(t *testing.T) {
	store := &madeUp{people: 500, facts: func(take func(usage.Fact) error) error {
		for i := range 2400 {
			if err := take(asReading("seven_day", monday.AddDate(0, 0, 7*(i%24+1)).Add(time.Duration(i)*time.Millisecond), 5)); err != nil {
				return err
			}
		}
		return nil
	}}
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	r, before, last := usage.NewReports(store), heap(), ""
	var page []usage.PersonUse
	for {
		one, found, err := r.Next(ctx, usage.Question{May: all, In: week}, last)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			break
		}
		if last = one.Person; len(one.Limits) != 24 {
			t.Fatalf("%d limits", len(one.Limits))
		}
		page = append(page, one)
	}
	grew := heap() - before
	if runtime.KeepAlive(page); len(page) != 500 || grew > 8<<20 { // The page has 1.2 MB of readings, and 115 MB were read.
		t.Errorf("%d people need %d KB", len(page), grew>>10)
	}
}

// The order in which a store gives the reports changes neither the answer nor whether there
// is one.
func TestTheOrderOfTheReportsChangesNothing(t *testing.T) {
	answer := func(facts []usage.Fact) string {
		store := &madeUp{people: 1, facts: func(take func(usage.Fact) error) error {
			for _, f := range facts {
				if err := take(f); err != nil {
					return err
				}
			}
			return nil
		}}
		one, _, err := usage.NewReports(store).Next(ctx, usage.Question{May: all, In: week}, "")
		var out strings.Builder
		for _, l := range one.Limits {
			fmt.Fprint(&out, len(l.Name), " ", l.ResetsAt.UnixMilli(), " ", *l.Used, "; ")
		}
		return fmt.Sprint(out.String(), len(one.Tokens), " ", err)
	}
	// 40,000 resets, and three quarters of them once more: there is room for each of them once.
	name := strings.Repeat("x", 50)
	var once, twice, mixed []usage.Fact
	for i := range 40_000 {
		reset := monday.Add(90*time.Hour + time.Duration(i)*time.Millisecond)
		once = append(once, asReading(name, reset, 1))
		mixed = append(mixed, once[i])
		if i < 30_000 {
			twice = append(twice, asReading(name, reset, 2))
			mixed = append(mixed, twice[i])
		}
	}
	for how, facts := range map[string][]usage.Fact{"the others first": slices.Concat(once, twice), "the others last": slices.Concat(twice, once), "each beside its other": mixed} {
		if got, want := answer(facts), fmt.Sprintf("50 %d 2; 0 <nil>", monday.Add(90*time.Hour+39_999*time.Millisecond).UnixMilli()); got != want {
			t.Errorf("%s: %.200s, want %s", how, got, want)
		}
	}
	// Around the limit of 16 MiB, with 100 KB for each reset and large steps between them.
	dice, long := rand.New(rand.NewPCG(3, 4)), strings.Repeat("y", 100_000)
	seen := map[bool]int{}
	for round := range 200 {
		resets := 150 + dice.IntN(35)
		var facts []usage.Fact
		for i := range resets {
			for n := range 1 + dice.IntN(4) {
				facts = append(facts, asReading(long, monday.Add(time.Duration(90+i)*time.Hour), float64(n)))
			}
		}
		for range dice.IntN(3) {
			facts = append(facts, usage.Tokens{Service: "claude", Account: usage.Company})
		}
		want := answer(facts)
		tooMuch := strings.Contains(want, usage.ErrTooMuch.Error())
		if seen[tooMuch]++; tooMuch != (resets*(200+len("claude")+len(long)) > 16<<20) {
			t.Fatalf("%d resets: too much is %v", resets, tooMuch)
		}
		for range 4 {
			dice.Shuffle(len(facts), func(i, j int) { facts[i], facts[j] = facts[j], facts[i] })
			if got := answer(facts); got != want {
				t.Fatalf("round %d with %d resets: %.200s, want %.200s", round, resets, got, want)
			}
		}
	}
	if seen[true] < 20 || seen[false] < 20 {
		t.Errorf("the rounds are all alike: %v", seen)
	}
}

// What cannot become an answer any more is not read to its end.
func TestTooMuchEndsTheReading(t *testing.T) {
	long := strings.Repeat("y", 1<<20)
	store := &madeUp{people: 1, facts: func(take func(usage.Fact) error) error {
		for i := range 100_000 {
			if err := take(asReading(long, monday.Add(time.Duration(i)*time.Hour), 1)); err != nil {
				return err
			}
		}
		return nil
	}}
	if _, _, err := usage.NewReports(store).Next(ctx, usage.Question{May: all, In: week}, ""); !errors.Is(err, usage.ErrTooMuch) || store.read > 40 {
		t.Errorf("%d were read, %v", store.read, err)
	}
}

// What is kept passes the same check as what came.
func TestAReportIsCheckedAsItIsKept(t *testing.T) {
	early := reading("l", hour, 5, 90*hour)
	early.Time = time.Unix(0, int64(time.Millisecond)/2)
	never := reading("l", hour+time.Millisecond/2, 5, hour+time.Millisecond/2)
	past := reading("l", hour+700*time.Microsecond, 5, hour+500*time.Microsecond)
	for _, r := range []usage.Report{early, never, past} {
		if refused, err := usage.NewReports(&memory.Store{}).Keep(ctx, "ann", []usage.Report{r}); refused != 1 || err != nil {
			t.Errorf("%v: %d refused, %v", r, refused, err)
		}
	}
	r := usage.NewReports(&memory.Store{})
	keep(t, r, "ann", reading("l", hour, 5, hour+time.Millisecond/2))
	if got := ask(t, r, usage.Question{May: all}).People[0].Limits; len(got) != 1 || !got[0].ResetsAt.Equal(monday.Add(hour+time.Millisecond)) {
		t.Errorf("a limit that begins anew within the millisecond: %+v", got)
	}
}

// One limit that was read before and after midnight stays one, also when its reset lies
// within a millisecond of the second reading.
func TestTwoReadingsOfOneLimitAgreeOnItsReset(t *testing.T) {
	reset := 24*hour + 500*time.Microsecond
	before, after := reading("l", 23*hour, 5, reset), reading("l", 24*hour+100*time.Microsecond, 5, reset)
	for _, both := range [][]usage.Report{{before, after}, {after, before}} {
		r := usage.NewReports(&memory.Store{})
		keep(t, r, "ann", both[0])
		keep(t, r, "ann", both[1])
		got := ask(t, r, usage.Question{May: all}).People[0]
		if len(got.Limits) != 1 || got.SetAside != 0 || got.Days != 2 || !got.Limits[0].ResetsAt.Equal(monday.Add(24*hour+time.Millisecond)) {
			t.Errorf("%+v", got)
		}
	}
}

func TestAResetAtTheEndOfTheCalendarIsKept(t *testing.T) {
	last := time.Date(9999, 12, 31, 23, 59, 59, 999_500_000, time.UTC)
	l := reading("l", hour, 5, 0)
	fact := l.Fact.(usage.Limit)
	fact.ResetsAt = last
	l.Fact = fact
	r := usage.NewReports(&memory.Store{})
	keep(t, r, "ann", l)
	if got := ask(t, r, usage.Question{May: all}).People[0].Limits; len(got) != 1 || !got[0].ResetsAt.Equal(last.Truncate(time.Millisecond)) {
		t.Errorf("%+v", got)
	}
}
