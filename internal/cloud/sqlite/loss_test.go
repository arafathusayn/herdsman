package sqlite

import (
	"errors"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Every end of a link tells who lost a right by it, whichever change makes it.
func TestWhoLosesARight(t *testing.T) {
	s := team(t)
	var got []people.Loss
	s.OnLoss(func(l people.Loss) {
		// The change is there already, and the store is free.
		must(t, s.Read(t.Context(), func(View) error { return nil }))
		slices.Sort(l.People)
		got = append(got, l)
	})
	links := func(fn func(changeTx) error) func() error {
		return func() error { return s.write(t.Context(), true, fn) }
	}
	member := graph.Pair{Kind: "member_of", From: "bob", To: "orchard"}
	broken := errors.New("broken")
	for _, c := range []struct {
		what string
		do   func() error
		fail error
		want people.Loss
	}{
		{"nothing", links(func(tx changeTx) error { return tx.EndLinks("nobody") }), nil, people.Loss{}},
		{"an end that is taken back", links(func(tx changeTx) error { return errors.Join(tx.EndLink(member), broken) }), broken, people.Loss{People: []string{"bob"}}},
		{"one link", links(func(tx changeTx) error { return tx.EndLink(member) }), nil, people.Loss{People: []string{"bob"}}},
		{"the same again", links(func(tx changeTx) error { return tx.EndLink(member) }), graph.ErrUnknown, people.Loss{}},
		{"a new link", links(func(tx changeTx) error { return tx.AddLink("again", member) }), nil, people.Loss{}},
		{"a thing of a project", links(func(tx changeTx) error {
			return errors.Join(tx.AddLink("inc", graph.Pair{Kind: "includes", From: "orchard", To: "api"}), tx.EndLink(graph.Pair{Kind: "includes", From: "orchard", To: "api"}))
		}), nil, people.Loss{Everyone: true}},
		{"a whole project", links(func(tx changeTx) error { return tx.EndLinks("orchard") }), nil, people.Loss{People: []string{"ada", "bob"}}},
	} {
		got = nil
		if err := c.do(); !errors.Is(err, c.fail) {
			t.Fatalf("%s: %v", c.what, err)
		}
		switch {
		case !c.want.Everyone && c.want.People == nil:
			if got != nil {
				t.Errorf("%s: %+v", c.what, got)
			}
		case len(got) != 1 || got[0].Everyone != c.want.Everyone || !slices.Equal(got[0].People, c.want.People):
			t.Errorf("%s: %+v, want %+v", c.what, got, c.want)
		}
	}
}
