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
		l.People = slices.Compact(l.People)
		got = append(got, l)
	})
	// Ada and bob are in the orchard. Cat is only in the meadow, and dan runs the platform.
	must(t, s.Write(t.Context(), func(tx Tx) error {
		return errors.Join(tx.AddNode(graph.Node{ID: "cat", Kind: "person"}), tx.AddNode(graph.Node{ID: "dan", Kind: "person"}),
			tx.AddNode(graph.Node{ID: "meadow", Kind: "project"}), tx.AddNode(graph.Node{ID: "org", Kind: "organisation"}))
	}))
	links := func(fn func(changeTx) error) func() error {
		return func() error { return s.write(t.Context(), true, fn) }
	}
	member := graph.Pair{Kind: "member_of", From: "bob", To: "orchard"}
	must(t, links(func(tx changeTx) error {
		return errors.Join(tx.AddLink("cats", graph.Pair{Kind: "member_of", From: "cat", To: "meadow"}), tx.AddLink("dans", graph.Pair{Kind: "platform_admin_of", From: "dan", To: "org"}),
			tx.AddLink("bobs", graph.Pair{Kind: "platform_admin_of", From: "bob", To: "org"}))
	})())
	broken := errors.New("broken")
	for _, c := range []struct {
		what string
		do   func() error
		fail error
		want people.Loss
	}{
		{"nothing", links(func(tx changeTx) error { return tx.EndLinks("nobody") }), nil, people.Loss{}},
		{"an end that is taken back", links(func(tx changeTx) error { return errors.Join(tx.EndLink(member), broken) }), broken, people.Loss{People: []string{"ada", "bob"}}},
		{"one link", links(func(tx changeTx) error { return tx.EndLink(member) }), nil, people.Loss{People: []string{"ada", "bob"}}},
		{"the same again", links(func(tx changeTx) error { return tx.EndLink(member) }), graph.ErrUnknown, people.Loss{}},
		{"a new link", links(func(tx changeTx) error { return tx.AddLink("again", member) }), nil, people.Loss{}},
		{"a thing of a project", links(func(tx changeTx) error {
			return errors.Join(tx.AddLink("inc", graph.Pair{Kind: "includes", From: "orchard", To: "api"}), tx.EndLink(graph.Pair{Kind: "includes", From: "orchard", To: "api"}))
		}), nil, people.Loss{Everyone: true}},
		{"the role of an admin", links(func(tx changeTx) error {
			return tx.EndLink(graph.Pair{Kind: "platform_admin_of", From: "bob", To: "org"})
		}), nil, people.Loss{People: []string{"bob"}}},
		{"a purge", links(func(tx changeTx) error { _, err := tx.Purge("nobody"); return err }), nil, people.Loss{Everyone: true}},
		{"a person in two projects", links(func(tx changeTx) error {
			return errors.Join(tx.AddLink("both", graph.Pair{Kind: "admin_of", From: "bob", To: "meadow"}), tx.EndLinks("bob"))
		}), nil, people.Loss{People: []string{"ada", "bob", "cat"}}},
		{"a project that bob has left", links(func(tx changeTx) error { return tx.EndLink(graph.Pair{Kind: "member_of", From: "cat", To: "meadow"}) }), nil, people.Loss{People: []string{"cat"}}},
		{"back again", links(func(tx changeTx) error { return tx.AddLink("back", member) }), nil, people.Loss{}},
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
