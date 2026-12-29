package access

import (
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// more are the links that no world has, because no right looks at them.
var more = []ontology.Link{
	{Kind: ontology.BelongsTo, From: "ann", To: "org"}, {Kind: ontology.BelongsTo, From: "bob", To: "org"},
	{Kind: ontology.PartOf, From: "p", To: "org"}, {Kind: ontology.About, From: "t", To: "r"},
	{Kind: ontology.AssignedTo, From: "t", To: "bob"},
}

// readable is what ann may read, thing by thing and action by action.
func (w *world) readable(t testing.TB, p *Policy, g *memory) []bool {
	s, err := subjectOf(g, "ann", neverEnds)
	if err != nil {
		t.Fatal(err)
	}
	var out []bool
	for _, x := range w.things(t, g) {
		for _, a := range allActions {
			if typeOf(a) == x.res.Type && !p.Changes(string(a)) {
				out = append(out, p.decide(s, a, x.res, w.over(g, channelFor(a))).Allow)
			}
		}
	}
	return out
}

func loses(before, after []bool) bool {
	for i := range before {
		if before[i] && !after[i] {
			return true
		}
	}
	return false
}

// reaches says whether the end of a link is announced to ann.
func (m *memory) reaches(l ontology.Link) bool {
	switch LostWith(l.Kind) {
	case ThatPerson:
		return l.From == "ann"
	case TheProject:
		return l.From == "ann" || slices.ContainsFunc(m.all, func(o ontology.Link) bool {
			return o.From == "ann" && o.To == l.To && (o.Kind == ontology.ProjectAdmin || o.Kind == ontology.ProjectMember)
		})
	}
	return true
}

// Whoever can read less after links have ended is among those who are told, in every small
// world, for each link by itself and for all links of a person at once.
func TestWhoeverLosesARightIsReached(t *testing.T) {
	p := mustBuiltin(t)
	others := map[ontology.Kind]int{} // how often ann lost by the end of a link that was not theirs
	seen := map[ontology.Kind]bool{}
	worlds(func(w *world) {
		// The third person is like the second, and whoever was removed has nothing to lose.
		if !*everyWorld && (w.role[2] != [2]int{} || w.removed != [3]bool{}) {
			return
		}
		g := w.store()
		for _, l := range more {
			g.join(l)
		}
		all, before := g.all, w.readable(t, p, g)
		without := func(ending []ontology.Link) {
			told := slices.ContainsFunc(ending, g.reaches)
			g.all = slices.DeleteFunc(slices.Clone(all), func(l ontology.Link) bool { return slices.Contains(ending, l) })
			lost := loses(before, w.readable(t, p, g))
			g.all = all
			if lost && !told {
				t.Fatalf("ann loses a right with %+v and is not told, in %+v", ending, *w)
			}
			if lost && ending[0].From != "ann" {
				others[ending[0].Kind]++
			}
		}
		for _, l := range all {
			seen[l.Kind] = true
			without([]ontology.Link{l})
		}
		for _, who := range personIDs {
			if own := g.where(func(l ontology.Link) bool { return l.From == who || l.To == who }); len(own) > 0 {
				without(own)
			}
		}
	})
	for _, kind := range kinds.Links() {
		if !seen[kind] {
			t.Errorf("no world has a %s", kind)
		}
	}
	for _, kind := range []ontology.Kind{ontology.ProjectAdmin, ontology.ProjectMember, ontology.Includes, ontology.Tracks, ontology.InList} {
		if others[kind] == 0 {
			t.Errorf("the end of a %s takes nothing from others, which shows nothing", kind)
		}
	}
}

// What is known about a person, beside their links, gives and takes nobody else a right.
func TestTheStateOfAPersonIsNoRightOfOthers(t *testing.T) {
	p := mustBuiltin(t)
	purged := person("bob", "removed", "2026-01-01")
	delete(purged.Attrs, "email")
	for name, bob := range map[string]ontology.Node{
		"removed": person("bob", "removed", "2026-01-01"), "purged": purged,
		"ended": person("bob", "access_ended", "1800000000001"), "another address": person("bob", "email", "new@example.com"),
	} {
		worlds(func(w *world) {
			if w.removed[1] || !*everyWorld && (w.role[2] != [2]int{} || w.removed[0] || w.list > 0 || w.has != [2][2]bool{}) {
				return
			}
			g := w.store()
			before := w.readable(t, p, g)
			g.put(bob)
			if !slices.Equal(before, w.readable(t, p, g)) {
				t.Fatalf("%s: ann may read something else in %+v", name, *w)
			}
		})
	}
}

func TestAnUnknownKindConcernsEverybody(t *testing.T) {
	if got := LostWith("a new kind"); got != Everybody {
		t.Error(got)
	}
}
