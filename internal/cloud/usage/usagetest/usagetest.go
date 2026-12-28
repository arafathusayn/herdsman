// Package usagetest says what every store of the Cloud's usage has to do, as tests that
// an adapter runs against itself.
package usagetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// Monday is the day that the tests are about.
var Monday = time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

func days(from, to int) usage.Period {
	return usage.Period{From: Monday.AddDate(0, 0, from), To: Monday.AddDate(0, 0, to)}
}

var errStop = errors.New("stop")

// Reports checks a usage.ReportStore. fresh gives an empty one each time.
func Reports(t *testing.T, fresh func(t *testing.T) usage.ReportStore) {
	ctx := context.Background()
	half := 42.5
	samples := []usage.Kept{
		{Person: "ann", ID: "active", Fact: usage.Active{}, Seen: []time.Time{Monday}},
		{Person: "ann", ID: "limit", Seen: []time.Time{Monday.Add(5 * time.Hour), Monday.Add(30 * time.Hour)}, Fact: usage.Limit{
			Service: "claude", Account: usage.Company, Name: "seven_day", Window: 7 * 24 * time.Hour, Used: &half, ResetsAt: Monday.Add(72*time.Hour + time.Nanosecond), Applies: true,
		}},
		{Person: "ann", ID: "bare limit", Seen: []time.Time{Monday}, Fact: usage.Limit{Service: "claude", Account: usage.Company}},
		{Person: "ann", ID: "tokens", Seen: []time.Time{Monday.Add(9*time.Hour + 123456789)}, SetAside: true, Fact: usage.Tokens{
			Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 1 << 50, usage.Input: 0}, Tops: usage.Counts{usage.Total: 1 << 50, usage.Input: 3}, Complete: true},
		}},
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
		s := fresh(t)
		put(t, s, samples...)
		for _, want := range samples {
			if got, found := get(t, s, want.Person, want.ID); !found || show(got) != show(want) {
				t.Errorf("%s of %s: %v\n%s\n%s", want.ID, want.Person, found, show(got), show(want))
			}
		}
		if got, found := get(t, s, "bob", "tokens"); found {
			t.Errorf("a report of ann is found under bob: %s", show(got))
		}
	})
	t.Run("a second write replaces the first", func(t *testing.T) {
		s := fresh(t)
		put(t, s, samples[3])
		next := samples[3]
		next.Fact = usage.Tokens{Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Output: 7}, Tops: usage.Counts{usage.Output: 7}}}
		next.SetAside = false
		put(t, s, next)
		if got, _ := get(t, s, "ann", "tokens"); show(got) != show(next) {
			t.Errorf("%s\n%s", show(got), show(next))
		}
	})
	t.Run("a change is whole or nothing, and sees itself", func(t *testing.T) {
		s := fresh(t)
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
	t.Run("an ended request changes nothing", func(t *testing.T) {
		s := fresh(t)
		ended, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.WriteReports(ended, func(tx usage.ReportTx) error { return tx.PutReport(samples[0]) }); err == nil {
			t.Error("no error")
		}
		if _, found := get(t, s, "ann", "active"); found {
			t.Error("it is kept")
		}
	})
	t.Run("changes at the same time lose nothing", func(t *testing.T) {
		s := fresh(t)
		reports := usage.NewReports(s)
		together(20, func(i int) {
			_, err := reports.Keep(ctx, "ann", []usage.Report{{ID: "one", Time: Monday, Fact: usage.Tokens{
				Service: "claude", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 5, usage.Kinds[1+i%4]: int64(i)}},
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
	t.Run("a question gets its reports and no others", func(t *testing.T) {
		s := fresh(t)
		put(t, s, samples...)
		for _, may := range []usage.Filter{{}, {All: true}, {Owner: "ann"}, {Owner: "bob"}, {Projects: map[string]time.Time{"p": {}}}} {
			for _, in := range []usage.Period{days(0, 1), days(1, 2), days(0, 9), days(-3, 0), days(2, 3)} {
				for _, person := range []string{"", "ann", "bob", "' OR 1=1 --"} {
					q := usage.Question{May: may, In: in, Person: person}
					var got, want []string
					if err := s.EachReport(ctx, q, func(k usage.Kept) { got = append(got, show(k)) }); err != nil {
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

// Place is a usage.ProjectStore whose intervals a test can set.
type Place interface {
	usage.ProjectStore
	SetMembership(project, person string, generation int64, i usage.Interval)
	SetLink(project, repository string, generation int64, i usage.Interval)
}

// Projects checks a usage.ProjectStore. fresh gives an empty one each time.
func Projects(t *testing.T, fresh func(t *testing.T) Place) {
	ctx := context.Background()
	base := usage.Entry{
		Source: usage.Source{Person: "ann", Installation: "mac"},
		Series: usage.Series{Session: "s", Service: "claude", Model: "m", Day: Monday, Project: "p", Membership: 1, Repository: "r", Link: 1},
		First:  Monday.Add(9*time.Hour + 1), Last: Monday.Add(10 * time.Hour), Account: usage.Company,
		Tally: usage.Tally{Counts: usage.Counts{usage.Total: 0, usage.Input: 9}, Tops: usage.Counts{usage.Total: 0, usage.Input: 9}, Complete: true},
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

	t.Run("every part of a series tells it apart", func(t *testing.T) {
		for i, want := range samples {
			s := fresh(t)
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
		s := fresh(t)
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
	t.Run("the past has each interval of its own", func(t *testing.T) {
		s := fresh(t)
		ended, open := usage.Interval{From: Monday, To: Monday.Add(time.Hour + 1)}, usage.Interval{From: Monday.Add(2 * time.Hour)}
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
	t.Run("changes at the same time lose nothing", func(t *testing.T) {
		s := fresh(t)
		s.SetMembership("p", "ann", 1, usage.Interval{From: Monday})
		s.SetLink("p", "r", 1, usage.Interval{From: Monday})
		projects := usage.NewProjects(s, func() time.Time { return Monday.Add(23 * time.Hour) })
		together(20, func(i int) {
			verdicts, err := projects.Accept(ctx, base.Source, []usage.Record{{
				Series: base.Series, Account: base.Account, Tally: usage.Tally{Counts: usage.Counts{usage.Total: int64(i)}},
				First: base.First, Last: base.First.Add(time.Duration(i)), Clock: usage.Clock{Sent: Monday, Received: Monday, Server: Monday},
			}})
			if err != nil || verdicts[0] != usage.Accepted {
				t.Error(verdicts, err)
			}
		})
		if got, _ := get(t, s, base); got.Counts[usage.Total] != 19 || !got.Last.Equal(base.First.Add(19)) {
			t.Errorf("the entry is %s", show(got))
		}
	})
	t.Run("a question gets its entries and no others", func(t *testing.T) {
		s := fresh(t)
		put(t, s, samples...)
		admin := func(since time.Time) usage.Filter {
			return usage.Filter{Owner: "bob", Projects: map[string]time.Time{"p": since}}
		}
		for _, may := range []usage.Filter{{}, {All: true}, {Owner: "ann"}, admin(time.Time{}), admin(base.First), admin(base.First.Add(1)), {Projects: map[string]time.Time{"q": Monday}}} {
			for _, in := range []usage.Period{days(0, 1), days(1, 2), days(0, 9), days(-3, 0)} {
				for _, person := range []string{"", "ann", "bob", "' OR 1=1 --"} {
					for _, project := range []string{"", "p", "q", "none"} {
						q := usage.Question{May: may, In: in, Person: person}
						var got, want []string
						if err := s.EachEntry(ctx, project, q, func(e usage.Entry) { got = append(got, show(e)) }); err != nil {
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
					}
				}
			}
		}
	})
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
