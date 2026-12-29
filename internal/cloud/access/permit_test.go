package access

import (
	"errors"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

func TestAPermitIsForOneThingAndDecidesAgain(t *testing.T) {
	store := office()
	var log []Entry
	g := within(t, store, "bob", &log)
	membership := func(who string) Resource { return must2(t)(MembershipResource(store, "p", who)) }
	cat := membership("cat")
	permit := func() Permit {
		t.Helper()
		store.err = nil
		got, err := g.Permit(MemberRemove, cat)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	good := permit()
	if err := good.Check(store, MemberRemove, cat); err != nil {
		t.Fatalf("a project admin: %v", err)
	}
	misused := permit()
	if err := misused.Check(store, MemberRemove, membership("bob")); err != ErrDenied {
		t.Errorf("another person: %v", err)
	}
	for name, err := range map[string]error{
		"a second time":              good.Check(store, MemberRemove, cat),
		"after it was used wrongly":  misused.Check(store, MemberRemove, cat),
		"another action":             permit().Check(store, MemberAdd, cat),
		"the role":                   permit().Check(store, ProjectAdminAppoint, must2(t)(AppointmentResource(store, "p", "cat"))),
		"no permit":                  Permit{}.Check(store, MemberRemove, cat),
		"an empty one for something": Permit{}.Check(store, "", Resource{}),
	} {
		if err != ErrDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	if none, err := g.Permit(MemberAdd, must2(t)(MembershipResource(store, "q", "cat"))); err != ErrDenied || none.policy != nil {
		t.Errorf("a foreign project: %v", err)
	}
	rule := func() string { return log[len(log)-1].Rule }
	// Between the question and the write: a change of rights, also one that was taken back.
	old := permit()
	store.revision++
	if err := old.Check(store, MemberRemove, cat); err != ErrDenied || rule() != "the permit is of older rights" {
		t.Errorf("an old revision: %v, %s", err, rule())
	}
	// A new key of the person.
	old = permit()
	store.join(ontology.Link{Kind: ontology.Holds, From: "bob", To: "account"})
	if err := old.Check(store, MemberRemove, cat); err != ErrDenied || rule() != "the permit is of another connection" {
		t.Errorf("another connection: %v, %s", err, rule())
	}
	// The same account again in the same millisecond, and the store has forgotten to
	// change the revision.
	old = permit()
	store.change(ontology.Holds, func(l *ontology.Link) { l.Generation++ })
	if err := old.Check(store, MemberRemove, cat); err != ErrDenied || rule() != "the permit is of another connection" {
		t.Errorf("a connection that was replaced at once: %v, %s", err, rule())
	}
	for _, at := range []string{"revision", "node bob"} {
		old = permit()
		store.err = map[string]error{at: errors.New("disk")}
		if err := old.Check(store, MemberRemove, cat); err != ErrDenied {
			t.Errorf("%s cannot be read: %v", at, err)
		}
		if _, err := g.Permit(MemberRemove, cat); err != ErrDenied {
			t.Errorf("a permit when %s cannot be read: %v", at, err)
		}
		g = within(t, store, "bob", &log) // the one before refuses everything from now on
	}
	// The role goes, and the store has forgotten to change the revision.
	old = permit()
	store.drop(ontology.ProjectAdmin)
	if err := old.Check(store, MemberRemove, cat); err != ErrDenied {
		t.Errorf("after the role was taken away: %v", err)
	}
}

// A permit names the link itself. The other repository of the project, and the same one
// after it went and came back, need another.
func TestAPermitNamesTheExactLink(t *testing.T) {
	store := office()
	store.join(ontology.Link{Kind: ontology.Includes, From: "p", To: "r"})
	store.join(ontology.Link{Kind: ontology.Includes, From: "p", To: "s"})
	store.join(ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"})
	store.join(ontology.Link{Kind: ontology.Holds, From: "ann", To: "account"})
	store.join(ontology.Link{Kind: ontology.PlatformAdmin, From: "bob", To: "org"})
	for _, c := range []struct {
		action Action
		kind   ontology.Kind
		build  func() (Resource, error)
	}{
		{RepositoryRemove, ontology.Includes, func() (Resource, error) { return ProjectRepositoryResource(store, "p", "r") }},
		{TaskListUnlink, ontology.Tracks, func() (Resource, error) { return ProjectListResource(store, "p", "l") }},
		{MemberRemove, ontology.ProjectMember, func() (Resource, error) { return MembershipResource(store, "p", "cat") }},
		{ProjectAdminRemove, ontology.ProjectAdmin, func() (Resource, error) { return AppointmentResource(store, "p", "bob") }},
		{PlatformAdminRevoke, ontology.PlatformAdmin, func() (Resource, error) { return RightsResource(store, "bob") }},
		{ConnectionRemove, ontology.Holds, func() (Resource, error) { return ConnectionResource(store, "ann", "account") }},
	} {
		before := must2(t)(c.build())
		if before.Link.value.Kind != c.kind || before.Link.value.Generation != 1 {
			t.Errorf("%s: the link is %+v", c.action, before.Link)
		}
		ask := func() Permit {
			t.Helper()
			permit, err := within(t, store, "ann", nil).Permit(c.action, before)
			if err != nil {
				t.Fatalf("%s: %v", c.action, err)
			}
			return permit
		}
		if err := ask().Check(store, c.action, must2(t)(c.build())); err != nil {
			t.Errorf("%s: %v", c.action, err)
		}
		// Ended and made again at once, in a store that forgets to change the revision.
		permit := ask()
		store.change(c.kind, func(l *ontology.Link) { l.Generation++ })
		if err := permit.Check(store, c.action, must2(t)(c.build())); err != ErrDenied {
			t.Errorf("%s of the next link: %v", c.action, err)
		}
	}
	first, second := must2(t)(ProjectRepositoryResource(store, "p", "r")), must2(t)(ProjectRepositoryResource(store, "p", "s"))
	permit, err := within(t, store, "bob", nil).Permit(RepositoryRemove, first)
	if err != nil || permit.Check(store, RepositoryRemove, second) != ErrDenied {
		t.Errorf("a permit for one repository removes another: %v", err)
	}
	// To add is a permit for the pair, which has no link yet.
	add := must2(t)(ProjectRepositoryResource(store, "q", "r"))
	if want := (ontology.Link{Kind: ontology.Includes, From: "q", To: "r"}); add.Link != Known(want) {
		t.Errorf("a pair that is not linked: %+v", add.Link)
	}
	if NewProjectResource("a").same(NewProjectResource("b")) {
		t.Error("a permit for one new project makes another")
	}
}

// Every fact of a resource counts when a permit is checked.
func TestAPermitComparesEveryFact(t *testing.T) {
	full := func() Resource {
		return Resource{
			Type: Task, ID: "t", Owner: Known("cat"), Projects: Known([]string{"p"}), Time: Known[int64](1),
			Link: Known(ontology.Link{Generation: 1}), Item: Known(item("p", Task, "n", "")),
		}
	}
	if !full().same(full()) {
		t.Error("the same resource is not the same")
	}
	for name, change := range map[string]func(*Resource){
		"the type":                   func(r *Resource) { r.Type = Comment },
		"the id":                     func(r *Resource) { r.ID = "u" },
		"the owner":                  func(r *Resource) { r.Owner = Known("bob") },
		"the projects":               func(r *Resource) { r.Projects = Known([]string{"q"}) },
		"whether projects are known": func(r *Resource) { r.Projects.known = false },
		"the time":                   func(r *Resource) { r.Time = Known[int64](2) },
		"the link":                   func(r *Resource) { r.Link = Known(ontology.Link{Generation: 2}) },
		"the item":                   func(r *Resource) { r.Item = Known(item("p", Task, "n", "1")) },
	} {
		other := full()
		change(&other)
		if other.same(full()) {
			t.Errorf("%s does not count", name)
		}
	}
	// The order in which the store gives the links does not.
	store := office()
	store.join(ontology.Link{Kind: ontology.Includes, From: "p", To: "r"})
	store.join(ontology.Link{Kind: ontology.Includes, From: "q", To: "r"})
	before := must2(t)(RepositoryResource(store, "r"))
	slices.Reverse(store.all)
	if !before.same(must2(t)(RepositoryResource(store, "r"))) {
		t.Error("the same links in another order make another resource")
	}
}

// failsAt is a store whose reads work until one of them fails.
type failsAt struct {
	*memory
	left int
}

func (f *failsAt) fail() error {
	if f.left--; f.left == 0 {
		return errors.New("disk")
	}
	return nil
}

func (f *failsAt) Node(id string) (ontology.Node, bool, error) {
	n, ok, _ := f.memory.Node(id)
	return n, ok, f.fail()
}

func (f *failsAt) LinksFrom(id string) ([]ontology.Link, error) {
	links, _ := f.memory.LinksFrom(id)
	return links, f.fail()
}

func (f *failsAt) LinksTo(id string) ([]ontology.Link, error) {
	links, _ := f.memory.LinksTo(id)
	return links, f.fail()
}

func (f *failsAt) Revision() (int64, error) { return f.revision, f.fail() }

func (f *failsAt) Seen(person, project string) (int64, error) {
	n, _ := f.memory.Seen(person, project)
	return n, f.fail()
}

// failAll does something once without a failure, and then once for each read of the store,
// with that one failing. Each time it must be refused.
func failAll(t *testing.T, store *memory, least int, do func(Graph) error) {
	t.Helper()
	count := &failsAt{store, 1000}
	if err := do(count); err != nil || 1000-count.left < least {
		t.Fatalf("%d reads, %v", 1000-count.left, err)
	}
	for n := 1; n <= 1000-count.left; n++ {
		if err := do(&failsAt{store, n}); err == nil {
			t.Errorf("read %d of %d fails, and nobody notices", n, 1000-count.left)
		}
	}
}

// Whichever read fails, there is no permit and no change.
func TestAnyReadThatFailsStopsAPermit(t *testing.T) {
	store := office()
	cat := must2(t)(MembershipResource(store, "p", "cat"))
	failAll(t, store, 8, func(g Graph) error {
		permit, err := within(t, g, "bob", nil).Permit(MemberRemove, cat)
		if err != nil {
			return err
		}
		return permit.Check(g, MemberRemove, cat)
	})
}
