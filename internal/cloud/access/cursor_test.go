package access

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

func newCursors(t *testing.T, key byte, epoch string) *Cursors {
	t.Helper()
	c, err := NewCursors([32]byte{key}, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// feedOffice has a list with a task in p, which bob runs with a key of their own.
func feedOffice() *memory {
	store := office()
	store.join(ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"})
	store.join(ontology.Link{Kind: ontology.Holds, From: "bob", To: "account"})
	store.seen = map[string]int64{"bob in p": 4}
	return store
}

func TestACursorEndsWhenAnythingItStandsForChanges(t *testing.T) {
	cursors, policy := newCursors(t, 1, "first"), mustBuiltin(t)
	newer, err := load(builtin + "\n# another revision\n")
	if err != nil {
		t.Fatal(err)
	}
	question := Question{"ListTasks", `{"project":"p"}`}
	type reading struct {
		cursors  *Cursors
		policy   *Policy
		store    *memory
		session  Session
		action   Action
		question Question
		cursor   string
	}
	mark, err := cursors.Mark(policy.Within(feedOffice(), Session{"bob", start + 100, Web}, writesTo(nil)), TaskFeed, question, "place-17")
	if err != nil {
		t.Fatal(err)
	}
	place := func(change func(*reading)) (string, error) {
		r := reading{cursors, policy, feedOffice(), Session{"bob", start + 100, Web}, TaskFeed, question, mark}
		change(&r)
		return r.cursors.Place(r.policy.Within(r.store, r.session, writesTo(nil)), r.action, r.question, r.cursor)
	}
	again, err := cursors.Mark(policy.Within(feedOffice(), Session{"bob", start + 100, Web}, writesTo(nil)), TaskFeed, question, "place-17")
	if err != nil || strings.Contains(mark, "17") || again == mark {
		t.Error("a cursor shows its place, or is the same twice")
	}
	join := func(l ontology.Link) func(*reading) { return func(r *reading) { r.store.join(l) } }
	next := func(kind ontology.Kind) func(*reading) {
		return func(r *reading) { r.store.change(kind, func(l *ontology.Link) { l.Generation++ }) }
	}
	for name, change := range map[string]func(*reading){
		"nothing": func(*reading) {},
		// What happens to others does not show in this person's cursors.
		"the revision of all rights":    func(r *reading) { r.store.revision++ },
		"a member of another project":   join(ontology.Link{Kind: ontology.ProjectMember, From: "cat", To: "q"}),
		"a repository of another one":   join(ontology.Link{Kind: ontology.Includes, From: "q", To: "s"}),
		"somebody is a platform admin":  join(ontology.Link{Kind: ontology.PlatformAdmin, From: "cat", To: "org"}),
		"a repository in the project":   join(ontology.Link{Kind: ontology.Includes, From: "p", To: "s"}),
		"items of another person":       func(r *reading) { r.store.seen["cat in p"] = 9 },
		"items in a project not theirs": func(r *reading) { r.store.seen["bob in q"] = 9 },
		"another order of the links":    func(r *reading) { slices.Reverse(r.store.all) },
	} {
		if got, err := place(change); err != nil || got != "place-17" {
			t.Errorf("%s ends the cursor: %q, %v", name, got, err)
		}
	}
	for name, change := range map[string]func(*reading){
		"another person": func(r *reading) {
			r.store.change(ontology.ProjectAdmin, func(l *ontology.Link) { l.From = "ann" })
			r.store.change(ontology.Holds, func(l *ontology.Link) { l.From = "ann" })
			r.store.drop(ontology.PlatformAdmin)
			r.store.seen["ann in p"] = 4
			r.session.Person = "ann"
		},
		"another sign-in":          func(r *reading) { r.session.SignedIn++ },
		"another channel":          func(r *reading) { r.session.Channel = Command },
		"another action":           func(r *reading) { r.action = TaskRead },
		"another method":           func(r *reading) { r.question.Method = "ListTaskFeed" },
		"another question":         func(r *reading) { r.question.Text = `{"project":"q"}` },
		"another table":            func(r *reading) { r.policy = newer },
		"another server":           func(r *reading) { r.cursors = newCursors(t, 2, "first") },
		"after a return to a copy": func(r *reading) { r.cursors = newCursors(t, 1, "second") },
		"the role is gone":         func(r *reading) { r.store.drop(ontology.ProjectAdmin) },
		"the role is another one":  next(ontology.ProjectAdmin),
		"an admin who became a member": func(r *reading) {
			r.store.change(ontology.ProjectAdmin, func(l *ontology.Link) { l.Kind = ontology.ProjectMember })
		},
		"one project more":                    join(ontology.Link{Kind: ontology.ProjectMember, From: "bob", To: "q"}),
		"a platform admin now":                join(ontology.Link{Kind: ontology.PlatformAdmin, From: "bob", To: "org"}),
		"a new key":                           next(ontology.Holds),
		"the list was linked again":           next(ontology.Tracks),
		"another list in its place":           func(r *reading) { r.store.change(ontology.Tracks, func(l *ontology.Link) { l.To = "m" }) },
		"no list any more":                    func(r *reading) { r.store.drop(ontology.Tracks) },
		"an item was lost or won":             func(r *reading) { r.store.seen["bob in p"]++ },
		"what was seen cannot be read":        func(r *reading) { r.store.err = map[string]error{"seen": errors.New("disk")} },
		"a changed cursor":                    func(r *reading) { r.cursor = "AAAA" + r.cursor[4:] },
		"text that is no cursor":              func(r *reading) { r.cursor = "%" },
		"nothing":                             func(r *reading) { r.cursor = "" },
		"wrong text after a whole cursor":     func(r *reading) { r.cursor += "!" },
		"a line end after a whole cursor":     func(r *reading) { r.cursor += "\n" },
		"a line end inside a cursor":          func(r *reading) { r.cursor = r.cursor[:4] + "\r\n" + r.cursor[4:] },
		"wrong text and more after a cursor":  func(r *reading) { r.cursor += "!AAAA" },
		"a question without a method":         func(r *reading) { r.question.Method = "" },
		"cursors without a key":               func(r *reading) { r.cursors = &Cursors{} },
		"no cursors at all":                   func(r *reading) { r.cursors = nil },
		"the projects of a method in another": func(r *reading) { r.question = Question{`ListTasks" "{`, `"project":"p"}`} },
	} {
		if got, err := place(change); err != ErrDenied || got != "" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	mustDeny := func(name string, g *Guard) {
		t.Helper()
		if got, err := cursors.Mark(g, TaskFeed, question, "x"); err != ErrDenied || got != "" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	mustDeny("somebody without a project", within(t, office(), "ann", nil))
	mustDeny("no guard", nil)
	failAll(t, feedOffice(), 6, func(g Graph) error {
		got, err := cursors.Mark(within(t, g, "bob", nil), TaskFeed, question, "x")
		if err != nil && got != "" {
			t.Errorf("a cursor with an error: %q", got)
		}
		return err
	})
}

// Each list has the links that bring something into it, for a member of the project and for
// a Platform Admin, who sees all of them. One that goes and comes back starts it again.
func TestACursorKnowsWhatItsListIsMadeOf(t *testing.T) {
	cursors, question := newCursors(t, 1, "first"), Question{Method: "List"}
	full := func() *memory {
		store := feedOffice()
		store.join(ontology.Link{Kind: ontology.Includes, From: "p", To: "r"})
		for _, project := range projectIDs {
			store.join(ontology.Link{Kind: ontology.PartOf, From: project, To: "org"})
		}
		for _, who := range personIDs {
			store.join(ontology.Link{Kind: ontology.BelongsTo, From: who, To: "org"})
		}
		return store
	}
	all := []ontology.Kind{
		ontology.PlatformAdmin, ontology.ProjectAdmin, ontology.ProjectMember, ontology.Holds, ontology.Includes,
		ontology.Tracks, ontology.PartOf, ontology.BelongsTo, ontology.InList,
	}
	for _, c := range []struct {
		action Action
		who    string
		ends   []ontology.Kind // beside the person's own links
	}{
		{MemberRead, "cat", []ontology.Kind{ontology.ProjectAdmin, ontology.ProjectMember}},
		{MemberRead, "ann", []ontology.Kind{ontology.ProjectAdmin, ontology.ProjectMember}},
		{PersonRead, "cat", []ontology.Kind{ontology.ProjectAdmin, ontology.ProjectMember}},
		{PersonRead, "ann", []ontology.Kind{ontology.ProjectAdmin, ontology.ProjectMember, ontology.BelongsTo}},
		{ProjectRead, "cat", []ontology.Kind{ontology.PartOf}},
		{ProjectRead, "ann", []ontology.Kind{ontology.PartOf}},
		{RepositoryRead, "cat", []ontology.Kind{ontology.Includes}},
		{RepositoryRead, "ann", []ontology.Kind{ontology.Includes}},
		{TaskListRead, "cat", []ontology.Kind{ontology.Tracks}},
		{TaskListRead, "ann", []ontology.Kind{ontology.Tracks}},
		{TaskRead, "cat", []ontology.Kind{ontology.Tracks}},
		{TaskFeed, "cat", []ontology.Kind{ontology.Tracks}},
		{TaskHistory, "cat", []ontology.Kind{ontology.Tracks}},
		{CommentRead, "cat", []ontology.Kind{ontology.Tracks}},
		{ConnectionRead, "ann", []ontology.Kind{ontology.Holds}},
		{ConnectionRead, "cat", nil},
		{RightsRead, "ann", nil},
		{UsageRead, "ann", nil},
		{UsageRead, "cat", nil},
		{AuditRead, "ann", nil},
	} {
		mark, err := cursors.Mark(within(t, full(), c.who, nil), c.action, question, "7")
		if err != nil {
			t.Errorf("%s for %s: %v", c.action, c.who, err)
			continue
		}
		own := map[string]ontology.Kind{"ann": ontology.PlatformAdmin, "cat": ontology.ProjectMember}[c.who]
		for _, kind := range all {
			store := full()
			store.change(kind, func(l *ontology.Link) { l.Generation++ })
			_, err := cursors.Place(within(t, store, c.who, nil), c.action, question, mark)
			if want := slices.Contains(c.ends, kind) || kind == own; want != (err != nil) {
				t.Errorf("%s for %s, after another %s: %v", c.action, c.who, kind, err)
			}
		}
		// The store may give the links in any order.
		store := full()
		slices.Reverse(store.all)
		if _, err := cursors.Place(within(t, store, c.who, nil), c.action, question, mark); err != nil {
			t.Errorf("%s for %s, with the links in another order: %v", c.action, c.who, err)
		}
		// An item of a task tool that went counts for lists of items only.
		store = full()
		store.seen[c.who+" in p"]++
		_, err = cursors.Place(within(t, store, c.who, nil), c.action, question, mark)
		if want := asksTool(*mustBuiltin(t).row(c.action)); want != (err != nil) {
			t.Errorf("%s for %s, after an item went: %v", c.action, c.who, err)
		}
		if c.who == "ann" {
			failAll(t, full(), 4, func(g Graph) error {
				_, err := cursors.Place(within(t, g, c.who, nil), c.action, question, mark)
				return err
			})
		}
	}
	// A Platform Admin who is a member of p sees the tasks of p like any member. A list in
	// another project does not end that cursor.
	both := func() *memory {
		store := full()
		store.join(ontology.Link{Kind: ontology.ProjectMember, From: "ann", To: "p"})
		return store
	}
	mark, err := cursors.Mark(within(t, both(), "ann", nil), TaskFeed, question, "7")
	if err != nil {
		t.Fatal(err)
	}
	store := both()
	store.all = append(store.all, ontology.Link{Kind: ontology.Tracks, From: "q", To: "m", Since: start, Generation: 1})
	if _, err := cursors.Place(within(t, store, "ann", nil), TaskFeed, question, mark); err != nil {
		t.Errorf("a list in a project that is not theirs: %v", err)
	}
	// A new kind of list has to say what it is made of.
	for _, r := range mustBuiltin(t).rows {
		if _, ok := listed[r.on]; !ok && r.kind == reads && !slices.Contains([]Type{Usage, Audit, AccessKey}, r.on) {
			t.Errorf("a list of %s says nothing about its links", r.on)
		}
	}
}
