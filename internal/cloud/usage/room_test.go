package usage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
)

// filled is a store in which ann has already used so much.
type filled struct {
	*memory.Store
	ann int64
}

type filledReports struct {
	usage.ReportTx
	ann int64
}

type filledProjects struct {
	usage.ProjectTx
	ann int64
}

func more(person string, ann, used int64) int64 {
	if person == "ann" {
		return used + ann
	}
	return used
}

func (tx filledReports) Used(person string) (int64, error) {
	used, err := tx.ReportTx.Used(person)
	return more(person, tx.ann, used), err
}

func (tx filledProjects) Used(person string) (int64, error) {
	used, err := tx.ProjectTx.Used(person)
	return more(person, tx.ann, used), err
}

func (s *filled) WriteReports(ctx context.Context, do func(usage.ReportTx) error) error {
	return s.Store.WriteReports(ctx, func(tx usage.ReportTx) error { return do(filledReports{tx, s.ann}) })
}

func (s *filled) WriteProjects(ctx context.Context, do func(usage.ProjectTx) error) error {
	return s.Store.WriteProjects(ctx, func(tx usage.ProjectTx) error { return do(filledProjects{tx, s.ann}) })
}

// EachRoom forgets the filter, which must not show bob the others.
func (s *filled) EachRoom(ctx context.Context, _ usage.Filter, take func(string, int64)) error {
	return s.Store.EachRoom(ctx, usage.Filter{All: true}, func(person string, used int64) { take(person, more(person, s.ann, used)) })
}

func TestOnePersonCannotFillTheStore(t *testing.T) {
	s := &filled{Store: &memory.Store{}}
	reports, ctx, at := usage.NewReports(s), t.Context(), usagetest.Monday.Add(time.Hour)
	tokens := func(id string, total int64) usage.Report {
		return usage.Report{ID: id, Time: at, Fact: usage.Tokens{Service: "claude", Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: total}, Complete: true}}}
	}
	keep := func(person string, all ...usage.Report) error {
		_, err := reports.Keep(ctx, person, all)
		return err
	}
	total := func() (n int64) {
		got, err := usagetest.AskPeople(ctx, reports, usage.Question{May: usage.Filter{All: true}, Person: "ann", In: usage.Period{From: usagetest.Monday, To: usagetest.Monday.AddDate(0, 0, 1)}})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range got.Tokens {
			n += u.Counts[usage.Total]
		}
		return n
	}
	if err := keep("ann", tokens("a", 5)); err != nil {
		t.Fatal(err)
	}
	one := usage.Kept{Person: "ann", ID: "a", Fact: tokens("a", 5).Fact, Seen: []time.Time{at}}.Size()
	s.ann = usage.MaxRoom - 2*one // with room for exactly one more
	if err := keep("ann", tokens("b", 7)); err != nil {
		t.Errorf("the last report that fits: %v", err)
	}
	if err := keep("ann", tokens("a", 6), tokens("c", 100)); !errors.Is(err, usage.ErrNoRoom) || total() != 12 {
		t.Errorf("a report too many: %v, and the sum is %d", err, total())
	}
	for name, one := range map[string]usage.Report{"a repeat": tokens("b", 7), "a number that grows": tokens("a", 9)} {
		if err := keep("ann", one); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := keep("bob", tokens("c", 100)); err != nil || total() != 16 {
		t.Errorf("another person: %v, and the sum is %d", err, total())
	}
	rooms, err := reports.Rooms(ctx, usage.Filter{All: true})
	if err != nil || len(rooms) != 2 || rooms[0] != (usage.Room{Person: "ann", Used: usage.MaxRoom}) || rooms[1].Person != "bob" || rooms[1].Left != usage.MaxRoom-rooms[1].Used {
		t.Errorf("an admin sees %+v, %v", rooms, err)
	}
	if rooms, err := reports.Rooms(ctx, usage.Filter{Owner: "bob"}); err != nil || len(rooms) != 1 || rooms[0].Person != "bob" {
		t.Errorf("bob sees %+v, %v", rooms, err)
	}

	// The records of projects are in the same room.
	s.SetMembership("p", "ann", 1, usage.Interval{From: usagetest.Monday})
	s.SetLink("p", "r", 1, usage.Interval{From: usagetest.Monday})
	projects, err := usagetest.Start(ctx, s, func() (time.Time, error) { return at.Add(5 * time.Hour), nil }, usage.ClockReading{Boot: "1", Wall: at.Add(5 * time.Hour), Elapsed: time.Hour}, "run")
	if err != nil {
		t.Fatal(err)
	}
	record := usage.Record{
		Series:  usage.Series{Session: "s", Service: "claude", Day: usagetest.Monday, Run: "1", Project: "p", Membership: 1, Repository: "r", Link: 1},
		Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: 1}, Complete: true},
		Sample: usage.Sample{Clock: "run", Server: at}, First: time.Hour, Last: 2 * time.Hour,
	}
	from := usage.Source{Person: "ann", Installation: "mac"}
	if got, err := projects.Accept(ctx, from, []usage.Record{record}); !errors.Is(err, usage.ErrNoRoom) || got != nil {
		t.Errorf("a record too many: %v, %v", got, err)
	}
	s.ann = 0
	if got, err := projects.Accept(ctx, from, []usage.Record{record}); err != nil || got[0] != usage.Accepted {
		t.Errorf("a record with room: %v, %v", got, err)
	}
}
