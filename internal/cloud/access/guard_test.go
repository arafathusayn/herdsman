package access

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// office is a small organisation: ann runs the platform, bob runs project p since 5, and
// cat is a member of p.
func office() *memory {
	w := &world{platformAdmin: [3]bool{true}, role: [3][2]int{{}, {isAdmin}, {isMember}}}
	return w.store()
}

func within(t testing.TB, g Graph, person string, log *[]Entry, given ...Given) *Guard {
	return mustBuiltin(t).Within(g, Session{person, 100, Web}, func(e Entry) {
		if log != nil {
			*log = append(*log, e)
		}
	}, given...)
}

func usage(person string, at int64) Sealed[string] {
	return Seal("secret of "+person, UsageResource("u-"+person, person, []string{"p"}, at))
}

// What does not exist and what one may not have give the same answer, to the letter.
func TestARefusalTellsNothing(t *testing.T) {
	var log []Entry
	g := within(t, office(), "cat", &log)
	missing, errMissing := Open(g, UsageRead, Sealed[string]{})
	foreign, errForeign := Open(g, UsageRead, usage("bob", 9))
	if missing != foreign || errMissing != errForeign || errForeign != ErrDenied {
		t.Errorf("missing: %q, %v; foreign: %q, %v", missing, errMissing, foreign, errForeign)
	}
	if strings.Contains(ErrDenied.Error(), "bob") || len(log) != 2 || log[1].Rule != "no rule allows it" || log[1].ID != "u-bob" || log[1].Person != "cat" {
		t.Errorf("the audit has %+v", log)
	}
	if _, err := Open(mustBuiltin(t).Within(office(), Session{"cat", 100, Web}, nil), UsageRead, usage("bob", 9)); err != ErrDenied {
		t.Errorf("without an audit: %v", err)
	}
	if own, err := Open(g, UsageRead, usage("cat", 9)); own != "secret of cat" || err != nil {
		t.Errorf("own usage: %q, %v", own, err)
	}
}

func TestAListHasOnlyWhatOneMayRead(t *testing.T) {
	rows := []Sealed[string]{usage("cat", 4), usage("bob", 4), {}, usage("cat", 5), usage("ann", 5)}
	for person, want := range map[string][]string{
		"ann": {"secret of cat", "secret of bob", "secret of cat", "secret of ann"},
		"bob": {"secret of bob", "secret of cat", "secret of ann"}, // the first is older than the role
		"cat": {"secret of cat", "secret of cat"},
		"":    {},
		"dan": {},
	} {
		if got := OpenAll(within(t, office(), person, nil), UsageRead, rows); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", person, got, want)
		}
	}
}

// Sealed data does not get out by printing, encoding or copying.
func TestSealedDataStaysClosed(t *testing.T) {
	s := usage("bob", 1)
	inside := struct{ hidden Sealed[string] }{s}
	for _, text := range []string{fmt.Sprint(s), fmt.Sprintf("%+v", s), fmt.Sprintf("%#v", s), fmt.Sprintf("%s %v", &s, []any{s}), fmt.Sprintf("%+v", inside), fmt.Sprintf("%#v", inside)} {
		if strings.Contains(text, "secret") {
			t.Errorf("printed: %s", text)
		}
	}
	if fmt.Sprint(s) != "sealed" {
		t.Errorf("printed: %v", s)
	}
	if out, err := json.Marshal(s); err == nil {
		t.Errorf("encoded: %s", out)
	}
}

func TestAPermitIsForOneThingAndDecidesAgain(t *testing.T) {
	store := office()
	var log []Entry
	g := within(t, store, "bob", &log)
	cat := MembershipResource("p", "cat")
	permit := func() Permit {
		t.Helper()
		store.err = nil
		got, err := g.Permit(MemberAdd, cat)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	good := permit()
	if err := good.Check(store, MemberAdd, Membership, cat.ID); err != nil {
		t.Fatalf("a project admin: %v", err)
	}
	for name, err := range map[string]error{
		"a second time":  good.Check(store, MemberAdd, Membership, cat.ID),
		"another action": permit().Check(store, MemberRemove, Membership, cat.ID),
		"another type":   permit().Check(store, MemberAdd, Person, cat.ID),
		"the role":       permit().Check(store, ProjectAdminAppoint, Appointment, cat.ID),
		"another person": permit().Check(store, MemberAdd, Membership, "p/bob"),
		"no permit":      Permit{}.Check(store, MemberAdd, Membership, cat.ID),
		"an empty one":   Permit{}.Check(store, "", "", ""),
	} {
		if err != ErrDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	if none, err := g.Permit(MemberAdd, MembershipResource("q", "cat")); err != ErrDenied || none.policy != nil {
		t.Errorf("a foreign project: %v", err)
	}
	// Between the question and the write: a change of rights, also one that was taken back.
	old := permit()
	store.revision++
	if err := old.Check(store, MemberAdd, Membership, cat.ID); err != ErrDenied || log[len(log)-1].Rule != "the permit is of older rights" {
		t.Errorf("an old revision: %v, %+v", err, log[len(log)-1])
	}
	// A new key of the person.
	old = permit()
	store.all = append(store.all, ontology.Link{Kind: ontology.Holds, From: "bob", To: "account", Since: 1})
	if err := old.Check(store, MemberAdd, Membership, cat.ID); err != ErrDenied || log[len(log)-1].Rule != "the permit is of another connection" {
		t.Errorf("another connection: %v, %+v", err, log[len(log)-1])
	}
	for _, at := range []string{"revision", "node bob"} {
		old = permit()
		store.err = map[string]error{at: errors.New("disk")}
		if err := old.Check(store, MemberAdd, Membership, cat.ID); err != ErrDenied {
			t.Errorf("%s cannot be read: %v", at, err)
		}
		if _, err := g.Permit(MemberAdd, cat); err != ErrDenied {
			t.Errorf("a permit when %s cannot be read: %v", at, err)
		}
	}
	// The role goes, and the store has forgotten to change the revision.
	old = permit()
	store.all = slices.DeleteFunc(store.all, func(l ontology.Link) bool { return l.Kind == ontology.ProjectAdmin })
	if err := old.Check(store, MemberAdd, Membership, cat.ID); err != ErrDenied {
		t.Errorf("after the role was taken away: %v", err)
	}
}

func TestSomebodyWhoIsRemovedHasNothingAtOnce(t *testing.T) {
	store := office()
	g := within(t, store, "bob", nil)
	if _, err := Open(g, UsageRead, usage("bob", 1)); err != nil {
		t.Fatal(err)
	}
	store.nodes["bob"] = ontology.Node{ID: "bob", Kind: ontology.Person, Attrs: map[string]string{"removed": ""}}
	if _, err := Open(g, UsageRead, usage("bob", 1)); err != ErrDenied {
		t.Errorf("the same guard: %v", err)
	}
	if !g.Filter(UsageRead).Terms().nothing() {
		t.Error("the filter lets rows through")
	}
	// Another kind of thing with the id of a person is no person.
	store.nodes["bob"] = ontology.Node{ID: "bob", Kind: ontology.Project}
	if _, err := Open(g, UsageRead, usage("bob", 1)); err != ErrDenied {
		t.Errorf("a project that asks: %v", err)
	}
}

func TestNothingWorksAfterTheEnd(t *testing.T) {
	g := within(t, office(), "ann", nil)
	total := SealTotal(3, g.Filter(UsageTotal))
	g.End()
	_, errOpen := Open(g, UsageRead, usage("cat", 9))
	_, errTotal := OpenTotal(g, UsageTotal, total)
	_, errNil := Open(nil, UsageRead, usage("cat", 9))
	_, errNilTotal := OpenTotal(nil, UsageTotal, total)
	var gone *Guard
	for name, err := range map[string]error{"open": errOpen, "total": errTotal, "no guard": errNil, "a total without a guard": errNilTotal} {
		if err != ErrDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !g.Filter(UsageRead).Terms().nothing() || !gone.Filter(UsageRead).Terms().nothing() {
		t.Error("a filter lets rows through")
	}
}

// A total is opened only by the guard that made its filter, for the same action, while the
// rights are the same.
func TestATotalNeedsItsOwnFilter(t *testing.T) {
	store := office()
	var log []Entry
	bob, cat := within(t, store, "bob", &log), within(t, store, "cat", nil)
	own := SealTotal(3, bob.Filter(UsageTotal))
	if got, err := OpenTotal(bob, UsageTotal, own); got != 3 || err != nil {
		t.Fatalf("%d, %v", got, err)
	}
	if terms := bob.Filter(UsageTotal).Terms(); terms.All || terms.Owner != "bob" || len(terms.Projects) != 1 || terms.Projects["p"] != since {
		t.Errorf("bob's terms: %+v", terms)
	}
	_, other := OpenTotal(cat, UsageTotal, own)
	_, action := OpenTotal(bob, UsageRead, own)
	_, row := OpenTotal(bob, UsageRead, usage("bob", 1))
	_, reverse := Open(bob, UsageTotal, SealTotal("3", bob.Filter(UsageTotal)))
	_, empty := OpenTotal(cat, AuditRead, SealTotal(0, cat.Filter(AuditRead)))
	store.all = slices.DeleteFunc(store.all, func(l ontology.Link) bool { return l.Kind == ontology.ProjectAdmin })
	_, late := OpenTotal(bob, UsageTotal, own)
	for name, err := range map[string]error{"another person": other, "another action": action, "a row": row, "a total as a row": reverse, "nothing to count": empty, "a role that is gone": late} {
		if err != ErrDenied {
			t.Errorf("%s: %v", name, err)
		}
	}
	if last := log[len(log)-1]; last.Allow || last.Action != UsageTotal {
		t.Errorf("the audit has %+v", last)
	}
}

// Everything that cannot be read is a no, with a reason for the audit.
func TestAStoreThatFailsAllowsNothing(t *testing.T) {
	broken := errors.New("disk")
	for at, want := range map[string]string{
		"node ann": "the person could not be read",
		"from ann": "the person could not be read",
		"to org":   "the platform admins could not be read",
		"node bob": "the platform admins could not be read",
	} {
		store := office()
		store.all = append(store.all, ontology.Link{Kind: ontology.PlatformAdmin, From: "bob", To: "org"})
		store.err = map[string]error{at: broken}
		var log []Entry
		_, err := within(t, store, "ann", &log).Permit(PlatformAdminRevoke, OwnedResource(Rights, "ann", "ann"))
		if err != ErrDenied || len(log) != 1 || log[0].Rule != want {
			t.Errorf("%s: %v, %+v", at, err, log)
		}
		if strings.HasSuffix(at, "ann") && !within(t, store, "ann", nil).Filter(UsageRead).Terms().nothing() {
			t.Errorf("%s: a filter lets rows through", at)
		}
	}
	// The link of the target is read a second time, to see whether they are an admin.
	store := office()
	store.err = map[string]error{"from bob": broken}
	if _, err := within(t, store, "ann", nil).Permit(PlatformAdminRevoke, OwnedResource(Rights, "bob", "bob")); err != ErrDenied {
		t.Errorf("the target could not be read: %v", err)
	}
	for name, build := range map[string]func(Graph) (Resource, error){
		"from x": func(g Graph) (Resource, error) { return PersonResource(g, "x") },
		"to x":   func(g Graph) (Resource, error) { return RepositoryResource(g, "x") },
		"to l":   func(g Graph) (Resource, error) { return TaskResource(g, "t") },
		"from t": func(g Graph) (Resource, error) { return TaskResource(g, "t") },
	} {
		store := office()
		store.err = map[string]error{name: broken}
		if res, err := build(store); err == nil || res.Projects.known {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
	for name, build := range map[string]func(Graph) (Resource, error){
		"without a list": func(g Graph) (Resource, error) { return TaskResource(g, "lost") },
		"in two lists":   func(g Graph) (Resource, error) { return TaskResource(g, "both") },
	} {
		store := office()
		store.all = append(store.all, ontology.Link{Kind: ontology.InList, From: "both", To: "l"}, ontology.Link{Kind: ontology.InList, From: "both", To: "m"})
		if res, err := build(store); err != nil || res.Projects.known || res.Type != Task {
			t.Errorf("a task %s: %+v, %v", name, res, err)
		}
	}
	for _, at := range []string{"node cat", "to r"} {
		store := office()
		store.err = map[string]error{at: broken}
		if projects, err := ProjectsOfWork(store, "cat", "r", 9); err == nil || projects != nil {
			t.Errorf("%s: %v, %v", at, projects, err)
		}
	}
}

// The reasons, which only the audit and Platform Admins see.
func TestEveryDecisionNamesItsRule(t *testing.T) {
	store := office()
	store.nodes["dan"] = ontology.Node{ID: "dan", Kind: ontology.Person, Attrs: map[string]string{"removed": "x"}}
	record := UsageResource("u", "cat", []string{"p"}, 9)
	ann := within(t, store, "ann", nil)
	for _, c := range []struct {
		person string
		action Action
		res    Resource
		ch     Channel
		want   Decision
	}{
		{"ann", UsageRead, record, Web, Decision{true, "platform admin"}},
		{"bob", UsageRead, record, MCP, Decision{true, "project admin"}},
		{"cat", UsageRead, record, Web, Decision{true, "own data"}},
		{"cat", ProjectRead, ProjectResource("p"), Web, Decision{true, "project member"}},
		{"bob", UsageRead, UsageResource("u", "cat", []string{"p"}, 4), Web, Decision{false, "older than the role"}},
		{"bob", UsageRead, UsageResource("u", "cat", nil, 9), Web, Decision{false, "no rule allows it"}},
		{"dan", UsageRead, record, Web, Decision{false, "removed"}},
		{"eve", UsageRead, record, Web, Decision{false, "not signed in"}},
		{"cat", UsageRead, record, UsageToken, Decision{false, "not over this channel"}},
		{"ann", AccessKeyRead, Resource{Type: AccessKey}, Web, Decision{false, "never"}},
		{"ann", "audit.see", Resource{Type: Audit}, Web, Decision{false, "unknown action"}},
		{"ann", UsageRead, ProjectResource("p"), Web, Decision{false, "not a usage"}},
		{"ann", UsageRead, Resource{Type: Usage, Owner: Known("cat"), Projects: Known([]string{})}, Web, Decision{false, "its time is not known"}},
		{"cat", TaskRead, Resource{Type: Task, Projects: Known([]string{"p"}), Item: Known("t")}, Web, Decision{false, "no own access to the item"}},
		{"ann", TaskRead, Resource{Type: Task, Projects: Known([]string{"p"}), Item: Known("t")}, Web, Decision{false, "no rule allows it"}},
		{"ann", PlatformAdminRevoke, OwnedResource(Rights, "ann", "ann"), Web, Decision{false, "the-last-platform-admin-stays"}},
	} {
		if got, err := ann.Explain(c.person, c.action, c.res, c.ch); err != nil || got != c.want {
			t.Errorf("%s %s: %+v, %v, want %+v", c.person, c.action, got, err, c.want)
		}
	}
	// A rule can tell something about the thing, so others do not get it, even about themselves.
	for _, person := range []string{"bob", "cat"} {
		if got, err := within(t, store, person, nil).Explain(person, UsageRead, record, Web); err != ErrDenied || got != (Decision{}) {
			t.Errorf("%s got an explanation: %+v, %v", person, got, err)
		}
	}
}

// Rows of any age pass where the role is not asked for its age.
func TestTheOldestRowPasses(t *testing.T) {
	terms := Terms{Projects: map[string]int64{"p": anyTime}}
	if !terms.Matches(Resource{Projects: Known([]string{"p"}), Time: Known[int64](math.MinInt64)}) {
		t.Error("it does not")
	}
}

// An admin ends every sign-in that somebody has. The person stays, and can sign in again.
func TestEndedSignInsHaveNothing(t *testing.T) {
	store := office()
	ask := func(ended string, signedIn int64) error {
		store.nodes["cat"] = ontology.Node{ID: "cat", Kind: ontology.Person, Attrs: map[string]string{"access_ended": ended}}
		var log []Entry
		g := mustBuiltin(t).Within(store, Session{"cat", signedIn, Web}, func(e Entry) { log = append(log, e) })
		_, err := Open(g, UsageRead, usage("cat", 1))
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
	}{{"100", 99, ErrDenied}, {"100", 100, ErrDenied}, {"100", 101, nil}, {"soon", 101, ErrDenied}, {"", 101, ErrDenied}} {
		if err := ask(c.ended, c.signedIn); err != c.want {
			t.Errorf("ended at %q, signed in at %d: %v", c.ended, c.signedIn, err)
		}
	}
}

// The whole way for a task: in the project, and the tool has just given that very item to
// the key that the person has now. The next answer needs the tool again.
func TestATaskNeedsOnesOwnAccessToIt(t *testing.T) {
	store := office()
	store.all = append(store.all, ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"})
	for _, who := range personIDs {
		store.all = append(store.all, ontology.Link{Kind: ontology.Holds, From: who, To: "a-" + who, Since: 3})
	}
	task, err := TaskResource(store, "t")
	if err != nil {
		t.Fatal(err)
	}
	gives := func(who string, connected int64, items ...string) Given {
		given := Given{"a-" + who, connected, map[string]bool{}}
		for _, item := range items {
			given.Items[item] = true
		}
		return given
	}
	for _, c := range []struct {
		name, person string
		action       Action
		res          Resource
		given        Given
		want         error
	}{
		{"a member with access", "cat", TaskRead, task, gives("cat", 3, "t"), nil},
		{"the next answer, where the tool was not asked", "cat", TaskRead, task, Given{}, ErrDenied},
		{"what the tool gave to another person", "cat", TaskRead, task, gives("bob", 3, "t"), ErrDenied},
		{"what the tool gave to an earlier key", "cat", TaskRead, task, gives("cat", 2, "t"), ErrDenied},
		{"a platform admin with access, who is not in the project", "ann", TaskRead, task, gives("ann", 3, "t"), ErrDenied},
		{"a project admin without access", "bob", TaskRead, task, gives("bob", 3), ErrDenied},
		{"a project admin with access", "bob", TaskRead, task, gives("bob", 3, "t"), nil},
		{"a comment that the tool did not give", "cat", CommentRead, CommentResource(task, "c", "bob"), gives("cat", 3, "t"), ErrDenied},
		{"a comment that it gave", "cat", CommentRead, CommentResource(task, "c", "bob"), gives("cat", 3, "t", "c"), nil},
		{"an older version that it did not give", "cat", TaskHistory, VersionResource(task, "v"), gives("cat", 3, "t"), ErrDenied},
		{"an older version that it gave", "cat", TaskHistory, VersionResource(task, "v"), gives("cat", 3, "v"), nil},
	} {
		g := within(t, store, c.person, nil, c.given)
		if text, err := Open(g, c.action, Seal("text", c.res)); err != c.want || (text == "text") != (c.want == nil) {
			t.Errorf("%s: %q, %v", c.name, text, err)
		}
		if g.Filter(c.action).Terms().Matches(c.res) != (c.want == nil) {
			t.Errorf("%s: the filter says something else", c.name)
		}
	}
	// A write takes what the tool gave along to its own transaction, once.
	permit, err := within(t, store, "cat", nil, gives("cat", 3, "t")).Permit(TaskChange, task)
	if err != nil || permit.Check(store, TaskChange, Task, "t") != nil || permit.Check(store, TaskChange, Task, "t") != ErrDenied {
		t.Errorf("a change: %v", err)
	}
}

// Work counts for a project from the day that it has both the person and the repository.
func TestWorkFromBeforeTheRepositoryStaysPrivate(t *testing.T) {
	store := office()
	store.all = append(store.all, ontology.Link{Kind: ontology.Includes, From: "p", To: "r", Since: 7}, ontology.Link{Kind: ontology.About, From: "p", To: "r"})
	for at, want := range map[int64]int{6: 0, 7: 1} {
		if projects, err := ProjectsOfWork(store, "cat", "r", at); err != nil || len(projects) != want {
			t.Errorf("at %d: %v, %v", at, projects, err)
		}
	}
}

// Terms are compared, and asked whether they let anything through, one part at a time.
func TestTermsKnowWhatTheyLetThrough(t *testing.T) {
	here, items := map[string]int64{"p": 1}, map[string]bool{"i": true}
	for _, c := range []struct {
		name             string
		terms            Terms
		nowhere, nothing bool
	}{
		{"nothing at all", Terms{}, true, true},
		{"everything", Terms{All: true}, false, false},
		{"everything, whatever the items are", Terms{All: true, OnlyItems: true}, false, false},
		{"own rows", Terms{Owner: "me"}, false, false},
		{"own rows, whatever the items are", Terms{Owner: "me", OnlyItems: true}, false, false},
		{"a project", Terms{Projects: here}, false, false},
		{"a project without items", Terms{Projects: here, OnlyItems: true}, false, true},
		{"a project with items", Terms{Projects: here, OnlyItems: true, Items: items}, false, false},
		{"items without a project", Terms{OnlyItems: true, Items: items}, true, true},
	} {
		if c.terms.nowhere() != c.nowhere || c.terms.nothing() != c.nothing {
			t.Errorf("%s: nowhere %v, nothing %v", c.name, c.terms.nowhere(), c.terms.nothing())
		}
	}
	full := func() Terms { return Terms{Owner: "me", Projects: here, OnlyItems: true, Items: items} }
	if !full().equal(full()) {
		t.Error("the same terms are not equal")
	}
	for name, change := range map[string]func(*Terms){
		"all":        func(t *Terms) { t.All = true },
		"the owner":  func(t *Terms) { t.Owner = "you" },
		"a time":     func(t *Terms) { t.Projects = map[string]int64{"p": 2} },
		"only items": func(t *Terms) { t.OnlyItems = false },
		"the items":  func(t *Terms) { t.Items = nil },
	} {
		other := full()
		change(&other)
		if full().equal(other) || other.equal(full()) {
			t.Errorf("other terms are equal: %s", name)
		}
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

func (f *failsAt) Revision() (int64, error) { return f.revision, f.fail() }

// Whichever read fails, there is no permit and no change.
func TestAnyReadThatFailsStopsAPermit(t *testing.T) {
	cat := MembershipResource("p", "cat")
	reads := func(left int) (int, error) {
		store := &failsAt{office(), left}
		permit, err := within(t, store, "bob", nil).Permit(MemberAdd, cat)
		if err == nil {
			err = permit.Check(store, MemberAdd, Membership, cat.ID)
		}
		return left - store.left, err
	}
	all, err := reads(1000)
	if err != nil || all < 8 {
		t.Fatalf("%d reads, %v", all, err)
	}
	for n := 1; n <= all; n++ {
		if _, err := reads(n); err != ErrDenied {
			t.Errorf("read %d of %d fails: %v", n, all, err)
		}
	}
}
