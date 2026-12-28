package access

import (
	"encoding/json"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// An admin ends every sign-in that somebody has. The person stays, and can sign in again.
// The node is stored and read back before each question.
func TestEndedSignInsHaveNothing(t *testing.T) {
	store := office()
	ask := func(ended string, signedIn int64) error {
		stored, err := json.Marshal(person("cat", "access_ended", ended))
		if err != nil {
			t.Fatal(err)
		}
		var back ontology.Node
		if err := json.Unmarshal(stored, &back); err != nil {
			t.Fatal(err)
		}
		store.put(back)
		var log []Entry
		g := mustBuiltin(t).Within(store, Session{"cat", signedIn, Web}, writesTo(&log))
		_, err = Open(g, UsageRead, usage("cat", 1))
		if err != nil && log[0].Rule != "the sign-in was ended" {
			t.Errorf("the audit has %+v", log)
		}
		if g.Filter(UsageRead).Terms().nothing() != (err != nil) {
			t.Error("the filter says something else")
		}
		return err
	}
	for _, c := range []struct {
		ended    string
		signedIn int64
		want     error
	}{
		{"1800000000100", start + 99, ErrDenied}, {"1800000000100", start + 100, ErrDenied}, {"1800000000100", start + 101, nil},
		{"1000000000000", start, nil}, {"soon", start + 101, ErrDenied}, {"", start + 101, ErrDenied},
		{"1800000000", start + 101, ErrDenied}, // in seconds, it would lie in 1970 and end nothing
	} {
		if err := ask(c.ended, c.signedIn); err != c.want {
			t.Errorf("ended at %q, signed in at %d: %v", c.ended, c.signedIn, err)
		}
	}
}

// Somebody whose name and address were purged can still be stored, and has nothing.
func TestAPurgedPersonHasNothing(t *testing.T) {
	store := office()
	gone := person("cat", "removed", "x")
	delete(gone.Attrs, "email")
	store.put(gone)
	if _, err := Open(within(t, store, "cat", nil), UsageRead, usage("cat", 1)); err != ErrDenied {
		t.Errorf("a purged person: %v", err)
	}
}

// taskOffice has the list l in project p too, with the task t, and an account of cat.
func taskOffice() *memory {
	store := office()
	store.join(ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"})
	store.join(ontology.Link{Kind: ontology.Holds, From: "cat", To: "account"})
	return store
}

// The whole way for a task: in the project, and the tool has just given that very item to
// the key that the person has now. The next answer needs the tool again.
func TestATaskNeedsOnesOwnAccessToIt(t *testing.T) {
	store := office()
	store.join(ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"})
	for _, who := range personIDs {
		store.put(ontology.Node{ID: "a-" + who, Kind: ontology.Account, Attrs: map[string]string{"tool": "tool", "native_id": who}})
		store.join(ontology.Link{Kind: ontology.Holds, From: who, To: "a-" + who, Generation: 3})
	}
	task := must2(t)(TaskResource(store, "t"))
	text, note, old := item("p", Task, "n-t", ""), item("p", Comment, "c", ""), item("p", Task, "n-t", "v")
	if task.Item != Known(text) {
		t.Fatalf("the task is %+v", task.Item)
	}
	gives := func(who string, generation int64, items ...Item) Given {
		given := Given{"a-" + who, generation, map[Item]bool{}}
		for _, item := range items {
			given.Items[item] = true
		}
		return given
	}
	comment := CommentResource(task, "c", "bob")
	for _, c := range []struct {
		name, person string
		action       Action
		res          Resource
		given        Given
		want         error
	}{
		{"a member with access", "cat", TaskRead, task, gives("cat", 3, text), nil},
		{"the next answer, where the tool was not asked", "cat", TaskRead, task, Given{}, ErrDenied},
		{"what the tool gave to another person", "cat", TaskRead, task, gives("bob", 3, text), ErrDenied},
		{"what the tool gave to an earlier key", "cat", TaskRead, task, gives("cat", 2, text), ErrDenied},
		{"a platform admin with access, who is not in the project", "ann", TaskRead, task, gives("ann", 3, text), ErrDenied},
		{"a project admin without access", "bob", TaskRead, task, gives("bob", 3), ErrDenied},
		{"a project admin with access", "bob", TaskRead, task, gives("bob", 3, text), nil},
		{"a comment that the tool did not give", "cat", CommentRead, comment, gives("cat", 3, text), ErrDenied},
		{"a comment that it gave", "cat", CommentRead, comment, gives("cat", 3, text, note), nil},
		{"a task with the id of the comment", "cat", CommentRead, comment, gives("cat", 3, item("p", Task, "c", "")), ErrDenied},
		{"an older version that it did not give", "cat", TaskHistory, VersionResource(task, "v"), gives("cat", 3, text), ErrDenied},
		{"an older version that it gave", "cat", TaskHistory, VersionResource(task, "v"), gives("cat", 3, old), nil},
		{"that version of the comment", "cat", TaskHistory, VersionResource(comment, "v"), gives("cat", 3, old), ErrDenied},
		{"a version without an id", "cat", TaskHistory, VersionResource(task, ""), gives("cat", 3, text), ErrDenied},
	} {
		g := within(t, store, c.person, nil, c.given)
		if got, err := Open(g, c.action, Seal("text", c.res)); err != c.want || (got == "text") != (c.want == nil) {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
		if g.Filter(c.action).Terms().Matches(c.res) != (c.want == nil) {
			t.Errorf("%s: the filter says something else", c.name)
		}
	}
	// Each part of its name makes it another item.
	for name, change := range map[string]func(*Item){
		"tool": func(i *Item) { i.Tool = "x" }, "workspace": func(i *Item) { i.Workspace = "x" }, "project": func(i *Item) { i.Project = "q" },
		"list": func(i *Item) { i.List = "m" }, "generation": func(i *Item) { i.Generation = 2 }, "kind": func(i *Item) { i.Kind = Comment },
		"id": func(i *Item) { i.ID = "x" }, "version": func(i *Item) { i.Version = "x" },
	} {
		other := text
		change(&other)
		if _, err := Open(within(t, store, "cat", nil, gives("cat", 3, other)), TaskRead, Seal("text", task)); err != ErrDenied {
			t.Errorf("an item with another %s opens the task: %v", name, err)
		}
	}
	// The list goes and comes back. What the tool gave before is of another list.
	store.change(ontology.Tracks, func(l *ontology.Link) { l.Generation++ })
	if again := must2(t)(TaskResource(store, "t")); again.Item == task.Item {
		t.Error("a list that was linked again has the items from before")
	}
	store.change(ontology.Tracks, func(l *ontology.Link) { l.Generation-- })
	// A write takes what the tool gave along to its own transaction, once.
	permit, err := within(t, store, "cat", nil, gives("cat", 3, text)).Permit(TaskChange, task)
	if err != nil || permit.Check(store, TaskChange, task) != nil || permit.Check(store, TaskChange, task) != ErrDenied {
		t.Errorf("a change: %v", err)
	}
}

// Where the graph says too little or two things at once, nobody gets the thing.
func TestAGraphThatContradictsItselfAllowsNothing(t *testing.T) {
	// The store's index and the ontology both refuse these links, so they go in without them.
	twice := func(l ontology.Link) *memory {
		store := taskOffice()
		l.Since, l.Generation = start, 2
		store.all = append(store.all, l)
		return store
	}
	inTwo := twice(ontology.Link{Kind: ontology.Tracks, From: "q", To: "l"})
	list := must2(t)(TaskListResource(inTwo, "l"))
	task := must2(t)(TaskResource(inTwo, "t"))
	if list.Projects.known || task.Projects.known || task.Item.known {
		t.Errorf("a list in two projects: %+v, %+v", list, task)
	}
	if _, err := Open(within(t, inTwo, "ann", nil), TaskListRead, Seal("name", list)); err != ErrDenied {
		t.Errorf("a list in two projects, to a platform admin: %v", err)
	}
	if res := must2(t)(TaskResource(twice(ontology.Link{Kind: ontology.InList, From: "t", To: "m"}), "t")); res.Projects.known || res.Type != Task {
		t.Errorf("a task in two lists: %+v", res)
	}
	if res := must2(t)(MembershipResource(twice(ontology.Link{Kind: ontology.ProjectMember, From: "cat", To: "p"}), "p", "cat")); res.Link.known {
		t.Errorf("two links at once: %+v", res)
	}
	if res := must2(t)(TaskResource(taskOffice(), "lost")); res.Projects.known {
		t.Errorf("a task without a list: %+v", res)
	}
	store := taskOffice()
	store.drop(ontology.Tracks)
	if res := must2(t)(TaskResource(store, "t")); res.Item.known || len(res.Projects.value) != 0 {
		t.Errorf("a list without a project: %+v", res)
	}
	// A task that the tool does not have yet has no id there, and an answer without an id is
	// no answer about it.
	store = taskOffice()
	store.put(ontology.Node{ID: "t", Kind: ontology.Task, Attrs: map[string]string{"title": "T"}})
	draft := must2(t)(TaskResource(store, "t"))
	g := within(t, store, "cat", nil, Given{"account", 1, map[Item]bool{draft.Item.value: true}})
	if _, err := Open(g, TaskRead, Seal("text", draft)); err != ErrDenied {
		t.Errorf("a task without an id at the tool: %v", err)
	}
	// Links without a generation, or with a time in seconds, give no rights.
	for name, change := range map[string]func(*ontology.Link){
		"no generation": func(l *ontology.Link) { l.Generation = 0 },
		"seconds":       func(l *ontology.Link) { l.Since /= 1000 },
	} {
		store := office()
		store.change(ontology.ProjectMember, change)
		if _, err := Open(within(t, store, "cat", nil), UsageRead, usage("cat", 9)); err != ErrDenied {
			t.Errorf("%s: %v", name, err)
		}
		if res, err := MembershipResource(store, "p", "cat"); err == nil || res.Link.known {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}

// Only a person keeps the platform going, not something else that has the link.
func TestOnlyAPersonIsAnotherPlatformAdmin(t *testing.T) {
	store := office()
	store.all = append(store.all, ontology.Link{Kind: ontology.PlatformAdmin, From: "p", To: "org", Since: start, Generation: 1})
	if last, err := isLastPlatformAdmin(store, "ann"); err != nil || !last {
		t.Errorf("a project counts as an admin: %v, %v", last, err)
	}
	store.join(ontology.Link{Kind: ontology.PlatformAdmin, From: "bob", To: "org"})
	if last, err := isLastPlatformAdmin(store, "ann"); err != nil || last {
		t.Errorf("another admin does not count: %v, %v", last, err)
	}
}

// Whichever read fails, no resource comes without an error.
func TestAResourceNeedsEveryRead(t *testing.T) {
	store := taskOffice()
	store.join(ontology.Link{Kind: ontology.Includes, From: "p", To: "r"})
	for name, c := range map[string]struct {
		least int
		build func(Graph) (Resource, error)
	}{
		"person":             {1, func(g Graph) (Resource, error) { return PersonResource(g, "cat") }},
		"membership":         {1, func(g Graph) (Resource, error) { return MembershipResource(g, "p", "cat") }},
		"appointment":        {1, func(g Graph) (Resource, error) { return AppointmentResource(g, "p", "cat") }},
		"repository":         {1, func(g Graph) (Resource, error) { return RepositoryResource(g, "r") }},
		"project repository": {1, func(g Graph) (Resource, error) { return ProjectRepositoryResource(g, "p", "r") }},
		"project list":       {1, func(g Graph) (Resource, error) { return ProjectListResource(g, "p", "l") }},
		"list":               {1, func(g Graph) (Resource, error) { return TaskListResource(g, "l") }},
		"task":               {5, func(g Graph) (Resource, error) { return TaskResource(g, "t") }},
		"connection":         {1, func(g Graph) (Resource, error) { return ConnectionResource(g, "cat", "account") }},
		"rights":             {1, func(g Graph) (Resource, error) { return RightsResource(g, "ann") }},
	} {
		t.Run(name, func(t *testing.T) {
			failAll(t, store, c.least, func(g Graph) error {
				res, err := c.build(g)
				if err != nil && res.Projects.known && res.Link.known {
					t.Errorf("a resource with an error: %+v", res)
				}
				return err
			})
		})
	}
}
