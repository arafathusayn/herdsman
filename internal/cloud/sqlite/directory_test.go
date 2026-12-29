package sqlite

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

func TestAnInstallationIsForOneOrganisation(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	if _, err := site.s.Organisation(t.Context()); !errors.Is(err, ErrOrganisation) {
		t.Errorf("there is none yet: %v", err)
	}
	must(t, site.s.MakeOrganisation(t.Context()))
	first, err := site.s.Organisation(t.Context())
	must(t, err)
	must(t, site.s.MakeOrganisation(t.Context()))
	if again, err := site.s.Organisation(t.Context()); err != nil || again != first || !strings.HasPrefix(first, "organisation_") {
		t.Errorf("%q and then %q %v", first, again, err)
	}
	must(t, site.s.Write(t.Context(), func(tx Tx) error { return tx.AddNode(graph.Node{ID: "org_2", Kind: "organisation"}) }))
	if _, err := site.s.Organisation(t.Context()); !errors.Is(err, ErrOrganisation) {
		t.Errorf("two are taken: %v", err)
	}
}

// What access decides by has to be what the store knows.
func TestTheGraphOfTheRights(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	admin := w.Who(signInFirst(t, w, "ada")).Person()
	id := w.Who(w.SignIn("ann")).Person()
	look := func(fn func(View)) {
		t.Helper()
		must(t, site.s.Read(t.Context(), func(v View) error { fn(v); return nil }))
	}
	revision := func() (n int64) {
		t.Helper()
		look(func(v View) { var err error; n, err = v.Revision(); must(t, err) })
		return n
	}
	look(func(v View) {
		n, ok, err := v.Node(id)
		if err != nil || !ok || n.Kind != "person" || n.Attrs["subject"] != "ann" || len(n.Attrs) != 2 {
			t.Errorf("%+v %v %v", n, ok, err)
		}
		if n, ok, err := v.Node(home); err != nil || !ok || n.Kind != "organisation" || n.Attrs != nil {
			t.Errorf("%+v %v %v", n, ok, err)
		}
		if _, ok, err := v.Node("person_nobody"); ok || err != nil {
			t.Error("somebody unknown is there", err)
		}
		from, err := v.LinksFrom(admin)
		must(t, err)
		to, err := v.LinksTo(home)
		must(t, err)
		if len(from) != 1 || !slices.Equal(from, to) || from[0].Kind != "platform_admin_of" || from[0].From != admin || from[0].To != home || from[0].Generation == 0 || from[0].Since == 0 {
			t.Errorf("%+v and %+v", from, to)
		}
		if role, err := v.Role(id); err != nil {
			t.Errorf("%v %v", role, err)
		}
		if _, err := v.Seen(id, "p"); err == nil {
			t.Error("something is known of task tools")
		}
	})
	before := revision()
	must(t, w.EndAccess(t.Context(), id))
	ended := strconv.FormatInt(w.Clock.Now().UnixMilli(), 10)
	if after := revision(); after <= before {
		t.Errorf("the revision was %d and is %d", before, after)
	}
	look(func(v View) {
		if n, _, _ := v.Node(id); n.Attrs[endedAttr] != ended || n.Attrs[removedAttr] != "" {
			t.Errorf("ended: %+v", n.Attrs)
		}
	})
	w.Clock.Correct(time.Hour)
	must(t, w.Remove(t.Context(), id))
	look(func(v View) {
		n, _, _ := v.Node(id)
		if _, err := strconv.ParseInt(n.Attrs[endedAttr], 10, 64); err == nil || n.Attrs[removedAttr] == "" {
			t.Errorf("an end without a date, and a removal: %+v", n.Attrs)
		}
	})
	must(t, site.s.write(t.Context(), true, func(tx changeTx) error { return tx.EndLinks(admin) }))
	look(func(v View) {
		if from, err := v.LinksFrom(admin); err != nil || len(from) != 0 {
			t.Errorf("a link that ended counts: %+v %v", from, err)
		}
	})
}

func TestTheAuditOfAnAnswerIsWhole(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	count := func() int { return len(site.list("SELECT number FROM audit")) }
	good := audit.Entry{Actor: "a", Action: "person.read", Object: "b", Rule: "c"}
	looked := false
	look := func(directory.View) { looked = true }
	before := count()
	bad := good
	bad.Object = "a name with spaces"
	if err := site.s.Directory().Record(t.Context(), []audit.Entry{good, bad}, false, look); err == nil || looked || count() != before {
		t.Errorf("half of it is kept: %v, %d entries", err, count()-before)
	}
	must(t, site.s.Directory().Record(t.Context(), []audit.Entry{good, good}, false, look))
	if !looked || count() != before+2 {
		t.Errorf("%d entries", count()-before)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := site.s.Directory().Read(ctx, func(directory.View) error { return nil }); err == nil {
		t.Error("a caller who is gone reads")
	}
	if err := site.s.Directory().Joined(t.Context(), func(directory.View) error { return nil }); err == nil {
		t.Error("it joins a transaction that is not there")
	}
}

// The page is what the terms say, and each row brings its own facts to be asked again.
func TestThePeopleOfAPage(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	ids := map[string]string{}
	for _, name := range []string{"ann", "bob", "cid", "dee"} {
		ids[name] = w.Who(w.SignIn(name)).Person()
	}
	must(t, site.s.Write(t.Context(), func(tx Tx) error {
		return errors.Join(tx.AddNode(graph.Node{ID: "p", Kind: "project"}), tx.AddNode(graph.Node{ID: "q", Kind: "project"}),
			changeTx{tx}.AddLink("l1", graph.Pair{Kind: "member_of", From: ids["ann"], To: "p"}),
			changeTx{tx}.AddLink("l2", graph.Pair{Kind: "member_of", From: ids["bob"], To: "p"}),
			changeTx{tx}.AddLink("l3", graph.Pair{Kind: "member_of", From: ids["cid"], To: "q"}),
			changeTx{tx}.AddLink("l4", graph.Pair{Kind: "member_of", From: ids["dee"], To: "p"}))
	}))
	must(t, site.s.write(t.Context(), true, func(tx changeTx) error { return tx.EndLinks(ids["dee"]) }))
	in := map[string]int64{"p": 1}
	for name, c := range map[string]struct {
		terms access.Terms
		want  []string
	}{
		"nobody":             {access.Terms{}, nil},
		"of another kind":    {access.Terms{Type: access.Usage, All: true}, nil},
		"nothing in it":      {access.Terms{Type: access.Person}, nil},
		"everybody":          {access.Terms{Type: access.Person, All: true}, []string{"ann", "bob", "cid", "dee"}},
		"oneself":            {access.Terms{Type: access.Person, Owner: ids["cid"]}, []string{"cid"}},
		"a project":          {access.Terms{Type: access.Person, Projects: in}, []string{"ann", "bob"}},
		"both":               {access.Terms{Type: access.Person, Projects: in, Owner: ids["cid"]}, []string{"ann", "bob", "cid"}},
		"an unknown project": {access.Terms{Type: access.Person, Projects: map[string]int64{"x\"]": 1}}, nil},
	} {
		want := []string{}
		for _, who := range c.want {
			want = append(want, ids[who])
		}
		slices.Sort(want)
		must(t, site.s.Read(t.Context(), func(v View) error {
			all, err := v.People(c.terms, "", 100)
			must(t, err)
			if len(all) != len(want) {
				t.Errorf("%s: %d people, want %d", name, len(all), len(want))
			}
			if len(want) > 1 {
				rest, err := v.People(c.terms, want[0], 1)
				must(t, err)
				if len(rest) != 1 {
					t.Errorf("%s: %d after the first", name, len(rest))
				}
				if last, err := v.People(c.terms, want[len(want)-1], 1); err != nil || len(last) != 0 {
					t.Errorf("%s: %d after the last %v", name, len(last), err)
				}
			}
			return nil
		}))
	}
}

func TestTheQuestionsOfTheDirectoryHaveAnIndex(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	for name, c := range map[string]struct {
		query string
		args  int
	}{"node": {qNode, 1}, "from": {qLive + "src = ?", 1}, "to": {qLive + "dst = ?", 1}, "revision": {qRevision, 0}, "people": {qPeople, 6}} {
		must(t, site.s.w.Query("EXPLAIN QUERY PLAN "+c.query, slices.Repeat([]any{nil}, c.args), func(r sqlitefile.Row) error {
			// The two short lists of the page come with the question.
			if step := r.Text(3); strings.Contains(step, "SCAN") && !strings.Contains(step, "json_each") || strings.Contains(step, "TEMP B-TREE FOR ORDER") || strings.Contains(step, "AUTOMATIC") {
				t.Errorf("%s: %s", name, step)
			}
			return nil
		}))
	}
}

var _ people.View = View{}
