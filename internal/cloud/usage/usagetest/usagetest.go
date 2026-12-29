// Package usagetest says what every store of the Cloud's usage has to do, as tests that
// an adapter runs against itself.
package usagetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/internal/runname"
)

// Monday is the day that the tests are about. All times are whole milliseconds, as the
// rules give them to a store.
var Monday = time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

func days(from, to int) usage.Period {
	return usage.Period{From: Monday.AddDate(0, 0, from), To: Monday.AddDate(0, 0, to)}
}

var errStop = errors.New("stop")

// Fresh gives an empty store, and a way to close it and open again what it kept. The store
// before is not used after that. A store in memory gives a copy. That shows that nothing
// depends on what a value outside the store remembers, and not that anything was written
// to a disk or can be read from one.
type Fresh[S any] func(t *testing.T) (store S, reopen func() S)

func (f Fresh[S]) one(t *testing.T) S { s, _ := f(t); return s }

// Reports checks a usage.ReportStore.
func Reports(t *testing.T, fresh Fresh[usage.ReportStore]) {
	ctx := context.Background()
	half, none := 42.5, 0.0
	samples := []usage.Kept{
		{Person: "ann", ID: "active", Fact: usage.Active{}, Seen: []time.Time{Monday}},
		{Person: "ann", ID: "limit", Seen: []time.Time{Monday.Add(5 * time.Hour), Monday.Add(30 * time.Hour)}, Fact: usage.Limit{
			Service: "claude", Account: usage.Company, Name: "seven_day", Window: 7 * 24 * time.Hour, Used: &half, ResetsAt: Monday.Add(72*time.Hour + time.Millisecond), Applies: true,
		}},
		{Person: "ann", ID: "bare limit", Seen: []time.Time{Monday}, Fact: usage.Limit{Service: "claude", Account: usage.Company}},
		{Person: "ann", ID: "unused limit", Seen: []time.Time{Monday}, Fact: usage.Limit{Service: "claude", Account: usage.Company, Used: &none}},
		{Person: "ann", ID: "tokens", Seen: []time.Time{Monday.Add(9*time.Hour + 123*time.Millisecond)}, SetAside: true, Fact: usage.Tokens{
			Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 1 << 50, usage.Input: 0}, Tops: usage.Counts{usage.Total: 1 << 50, usage.Input: 3}, Complete: true},
		}},
		{Person: "ann", ID: "long", Seen: []time.Time{Monday}, Fact: usage.Limit{Service: "claude", Account: usage.Company, Name: strings.Repeat("x", 100_000) + "1", Applies: true}},
		{Person: "bob", ID: "active", Fact: usage.Active{}, Seen: []time.Time{Monday.AddDate(0, 0, 1)}},
	}
	put := func(t *testing.T, s usage.ReportStore, all ...usage.Kept) {
		t.Helper()
		if err := s.WriteReports(ctx, func(tx usage.ReportTx) error {
			for _, k := range all {
				if err := tx.PutReport(k); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(t *testing.T, s usage.ReportStore, person, id string) (out usage.Kept, found bool) {
		t.Helper()
		if err := s.WriteReports(ctx, func(tx usage.ReportTx) (err error) {
			out, found, err = tx.Report(person, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out, found
	}

	t.Run("what is written comes back whole", func(t *testing.T) {
		s, reopen := fresh(t)
		put(t, s, samples...)
		for _, when := range []string{"at once", "after reopening"} {
			for _, want := range samples {
				if got, found := get(t, s, want.Person, want.ID); !found || show(got) != show(want) {
					t.Errorf("%s of %s %s: %v\n%s\n%s", want.ID, want.Person, when, found, show(got), show(want))
				}
			}
			s = reopen()
		}
		if got, found := get(t, s, "bob", "tokens"); found {
			t.Errorf("a report of ann is found under bob: %s", show(got))
		}
	})
	t.Run("a second write replaces the first", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples[4])
		next := samples[4]
		next.Fact = usage.Tokens{Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Output: 7}, Tops: usage.Counts{usage.Output: 7}}}
		next.SetAside = false
		next.Seen = []time.Time{Monday.Add(10 * time.Hour), Monday.AddDate(0, 0, 2)} // later on that day, and on another one
		put(t, s, next)
		if got, _ := get(t, s, "ann", "tokens"); show(got) != show(next) {
			t.Errorf("%s\n%s", show(got), show(next))
		}
	})
	t.Run("the room of each person is known", func(t *testing.T) {
		s, reopen := fresh(t)
		used := func(person string) (n int64) {
			t.Helper()
			if err := s.WriteReports(ctx, func(tx usage.ReportTx) (err error) { n, err = tx.Used(person); return err }); err != nil {
				t.Fatal(err)
			}
			return n
		}
		rooms := func(may usage.Filter) string {
			t.Helper()
			var all []string
			if err := s.EachRoom(ctx, may, func(person string, n int64) { all = append(all, fmt.Sprint(person, " ", n)) }); err != nil {
				t.Fatal(err)
			}
			return strings.Join(sorted(all), ", ")
		}
		if n, all := used("ann"), rooms(usage.Filter{All: true}); n != 0 || all != "" {
			t.Errorf("an empty store: %d, %q", n, all)
		}
		put(t, s, samples...)
		put(t, s, samples...) // The same again takes no more.
		shorter := samples[5]
		shorter.Fact = usage.Limit{Service: "claude", Account: usage.Company, Name: "short"}
		put(t, s, shorter)
		var ann int64
		for _, k := range samples[:5] {
			ann += k.Size()
		}
		ann += shorter.Size()
		if err := s.WriteReports(ctx, func(tx usage.ReportTx) error {
			if err := tx.PutReport(usage.Kept{Person: "ann", ID: "new", Fact: usage.Active{}, Seen: []time.Time{Monday}}); err != nil {
				return err
			}
			if n, err := tx.Used("ann"); n <= ann || err != nil {
				t.Errorf("a change does not see its own writes: %d, %v", n, err)
			}
			return errStop
		}); !errors.Is(err, errStop) {
			t.Fatal(err)
		}
		bob := samples[6].Size()
		for _, when := range []string{"at once", "after reopening"} {
			if got := [3]int64{used("ann"), used("bob"), used("eve")}; got != [3]int64{ann, bob, 0} {
				t.Errorf("%s: %v, want %d and %d", when, got, ann, bob)
			}
			for want, may := range map[string]usage.Filter{
				fmt.Sprintf("ann %d, bob %d", ann, bob): {All: true},
				fmt.Sprintf("bob %d", bob):              {Owner: "bob"},
				"":                                      {Projects: map[string]time.Time{"p": {}}},
			} {
				if got := rooms(may); got != want {
					t.Errorf("%s: %q, want %q", when, got, want)
				}
			}
			s = reopen()
		}
	})
	t.Run("a change is whole or nothing, and sees itself", func(t *testing.T) {
		s := fresh.one(t)
		err := s.WriteReports(ctx, func(tx usage.ReportTx) error {
			if err := tx.PutReport(samples[0]); err != nil {
				return err
			}
			if _, found, err := tx.Report("ann", "active"); !found || err != nil {
				t.Errorf("its own write: %v, %v", found, err)
			}
			return errStop
		})
		if !errors.Is(err, errStop) {
			t.Errorf("the error is %v", err)
		}
		if _, found := get(t, s, "ann", "active"); found {
			t.Error("a change that failed is kept")
		}
	})
	t.Run("what somebody does with a report changes no store", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples...)
		wants := map[string]string{} // as texts, because a store can hold what the samples point to
		for _, k := range samples {
			wants[k.Person+" "+k.ID] = show(k)
		}
		spoil := func(k usage.Kept) error {
			k.Seen[0] = time.Time{}
			switch f := k.Fact.(type) {
			case usage.Limit:
				if f.Used != nil {
					*f.Used = 1
				}
			case usage.Tokens:
				f.Counts[usage.Total], f.Tops[usage.Total] = 1, 1
			}
			return nil
		}
		_ = s.WriteReports(ctx, func(tx usage.ReportTx) error {
			for _, k := range samples {
				read, _, err := tx.Report(k.Person, k.ID)
				if err != nil {
					t.Error(err)
				}
				_ = spoil(read)
			}
			return errStop
		})
		if err := s.EachReport(ctx, usage.Question{May: usage.Filter{All: true}, In: days(0, 9)}, spoil); err != nil {
			t.Error(err)
		}
		for _, k := range samples {
			if got, _ := get(t, s, k.Person, k.ID); show(got) != wants[k.Person+" "+k.ID] {
				t.Errorf("%.300s\n%.300s", show(got), wants[k.Person+" "+k.ID])
			}
		}
	})
	t.Run("an ended request changes nothing", func(t *testing.T) {
		s := fresh.one(t)
		ended, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.WriteReports(ended, func(tx usage.ReportTx) error { return tx.PutReport(samples[0]) }); err == nil {
			t.Error("no error")
		}
		ending, end := context.WithCancel(ctx)
		if err := s.WriteReports(ending, func(tx usage.ReportTx) error { end(); return tx.PutReport(samples[0]) }); err == nil {
			t.Error("no error when it ends during the change")
		}
		if _, found := get(t, s, "ann", "active"); found {
			t.Error("it is kept")
		}
	})
	t.Run("changes at the same time lose nothing", func(t *testing.T) {
		s := fresh.one(t)
		reports := usage.NewReports(s)
		together(20, func(i int) {
			_, err := reports.Keep(ctx, "ann", []usage.Report{{ID: "one", Time: Monday, Fact: usage.Tokens{
				Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 5, usage.Kinds()[1+i%4]: int64(i)}},
			}}})
			if err != nil {
				t.Error(err)
			}
		})
		got, _ := get(t, s, "ann", "one")
		if tops := got.Fact.(usage.Tokens).Tops; fmt.Sprint(tops) != fmt.Sprint(usage.Counts{usage.Total: 5, usage.Input: 16, usage.Output: 17, usage.CacheRead: 18, usage.CacheWrite: 19}) {
			t.Errorf("the highest numbers are %v", tops)
		}
	})
	t.Run("answers are those of a judge who keeps everything", func(t *testing.T) { answersAboutPeople(t, fresh) })
	t.Run("large numbers that make no sum are no error", func(t *testing.T) { largeNumbersOfPeople(t, fresh) })
	t.Run("an error of the caller ends the reading", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples...)
		for _, service := range []string{"claude", "codex"} {
			if _, err := usage.NewReports(s).Keep(ctx, "ann", []usage.Report{{ID: service, Time: Monday, Fact: usage.Tokens{Service: service, Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 1}}}}}); err != nil {
				t.Fatal(err)
			}
		}
		q := usage.Question{May: usage.Filter{All: true}, In: days(0, 9)}
		endsAtOnce(t, "reports", func(take func() error) error {
			return s.EachReport(ctx, q, func(usage.Kept) error { return take() })
		})
		endsAtOnce(t, "tokens", func(take func() error) error {
			return s.EachTokens(ctx, q, func(usage.Use) error { return take() })
		})
	})
	t.Run("a question gets its reports and no others", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples...)
		for _, may := range []usage.Filter{{}, {All: true}, {Owner: "ann"}, {Owner: "bob"}, {Projects: map[string]time.Time{"p": {}}}} {
			for _, in := range []usage.Period{days(0, 1), days(1, 2), days(0, 9), days(-3, 0), days(2, 3)} {
				for _, person := range []string{"", "ann", "bob", "' OR 1=1 --"} {
					q := usage.Question{May: may, In: in, Person: person}
					var got, want []string
					if err := s.EachReport(ctx, q, func(k usage.Kept) error { got = append(got, show(k)); return nil }); err != nil {
						t.Fatal(err)
					}
					for _, k := range samples {
						if q.LetsReport(k) {
							want = append(want, show(k))
						}
					}
					if slices.Sort(got); !slices.Equal(got, sorted(want)) {
						t.Errorf("%+v:\n%q\n%q", q, got, want)
					}
				}
			}
		}
	})
}

// Place is a usage.ProjectStore whose past a test can set. The intervals are written as
// they are.
type Place interface {
	usage.ProjectStore
	SetMembership(project, person string, generation int64, i usage.Interval)
	SetLink(project, repository string, generation int64, i usage.Interval)
	// Date is what the store writes as the date of a membership, a link or a term that
	// begins or ends when the Cloud's clock shows now: that time in whole milliseconds,
	// or one more than the latest date so far when the clock is not after that. The date
	// is the latest one then.
	Date(now time.Time) time.Time
}

// Start is usage.StartProjects for a test that knows the name of the next run.
func Start(ctx context.Context, s usage.ProjectStore, clock func() (time.Time, error), now usage.ClockReading, name string) (*usage.Projects, error) {
	return usage.StartNamed(ctx, s, clock, now, runname.Fixed(name))
}

// begin starts the rules. Each name is another boot, so it begins a run with that name, or
// goes on with it.
func begin(t *testing.T, s usage.ProjectStore, run string, clock func() (time.Time, error)) *usage.Projects {
	t.Helper()
	p, err := Start(context.Background(), s, clock, usage.ClockReading{Boot: run, Wall: Monday}, run)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func late() (time.Time, error) { return Monday.Add(23 * time.Hour), nil }

// Projects checks a usage.ProjectStore.
func Projects(t *testing.T, fresh Fresh[Place]) {
	ctx := context.Background()
	base := usage.Entry{
		Source: usage.Source{Person: "ann", Installation: "mac"},
		Series: usage.Series{Session: "s", Service: "claude", Model: "m", Day: Monday, Project: "p", Membership: 1, Repository: "r", Link: 1, Run: "1"},
		Sample: usage.Sample{Clock: "c", Server: Monday.Add(7*time.Hour + time.Millisecond), Took: 3 * time.Millisecond}, First: Monday.Add(9*time.Hour + time.Millisecond), Last: Monday.Add(10 * time.Hour), Account: usage.Company,
		Tally: usage.Tally{Counts: usage.Counts{usage.Total: 0, usage.Input: 9}, Tops: usage.Counts{usage.Total: 0, usage.Input: 12, usage.Output: 1}, Complete: true},
	}
	with := func(change func(*usage.Entry)) usage.Entry { e := base; change(&e); return e }
	// Each differs from the first in one part of what names a series.
	samples := []usage.Entry{
		base,
		with(func(e *usage.Entry) { e.Person = "bob" }),
		with(func(e *usage.Entry) { e.Installation = "pc" }),
		with(func(e *usage.Entry) { e.Session = "t"; e.SetAside = true }),
		with(func(e *usage.Entry) { e.Service = "codex" }),
		with(func(e *usage.Entry) { e.Model = "" }),
		with(func(e *usage.Entry) {
			e.Day, e.First, e.Last = Monday.AddDate(0, 0, 1), e.First.AddDate(0, 0, 1), e.Last.AddDate(0, 0, 1)
		}),
		with(func(e *usage.Entry) { e.Project = "q" }),
		with(func(e *usage.Entry) { e.Membership = 2 }),
		with(func(e *usage.Entry) { e.Repository = "other" }),
		with(func(e *usage.Entry) { e.Link = 2 }),
		with(func(e *usage.Entry) { e.Run = "2" }),
	}
	put := func(t *testing.T, s usage.ProjectStore, all ...usage.Entry) {
		t.Helper()
		if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
			for _, e := range all {
				if err := tx.PutEntry(e); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(t *testing.T, s usage.ProjectStore, like usage.Entry) (out usage.Entry, found bool) {
		t.Helper()
		if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) (err error) {
			out, found, err = tx.Entry(like.Source, like.Series)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out, found
	}

	t.Run("entries take room too", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples...)
		put(t, s, samples...)
		var want int64
		for _, e := range samples {
			if e.Person == "ann" {
				want += e.Size()
			}
		}
		if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
			if got, err := tx.Used("ann"); got != want || err != nil {
				t.Errorf("%d, %v, want %d", got, err, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("every part of a series tells it apart", func(t *testing.T) {
		for i, want := range samples {
			s := fresh.one(t)
			put(t, s, slices.Delete(slices.Clone(samples), i, i+1)...)
			if got, found := get(t, s, want); found {
				t.Errorf("%s is found as %s", show(want), show(got))
			}
			put(t, s, want)
			for _, each := range samples {
				if got, found := get(t, s, each); !found || show(got) != show(each) {
					t.Errorf("%v\n%s\n%s", found, show(got), show(each))
				}
			}
		}
	})
	t.Run("a change is whole or nothing, and sees itself", func(t *testing.T) {
		s := fresh.one(t)
		if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
			if err := tx.PutEntry(base); err != nil {
				return err
			}
			if _, found, err := tx.Entry(base.Source, base.Series); !found || err != nil {
				t.Errorf("its own write: %v, %v", found, err)
			}
			return errStop
		}); !errors.Is(err, errStop) {
			t.Errorf("the error is %v", err)
		}
		if _, found := get(t, s, base); found {
			t.Error("a change that failed is kept")
		}
	})
	t.Run("what somebody does with an entry changes no store", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, base)
		want := show(base)
		spoil := func(e usage.Entry) error { e.Counts[usage.Total], e.Tops[usage.Total] = 1, 1; return nil }
		_ = s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
			read, _, err := tx.Entry(base.Source, base.Series)
			if err != nil {
				t.Error(err)
			}
			_ = spoil(read)
			return errStop
		})
		if err := s.EachEntry(ctx, "", usage.Question{May: usage.Filter{All: true}, In: days(0, 9)}, spoil); err != nil {
			t.Error(err)
		}
		if got, _ := get(t, s, base); show(got) != want {
			t.Errorf("%s\n%s", show(got), want)
		}
	})
	t.Run("a series goes on after reopening as before", func(t *testing.T) {
		s, reopen := fresh(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		begin(t, s, "c", nil)
		record := func(input, output int64) []usage.Record {
			return []usage.Record{{
				Series: base.Series, Account: usage.Personal, Sample: base.Sample, First: time.Hour, Last: 2 * time.Hour,
				Tally: usage.Tally{Counts: usage.Counts{usage.Total: 100, usage.Input: input, usage.Output: output}, Complete: true},
			}}
		}
		// Two divisions of one total: the first wins, and the highest output is of the other.
		for _, r := range [][]usage.Record{record(80, 20), record(70, 30), record(80, 20)} {
			verdicts, err := begin(t, s, "c", late).Accept(ctx, base.Source, r)
			if err != nil || verdicts[0] != usage.Accepted {
				t.Fatal(verdicts, err)
			}
			s = reopen()
		}
		got, err := AskWork(ctx, begin(t, s, "c", nil), "p", usage.Question{May: usage.Filter{All: true}, In: days(0, 1)})
		want := "[{p [{ann [{claude personal map[input:80 output:20 total:100] false}] 0}] [{claude personal map[input:80 output:20 total:100] false}]}]"
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%v, %v, want %s", got, err, want)
		}
		if e, found := get(t, s, base); !found || e.Sample.Clock != "c" || !e.Sample.Server.Equal(base.Sample.Server) || e.Sample.Took != 3*time.Millisecond || e.Tops[usage.Output] != 30 {
			t.Errorf("%v %s", found, show(e))
		}
	})
	t.Run("a second write replaces every part of the first", func(t *testing.T) {
		s, reopen := fresh(t)
		put(t, s, base)
		for name, change := range map[string]func(*usage.Entry){
			"first":     func(e *usage.Entry) { e.First = e.First.Add(-time.Hour) },
			"last":      func(e *usage.Entry) { e.Last = e.Last.Add(time.Hour) },
			"counts":    func(e *usage.Entry) { e.Counts = usage.Counts{usage.Total: 7, usage.CacheRead: 1} },
			"no counts": func(e *usage.Entry) { e.Counts, e.Tops = usage.Counts{}, usage.Counts{} },
			"tops":      func(e *usage.Entry) { e.Tops = usage.Counts{usage.Total: 0, usage.CacheWrite: 5} },
			"complete":  func(e *usage.Entry) { e.Complete = false },
			"account":   func(e *usage.Entry) { e.Account = usage.Personal },
			"sample":    func(e *usage.Entry) { e.Sample = usage.Sample{Clock: "d", Server: Monday, Took: time.Second} },
			"set aside": func(e *usage.Entry) { e.SetAside = true },
			"nothing":   func(*usage.Entry) {},
		} {
			want := with(change)
			put(t, s, want)
			s = reopen()
			if got, _ := get(t, s, base); show(got) != show(want) {
				t.Errorf("%s:\n%s\n%s", name, show(got), show(want))
			}
		}
	})
	t.Run("an ended request changes nothing", func(t *testing.T) {
		s := fresh.one(t)
		ended, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.WriteProjects(ended, func(tx usage.ProjectTx) error { return tx.PutEntry(base) }); err == nil {
			t.Error("no error")
		}
		ending, end := context.WithCancel(ctx)
		if err := s.WriteProjects(ending, func(tx usage.ProjectTx) error { end(); return tx.PutEntry(base) }); err == nil {
			t.Error("no error when it ends during the change")
		}
		if _, found := get(t, s, base); found {
			t.Error("it is kept")
		}
	})
	t.Run("the past has each interval of its own", func(t *testing.T) {
		s := fresh.one(t)
		ended, open := usage.Interval{From: Monday, To: Monday.Add(time.Hour + time.Millisecond)}, usage.Interval{From: Monday.Add(2 * time.Hour)}
		s.SetMembership("p", "ann", 1, ended)
		s.SetMembership("p", "ann", 2, open)
		s.SetLink("p", "r", 1, open)
		s.SetLink("p", "r", 2, ended)
		if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
			for _, c := range []struct {
				look       func(project, other string, generation int64) (usage.Interval, bool, error)
				p, other   string
				generation int64
				want       usage.Interval
				found      bool
			}{
				{tx.Membership, "p", "ann", 1, ended, true},
				{tx.Membership, "p", "ann", 2, open, true},
				{tx.Membership, "p", "ann", 3, usage.Interval{}, false},
				{tx.Membership, "p", "r", 1, usage.Interval{}, false},
				{tx.Membership, "q", "ann", 1, usage.Interval{}, false},
				{tx.Link, "p", "r", 1, open, true},
				{tx.Link, "p", "r", 2, ended, true},
				{tx.Link, "p", "ann", 1, usage.Interval{}, false},
				{tx.Link, "q", "r", 1, usage.Interval{}, false},
			} {
				got, found, err := c.look(c.p, c.other, c.generation)
				if err != nil || found != c.found || !got.From.Equal(c.want.From) || !got.To.Equal(c.want.To) || got.To.IsZero() != c.want.To.IsZero() {
					t.Errorf("%s, %s, %d: %v, %v, %v", c.p, c.other, c.generation, got, found, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the dates of the Cloud never go backwards", func(t *testing.T) {
		s, reopen := fresh(t)
		at := func(hours int) time.Time { return Monday.Add(time.Duration(hours)*time.Hour + time.Millisecond) }
		type clock struct {
			latest, end       time.Time
			run               string
			known, neverKnown bool
		}
		look := func() (c clock) {
			t.Helper()
			if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) (err error) {
				if c.latest, err = tx.Latest(); err != nil {
					return err
				}
				run, err := tx.Run()
				if err != nil {
					return err
				}
				c.run = run.Name
				if c.end, c.known, err = tx.Clock("c"); err != nil {
					return err
				}
				_, c.neverKnown, err = tx.Clock("never")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return c
		}
		move := func(to time.Time, end error) {
			t.Helper()
			if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
				if err := tx.SetLatest(to); err != nil {
					return err
				}
				if got, err := tx.Latest(); err != nil || got.Before(to) {
					t.Errorf("a change does not see its own date: %v, %v", got, err)
				}
				return end
			}); !errors.Is(err, end) {
				t.Fatal(err)
			}
		}
		check := func(latest time.Time, run string, end time.Time) {
			t.Helper()
			for range 2 {
				if c := look(); !c.latest.Equal(latest) || c.run != run || !c.end.Equal(end) || c.end.IsZero() != end.IsZero() || !c.known || c.neverKnown {
					t.Errorf("%+v, want %v in %s, and c until %v", c, latest, run, end)
				}
				s = reopen()
			}
		}
		begin(t, s, "c", nil)
		move(at(9), nil)
		check(at(9), "c", time.Time{})
		move(at(12), errStop)
		check(at(9), "c", time.Time{})
		if got := s.Date(at(10).Add(time.Microsecond)); !got.Equal(at(10)) {
			t.Errorf("the date is %v", got)
		}
		check(at(10), "c", time.Time{})
		begin(t, s, "d", nil)
		check(at(10), "d", at(10))
		// The clock stands still, and then it was set back.
		for i, now := range []time.Time{at(10), at(8), at(10)} {
			want := at(10).Add(time.Duration(i+1) * time.Millisecond)
			if got := s.Date(now); !got.Equal(want) {
				t.Errorf("the date is %v, want %v", got, want)
			}
			check(want, "d", at(10))
		}
		behind := at(10).Add(3 * time.Millisecond)
		projects := begin(t, s, "d", func() (time.Time, error) { return at(8), nil })
		if _, err := projects.Sample(ctx); !errors.Is(err, usage.ErrClock) {
			t.Errorf("a sample: %v", err)
		}
		if _, err := projects.Accept(ctx, base.Source, nil); !errors.Is(err, usage.ErrClock) {
			t.Errorf("work: %v", err)
		}
		eleven := func() (time.Time, error) { return at(11), nil }
		projects = begin(t, s, "d", eleven)
		if got, err := projects.Sample(ctx); err != nil || got.Clock != "d" || !got.Server.Equal(at(11)) || got.Took != 0 {
			t.Errorf("a sample: %+v, %v", got, err)
		}
		check(behind, "d", at(10)) // A sample is not written.
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		record := usage.Record{Series: base.Series, Account: usage.Company, Sample: usage.Sample{Clock: "d", Server: at(9)}, First: time.Hour, Last: time.Hour}
		if verdicts, err := begin(t, s, "d", eleven).Accept(ctx, base.Source, []usage.Record{record}); err != nil || verdicts[0] != usage.Accepted {
			t.Errorf("work: %v, %v", verdicts, err)
		}
		check(at(11), "d", at(10))
		if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error { return tx.SetLatest(at(7)) }); err != nil {
			t.Error(err)
		}
		check(at(11), "d", at(10))
	})
	t.Run("a run of the clock is kept as it began", func(t *testing.T) {
		s, reopen := fresh(t)
		look := func() (now usage.ClockRun, ends string) {
			t.Helper()
			if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) (err error) {
				for _, name := range []string{"a", "b"} {
					end, found, err := tx.Clock(name)
					if err != nil {
						return err
					}
					ends += fmt.Sprint(name, " ", found, " ", end.UTC().Format("15:04:05.000"), " ")
				}
				now, err = tx.Run()
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return now, ends
		}
		check := func(want usage.ClockRun, ends string) {
			t.Helper()
			for range 2 {
				got, gotEnds := look()
				if got.Name != want.Name || got.Begun.Boot != want.Begun.Boot || !got.Begun.Wall.Equal(want.Begun.Wall) || got.Begun.Elapsed != want.Begun.Elapsed || gotEnds != ends {
					t.Errorf("%+v, %s\nwant %+v, %s", got, gotEnds, want, ends)
				}
				s = reopen()
			}
		}
		a := usage.ClockRun{Name: "a", Begun: usage.ClockReading{Boot: "1", Wall: Monday.Add(time.Hour + time.Millisecond), Elapsed: 90*time.Minute + time.Millisecond}}
		b := usage.ClockRun{Name: "b", Begun: usage.ClockReading{Boot: "2", Wall: Monday, Elapsed: 0}}
		none := "false 00:00:00.000 "
		check(usage.ClockRun{}, "a "+none+"b "+none)
		change := func(run usage.ClockRun, date time.Time, end error) {
			t.Helper()
			if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) error {
				if err := tx.BeginRun(run); err != nil {
					return err
				}
				if got, err := tx.Run(); err != nil || got.Name != run.Name {
					t.Errorf("a change does not see its own run: %+v, %v", got, err)
				}
				if err := tx.SetLatest(date); err != nil { // This date is of the new run.
					return err
				}
				return end
			}); !errors.Is(err, end) {
				t.Fatal(err)
			}
		}
		change(a, Monday.Add(9*time.Hour+time.Millisecond), nil)
		check(a, "a true 00:00:00.000 b "+none)
		change(b, Monday.Add(10*time.Hour), errStop)
		check(a, "a true 00:00:00.000 b "+none)
		change(b, Monday.Add(10*time.Hour), nil)
		check(b, "a true 09:00:00.001 b true 00:00:00.000 ")
	})
	t.Run("a restart does not move work behind a change of rights", func(t *testing.T) {
		for _, c := range []struct {
			name  string
			boot  string
			wrong time.Duration // how far the clock was set while the Cloud was stopped
			run   string
			work  usage.Verdict
		}{
			{"nothing happened", "1", 0, "a", usage.Accepted},
			{"the clock was set back", "1", -65 * time.Minute, "b", usage.Stale},
			{"the clock was set forward", "1", 5 * time.Minute, "b", usage.Stale},
			{"the computer was booted", "2", 0, "b", usage.Stale},
			{"half a minute forward", "1", 30 * time.Second, "a", usage.Accepted},
			{"half a minute back", "1", -30 * time.Second, "a", usage.Accepted},
			{"more than half a minute forward", "1", 30*time.Second + time.Millisecond, "b", usage.Stale},
			{"more than half a minute back", "1", -30*time.Second - time.Millisecond, "b", usage.Stale},
		} {
			s, reopen := fresh(t)
			s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
			s.SetLink("p", "r", 1, usage.Interval{From: Monday})
			at := func(minutes int) time.Time { return Monday.Add(10*time.Hour + time.Duration(minutes)*time.Minute) }
			now := at(0)
			start := func(boot, fresh string, elapsed time.Duration) *usage.Projects {
				t.Helper()
				p, err := Start(ctx, s, func() (time.Time, error) { return now, nil }, usage.ClockReading{Boot: boot, Wall: now, Elapsed: elapsed}, fresh)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			first := start("1", "a", time.Hour)
			sample, err := first.Sample(ctx)
			if err != nil {
				t.Fatal(err)
			}
			now = at(1)
			s.Date(now)

			// The Cloud is stopped. ann works at 12:10, and at 12:20 it starts again.
			s = reopen()
			now = at(140).Add(c.wrong)
			again := start(c.boot, "b", time.Hour+140*time.Minute)
			now = at(155).Add(c.wrong)
			term := s.Date(now)
			now = at(300)
			record := usage.Record{Series: base.Series, Account: usage.Company, Sample: sample, First: 130 * time.Minute, Last: 130 * time.Minute}
			if got, err := again.Accept(ctx, base.Source, []usage.Record{record}); err != nil || got[0] != c.work {
				t.Errorf("%s: the work is %v, %v", c.name, got, err)
			}
			if got, err := again.Sample(ctx); err != nil || got.Clock != c.run {
				t.Errorf("%s: the run is %s, %v", c.name, got.Clock, err)
			}
			may := usage.Filter{Projects: map[string]time.Time{"p": term}}
			if got, err := AskWork(ctx, again, "", usage.Question{May: may, In: days(0, 1)}); err != nil || len(got) != 0 {
				t.Errorf("%s: work from before the term is shown: %v, %v", c.name, got, err)
			}
		}
	})
	t.Run("runs without a date change nothing", func(t *testing.T) {
		s, reopen := fresh(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		at := func(minutes int) time.Time { return Monday.Add(9*time.Hour + time.Duration(minutes)*time.Minute) }
		start := func(run string, minutes int) *usage.Projects {
			return begin(t, s, run, func() (time.Time, error) { return at(minutes), nil })
		}
		sample := func(p *usage.Projects) usage.Sample {
			t.Helper()
			got, err := p.Sample(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		first := sample(start("a", 0))
		s.Date(at(60)) // The end of the first run, and the latest date of all others.
		empty := []usage.Sample{sample(start("b", 60)), sample(start("c", 61))}
		last := start("d", 90)
		check := func(when string) {
			t.Helper()
			for name, c := range map[string]struct {
				sample  usage.Sample
				minutes int
				want    usage.Verdict
			}{
				"before the end of the first": {first, 50, usage.Accepted},
				"behind it":                   {first, 61, usage.Stale},
				"at once in the second":       {empty[0], 0, usage.Stale},
				"later in the second":         {empty[0], 20, usage.Stale},
				"in the third":                {empty[1], 0, usage.Stale},
			} {
				since := time.Duration(c.minutes) * time.Minute
				record := usage.Record{Series: base.Series, Account: usage.Company, Sample: c.sample, First: since, Last: since}
				record.Session = name
				if got, err := last.Accept(ctx, base.Source, []usage.Record{record}); err != nil || got[0] != c.want {
					t.Errorf("%s, work %s: %v, %v", when, name, got, err)
				}
			}
		}
		check("in the fourth")
		s.Date(at(120)) // A later date does not move the end of the first run.
		s = reopen()
		last = start("e", 150)
		check("in the fifth")
	})
	// A store may have forgotten a run without a date. Nothing of it counts again.
	t.Run("no run gets the name of another", func(t *testing.T) {
		s, reopen := fresh(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		at := func(minutes int) time.Time { return Monday.Add(9*time.Hour + time.Duration(minutes)*time.Minute) }
		start := func(boot string, minutes int) (*usage.Projects, usage.Sample) {
			t.Helper()
			p, err := usage.StartProjects(ctx, s, func() (time.Time, error) { return at(minutes), nil },
				usage.ClockReading{Boot: boot, Wall: at(minutes), Elapsed: time.Duration(minutes) * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Sample(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return p, got
		}
		_, a := start("a", 0)
		s.Date(at(60))
		old, b := start("b", 60)
		_, c := start("c", 61)
		now, again := start("b", 90)
		names := map[string]bool{"": true, a.Clock: true, b.Clock: true, c.Clock: true, again.Clock: true}
		if len(names) != 5 {
			t.Errorf("four runs have the names %v", names)
		}
		if _, err := old.Sample(ctx); !errors.Is(err, usage.ErrClock) {
			t.Errorf("the rules of the second run give a sample: %v", err)
		}
		record := usage.Record{Series: base.Series, Account: usage.Company, Sample: b, First: 20 * time.Minute, Last: 20 * time.Minute}
		if got, err := now.Accept(ctx, base.Source, []usage.Record{record}); err != nil || got[0] != usage.Stale {
			t.Errorf("work by a sample of the second run: %v, %v", got, err)
		}
		s = reopen()
		if _, got := start("b", 100); got.Clock != again.Clock {
			t.Errorf("a run that goes on is %q and then %q", again.Clock, got.Clock)
		}
	})
	t.Run("a fast start and a slow one are not one run", func(t *testing.T) {
		s, reopen := fresh(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		var now time.Time
		// Of the true time, and how far the clock is from it.
		start := func(elapsed, wrong time.Duration, fresh string) *usage.Projects {
			t.Helper()
			now = Monday.Add(10*time.Hour + elapsed + wrong)
			p, err := Start(ctx, s, func() (time.Time, error) { return now, nil }, usage.ClockReading{Boot: "1", Wall: now, Elapsed: elapsed}, fresh)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		start(0, 0, "a")
		s = reopen()
		sample, err := start(10*time.Minute, 50*time.Second, "b").Sample(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// ann works offline at 10:20, and bob becomes admin 70 seconds later.
		s = reopen()
		p := start(21*time.Minute+10*time.Second, -50*time.Second, "c")
		term := s.Date(now)
		now = now.Add(100 * time.Second)
		record := usage.Record{Series: base.Series, Account: usage.Company, Sample: sample, First: 10 * time.Minute, Last: 10 * time.Minute}
		if got, err := p.Accept(ctx, base.Source, []usage.Record{record}); err != nil || got[0] != usage.Stale {
			t.Errorf("the work is %v, %v", got, err)
		}
		if got, err := AskWork(ctx, p, "", usage.Question{May: usage.Filter{Projects: map[string]time.Time{"p": term}}, In: days(0, 1)}); err != nil || len(got) != 0 {
			t.Errorf("work from before the term is shown: %v, %v", got, err)
		}
	})
	t.Run("rules from before another run do nothing", func(t *testing.T) {
		s := fresh.one(t)
		before := begin(t, s, "c", late)
		if _, err := before.Sample(ctx); err != nil {
			t.Fatal(err)
		}
		begin(t, s, "d", late)
		if _, err := before.Sample(ctx); !errors.Is(err, usage.ErrClock) {
			t.Errorf("a sample: %v", err)
		}
		if _, err := before.Accept(ctx, base.Source, nil); !errors.Is(err, usage.ErrClock) {
			t.Errorf("work: %v", err)
		}
	})
	t.Run("a request without effect moves no date", func(t *testing.T) {
		s, reopen := fresh(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		now := Monday.Add(9 * time.Hour)
		run := "c"
		projects := func() *usage.Projects {
			return begin(t, s, run, func() (time.Time, error) { return now, nil })
		}
		kept := usage.Record{Series: base.Series, Account: usage.Company, Sample: usage.Sample{Clock: "c", Server: Monday}, First: time.Hour, Last: 2 * time.Hour}
		refused := kept
		refused.Session, refused.Link = "t", 9
		unreadable := kept
		unreadable.Session = ""
		if got, err := projects().Accept(ctx, base.Source, []usage.Record{kept}); err != nil || got[0] != usage.Accepted {
			t.Fatal(got, err)
		}
		// The clock is ten years ahead for a while.
		now = now.AddDate(10, 0, 0)
		run = "ahead"
		for name, records := range map[string][]usage.Record{"nothing": nil, "refused": {refused}, "unreadable": {unreadable}, "a repeat": {kept}, "all": {kept, refused, unreadable}} {
			if _, err := projects().Accept(ctx, base.Source, records); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			s = reopen()
			var latest time.Time
			if err := s.WriteProjects(ctx, func(tx usage.ProjectTx) (err error) { latest, err = tx.Latest(); return err }); err != nil || !latest.Equal(Monday.Add(9*time.Hour)) {
				t.Errorf("%s: the latest date is %v, %v", name, latest, err)
			}
		}
		now = Monday.Add(10 * time.Hour)
		run = "right"
		if got, err := projects().Sample(ctx); err != nil || got.Clock != "right" {
			t.Errorf("a sample after the clock is right again: %+v, %v", got, err)
		}
		// A larger snapshot of the same series is a change.
		more := kept
		more.Last = 150 * time.Minute
		if got, err := projects().Accept(ctx, base.Source, []usage.Record{more}); err != nil || got[0] != usage.Accepted {
			t.Errorf("more work: %v, %v", got, err)
		}
		if got := s.Date(Monday); !got.Equal(now.Add(time.Millisecond)) {
			t.Errorf("a change of rights after it has the date %v", got)
		}
	})
	t.Run("changes at the same time lose nothing", func(t *testing.T) {
		s := fresh.one(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		projects := begin(t, s, "c", late)
		together(20, func(i int) {
			verdicts, err := projects.Accept(ctx, base.Source, []usage.Record{{
				Series: base.Series, Account: base.Account, Tally: usage.Tally{Counts: usage.Counts{usage.Total: int64(i)}},
				Sample: usage.Sample{Clock: "c", Server: Monday}, Last: time.Duration(i) * time.Millisecond,
			}})
			if err != nil || verdicts[0] != usage.Accepted {
				t.Error(verdicts, err)
			}
		})
		if got, _ := get(t, s, base); got.Counts[usage.Total] != 19 || got.Last.Before(Monday.Add(19*time.Millisecond)) || got.Last.After(Monday.Add(22*time.Millisecond)) {
			t.Errorf("the entry is %s", show(got))
		}
	})
	t.Run("answers are those of a judge who keeps everything", func(t *testing.T) { answersAboutWork(t, fresh) })
	t.Run("large numbers that make no sum are no error", func(t *testing.T) { largeNumbersOfWork(t, fresh) })
	t.Run("an error of the caller ends the reading", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples...)
		q := usage.Question{May: usage.Filter{All: true}, In: days(0, 9)}
		endsAtOnce(t, "entries", func(take func() error) error {
			return s.EachEntry(ctx, "", q, func(usage.Entry) error { return take() })
		})
		endsAtOnce(t, "work", func(take func() error) error {
			return s.EachWork(ctx, "p", q, func(usage.Use, time.Time) error { return take() })
		})
	})
	t.Run("a question gets its entries and no others", func(t *testing.T) {
		s := fresh.one(t)
		put(t, s, samples...)
		admin := func(since time.Time) usage.Filter {
			return usage.Filter{Owner: "bob", Projects: map[string]time.Time{"p": since}}
		}
		for _, may := range []usage.Filter{{}, {All: true}, {Owner: "ann"}, admin(time.Time{}), admin(base.First.Add(-time.Millisecond)), admin(base.First), admin(base.First.Add(time.Millisecond)), {Projects: map[string]time.Time{"q": Monday}}} {
			for _, in := range []usage.Period{days(0, 1), days(1, 2), days(0, 9), days(-3, 0)} {
				for _, person := range []string{"", "ann", "bob", "' OR 1=1 --"} {
					for _, project := range []string{"", "p", "q", "none"} {
						q := usage.Question{May: may, In: in, Person: person}
						var got, want []string
						if err := s.EachEntry(ctx, project, q, func(e usage.Entry) error { got = append(got, show(e)); return nil }); err != nil {
							t.Fatal(err)
						}
						for _, e := range samples {
							if q.LetsEntry(project, e) {
								want = append(want, show(e))
							}
						}
						if slices.Sort(got); !slices.Equal(got, sorted(want)) {
							t.Errorf("%q %+v:\n%q\n%q", project, q, got, want)
						}
						places := map[usage.Place]bool{}
						for _, e := range samples {
							if q.LetsEntry(project, e) {
								places[usage.Place{Project: e.Project, Person: e.Person}] = true
							}
						}
						for after := (usage.Place{}); ; {
							next, found, err := s.NextWork(ctx, project, q, after)
							if err != nil {
								t.Fatal(err)
							}
							if !found {
								break
							}
							if !places[next] {
								t.Errorf("%q %+v: %v is no place of the answer, or comes twice", project, q, next)
								break
							}
							delete(places, next)
							after = next
						}
						if len(places) != 0 {
							t.Errorf("%q %+v: nobody names %v", project, q, places)
						}
					}
				}
			}
		}
	})
}

// endsAtOnce expects the error of take, and no second call after it.
func endsAtOnce(t *testing.T, what string, each func(take func() error) error) {
	t.Helper()
	all, n, enough := 0, 0, errors.New("enough")
	if err := each(func() error { all++; return nil }); err != nil || all < 2 {
		t.Fatalf("%d %s, which shows nothing, %v", all, what, err)
	}
	if err := each(func() error { n++; return enough }); !errors.Is(err, enough) || n != 1 {
		t.Errorf("%d of %d %s were read, %v", n, all, what, err)
	}
}

func sorted(all []string) []string { slices.Sort(all); return all }

func together(n int, do func(int)) {
	var wait sync.WaitGroup
	for i := range n {
		wait.Go(func() { do(i) })
	}
	wait.Wait()
}

// show writes all of a value, with the number behind the pointer.
func show(value any) string {
	if k, ok := value.(usage.Kept); ok {
		if l, ok := k.Fact.(usage.Limit); ok && l.Used != nil {
			used := *l.Used
			l.Used = nil
			k.Fact = l
			return fmt.Sprintf("%+v used %v", k, used)
		}
	}
	return fmt.Sprintf("%+v", value)
}
