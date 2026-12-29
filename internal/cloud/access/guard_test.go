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
	return mustBuiltin(t).Within(g, Session{person, start + 100, Web}, writesTo(log), given...)
}

func writesTo(log *[]Entry) Recorder {
	return func(e Entry) error {
		if log != nil {
			*log = append(*log, e)
		}
		return nil
	}
}

// usage is a record of work in p, so long after the start.
func usage(person string, after int64) Sealed[string] {
	return Seal("secret of "+person, UsageResource("u-"+person, person, "p", start+after))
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
	if own, err := Open(g, UsageRead, usage("cat", 9)); own != "secret of cat" || err != nil {
		t.Errorf("own usage: %q, %v", own, err)
	}
}

func TestAListHasOnlyWhatOneMayRead(t *testing.T) {
	rows := []Sealed[string]{usage("cat", 4), usage("bob", 4), {}, usage("cat", 5), usage("ann", 6)}
	for person, want := range map[string][]string{
		"ann": {"secret of cat", "secret of bob", "secret of cat", "secret of ann"},
		"bob": {"secret of bob", "secret of ann"}, // those of cat are not younger than the role
		"cat": {"secret of cat", "secret of cat"},
		"":    {},
		"dan": {},
	} {
		if got, err := OpenAll(within(t, office(), person, nil), UsageRead, rows); err != nil || got == nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v, %v, want %v", person, got, err, want)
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

func TestSomebodyWhoIsRemovedHasNothingAtOnce(t *testing.T) {
	store := office()
	g := within(t, store, "bob", nil)
	if _, err := Open(g, UsageRead, usage("bob", 1)); err != nil {
		t.Fatal(err)
	}
	store.put(person("bob", "removed", ""))
	if _, err := Open(g, UsageRead, usage("bob", 1)); err != ErrDenied {
		t.Errorf("the same guard: %v", err)
	}
	if !g.Filter(UsageRead).Terms().nothing() {
		t.Error("the filter lets rows through")
	}
	// Another kind of thing with the id of a person is no person.
	store.put(ontology.Node{ID: "bob", Kind: ontology.Project, Attrs: map[string]string{"name": "bob"}})
	if _, err := Open(g, UsageRead, usage("bob", 1)); err != ErrDenied {
		t.Errorf("a project that asks: %v", err)
	}
}

func TestNothingWorksAfterTheEnd(t *testing.T) {
	g := within(t, office(), "ann", nil)
	filter := g.Filter(UsageRead)
	total := SealTotal(3, g.Filter(UsageTotal))
	if filter.Terms().nothing() {
		t.Fatal("the filter lets nothing through while the guard works")
	}
	g.End()
	if !filter.Terms().nothing() {
		t.Error("a filter from before the end lets rows through")
	}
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
	if terms := bob.Filter(UsageTotal).Terms(); terms.All || terms.Owner != "bob" || len(terms.Projects) != 1 || terms.Projects["p"] != since+1 {
		t.Errorf("bob's terms: %+v", terms)
	}
	_, other := OpenTotal(cat, UsageTotal, own)
	_, action := OpenTotal(bob, UsageRead, own)
	_, row := OpenTotal(bob, UsageRead, usage("bob", 1))
	_, reverse := Open(bob, UsageTotal, SealTotal("3", bob.Filter(UsageTotal)))
	_, empty := OpenTotal(cat, AuditRead, SealTotal(0, cat.Filter(AuditRead)))
	store.drop(ontology.ProjectAdmin)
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
		store.join(ontology.Link{Kind: ontology.PlatformAdmin, From: "bob", To: "org"})
		store.err = map[string]error{at: broken}
		var log []Entry
		_, err := within(t, store, "ann", &log).Permit(PlatformAdminRevoke, rightsOf("ann"))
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
	if _, err := within(t, store, "ann", nil).Permit(PlatformAdminRevoke, rightsOf("bob")); err != ErrDenied {
		t.Errorf("the target could not be read: %v", err)
	}
}

// The reasons, which only the audit and Platform Admins see.
func TestEveryDecisionNamesItsRule(t *testing.T) {
	store := office()
	store.put(person("dan", "removed", "x"))
	record := UsageResource("u", "cat", "p", start+9)
	repository := must2(t)(ProjectRepositoryResource(store, "p", "r"))
	repository.Link = Attr[ontology.Link]{}
	task := Resource{Type: Task, Projects: Known([]string{"p"}), Item: Known(Item{ID: "t"})}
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
		{"bob", UsageRead, UsageResource("u", "cat", "p", since), Web, Decision{false, "older than the role"}},
		{"bob", UsageRead, UsageResource("u", "cat", "", start+9), Web, Decision{false, "no rule allows it"}},
		{"dan", UsageRead, record, Web, Decision{false, "removed"}},
		{"eve", UsageRead, record, Web, Decision{false, "not signed in"}},
		{"cat", UsageRead, record, UsageToken, Decision{false, "not over this channel"}},
		{"ann", AccessKeyRead, Resource{Type: AccessKey}, Web, Decision{false, "never"}},
		{"ann", "audit.see", Resource{Type: Audit}, Web, Decision{false, "unknown action"}},
		{"ann", UsageRead, ProjectResource("p"), Web, Decision{false, "not a usage"}},
		{"ann", UsageRead, Resource{Type: Usage, Owner: Known("cat"), Projects: Known([]string{})}, Web, Decision{false, "its time is not known"}},
		{"cat", TaskRead, task, Web, Decision{false, "no own access to the item"}},
		{"ann", TaskRead, task, Web, Decision{false, "no rule allows it"}},
		{"ann", RepositoryRemove, repository, Web, Decision{false, "its link is not known"}},
		{"ann", TaskRead, Resource{Type: Task, Projects: Known([]string{"p"})}, Web, Decision{false, "its item is not known"}},
		{"ann", PersonRead, Resource{Type: Person, Projects: Known([]string{"p"})}, Web, Decision{false, "its owner is not known"}},
		{"ann", ProjectRead, Resource{Type: Project}, Web, Decision{false, "its projects is not known"}},
		{"ann", PlatformAdminRevoke, rightsOf("ann"), Web, Decision{false, "the-last-platform-admin-stays"}},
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
	var log []Entry
	store.err = map[string]error{"from cat": errors.New("disk")}
	if got, err := within(t, store, "ann", &log).Explain("cat", UsageRead, record, Web); err != ErrDenied || got != (Decision{}) || len(log) != 1 {
		t.Errorf("a person who cannot be read: %+v, %v, %+v", got, err, log)
	}
	var gone *Guard
	if _, err := gone.Explain("cat", UsageRead, record, Web); err != ErrDenied {
		t.Errorf("no guard: %v", err)
	}
}

// Rows of any age pass where the role is not asked for its age.
func TestTheOldestRowPasses(t *testing.T) {
	terms := Terms{Projects: map[string]int64{"p": anyTime}}
	if !terms.Matches(Resource{Projects: Known([]string{"p"}), Time: Known[int64](math.MinInt64)}) {
		t.Error("it does not")
	}
}

// Terms are compared, and asked whether they let anything through, one part at a time.
func TestTermsKnowWhatTheyLetThrough(t *testing.T) {
	here, items := map[string]int64{"p": 1}, map[Item]bool{{ID: "i"}: true}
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
	full := func() Terms {
		return Terms{Type: Task, Needs: []Fact{FactItem}, Owner: "me", Projects: here, OnlyItems: true, Items: items}
	}
	if !full().equal(full()) {
		t.Error("the same terms are not equal")
	}
	for name, change := range map[string]func(*Terms){
		"the type":   func(t *Terms) { t.Type = Comment },
		"the facts":  func(t *Terms) { t.Needs = nil },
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

// must2 takes a resource and an error as one argument.
func must2(t testing.TB) func(Resource, error) Resource {
	return func(res Resource, err error) Resource { return must(t, res, err) }
}

func rightsOf(who string) Resource {
	return Resource{Type: Rights, ID: who, Owner: Known(who), Link: Known(ontology.Link{Kind: ontology.PlatformAdmin, From: who})}
}

// Only an action that reads opens data. The token of 1.0.0-rc.1 may send usage, and that
// is no leave to look at any.
func TestOnlyReadingOpensData(t *testing.T) {
	store := office()
	var log []Entry
	token := mustBuiltin(t).Within(store, Session{"cat", start + 100, UsageToken}, writesTo(&log))
	if _, err := Open(token, UsageSend, usage("cat", 9)); err != ErrDenied {
		t.Errorf("the usage token opens usage: %v", err)
	}
	if len(log) != 1 || log[0].Allow || log[0].Action != UsageSend {
		t.Errorf("the audit has %+v", log)
	}
	if _, err := token.Permit(UsageSend, UsageResource("u", "cat", "p", start+9)); err != nil {
		t.Errorf("the usage token sends nothing: %v", err)
	}
	policy := mustBuiltin(t)
	for _, on := range allTypes {
		row := Seal("secret", Resource{
			Type: on, ID: "it", Owner: Known("bob"), Projects: Known([]string{"p"}), Time: Known(since), Link: Known(ontology.Link{}), Item: Known(Item{ID: "i"}),
		})
		for _, ch := range allChannels {
			for _, who := range personIDs {
				g := policy.Within(store, Session{who, start + 100, ch}, writesTo(nil))
				for _, a := range allActions {
					if _, err := Open(g, a, row); err == nil && policy.row(a).kind != reads {
						t.Errorf("%s opens a %s for %s over %s", a, on, who, ch)
					}
					if _, err := g.Permit(a, row.res); err == nil && policy.row(a).kind == reads {
						t.Errorf("a permit to %s", a)
					}
					if open, err := OpenAll(g, a, []Sealed[string]{row}); err != nil || len(open) > 0 && policy.row(a).kind != reads {
						t.Errorf("%s opens a list of %s", a, on)
					}
				}
			}
		}
	}
}

// Without a store, an audit or a policy nothing is allowed, and nothing panics.
func TestAGuardNeedsAllItsParts(t *testing.T) {
	store, session := office(), Session{"ann", start + 100, Web}
	record := UsageResource("u", "cat", "p", start+9)
	refuses := func(name string, g *Guard) {
		t.Helper()
		_, errOpen := Open(g, UsageRead, usage("cat", 9))
		_, errPermit := g.Permit(UsageDelete, record)
		_, errTotal := OpenTotal(g, UsageTotal, SealTotal(1, g.Filter(UsageTotal)))
		_, errNone := OpenTotal(g, UsageTotal, SealTotal(1, Filter{}))
		_, errExplain := g.Explain("cat", UsageRead, record, Web)
		_, errMark := (&Cursors{}).Mark(g, UsageRead, Question{Method: "m"}, "x")
		for _, err := range []error{errOpen, errPermit, errTotal, errNone, errExplain, errMark} {
			if err != ErrDenied {
				t.Errorf("%s: %v", name, err)
			}
		}
		if !g.Filter(UsageRead).Terms().nothing() {
			t.Errorf("%s: a filter lets rows through", name)
		}
	}
	policy := mustBuiltin(t)
	refuses("no guard", nil)
	refuses("an empty guard", &Guard{})
	refuses("no transaction", policy.Within(nil, session, writesTo(nil)))
	refuses("no audit", policy.Within(store, session, nil))
	refuses("no policy", (*Policy)(nil).Within(store, session, writesTo(nil)))
	if !(Filter{}).Terms().nothing() {
		t.Error("an empty filter lets rows through")
	}
	// An audit that cannot be written: what is not recorded does not happen.
	full := policy.Within(store, session, func(Entry) error { return errors.New("the disk is full") })
	if text, err := Open(full, UsageRead, usage("cat", 9)); err != ErrDenied || text != "" {
		t.Errorf("a full audit: %q, %v", text, err)
	}
	if _, err := full.Permit(UsageDelete, record); err != ErrDenied {
		t.Errorf("a permit with a full audit: %v", err)
	}
	if n, err := OpenTotal(full, UsageTotal, SealTotal(3, full.Filter(UsageTotal))); err != ErrDenied || n != 0 {
		t.Errorf("a total with a full audit: %d, %v", n, err)
	}
	permit, err := policy.Within(store, session, writesTo(nil)).Permit(UsageDelete, record)
	if err != nil {
		t.Fatal(err)
	}
	if err := permit.Check(nil, UsageDelete, record); err != ErrDenied {
		t.Errorf("a check without a transaction: %v", err)
	}
	if text, err := Open(policy.Within(store, session, writesTo(nil)), UsageRead, Sealed[string]{}); err != ErrDenied || text != "" {
		t.Errorf("nothing opens: %q, %v", text, err)
	}
}

// Each refusal is in the audit, whichever way it was asked for.
func TestEveryRefusalIsRecorded(t *testing.T) {
	store := office()
	cursors, err := NewCursors([32]byte{1}, "first")
	if err != nil {
		t.Fatal(err)
	}
	var log []Entry
	cat, bob := within(t, store, "cat", &log), within(t, store, "bob", &log)
	question := Question{Method: "m"}
	total := SealTotal(1, bob.Filter(UsageTotal))
	remove := must2(t)(MembershipResource(store, "p", "cat"))
	permit, err := bob.Permit(MemberRemove, remove)
	if err != nil {
		t.Fatal(err)
	}
	broken := office()
	broken.err = map[string]error{"revision": errors.New("disk")}
	for name, ask := range map[string]func() error{
		"open":            func() error { _, err := Open(cat, UsageRead, usage("bob", 9)); return err },
		"permit":          func() error { _, err := cat.Permit(MemberRemove, remove); return err },
		"permit, a read":  func() error { _, err := within(t, broken, "bob", &log).Permit(MemberRemove, remove); return err },
		"explain":         func() error { _, err := cat.Explain("cat", UsageRead, Resource{}, Web); return err },
		"filter":          func() error { cat.Filter(AuditRead); return ErrDenied },
		"a foreign total": func() error { _, err := OpenTotal(cat, UsageTotal, total); return err },
		"check":           func() error { return permit.Check(store, MemberAdd, remove) },
		"mark":            func() error { _, err := cursors.Mark(cat, AuditRead, question, "x"); return err },
		"place":           func() error { _, err := cursors.Place(cat, AuditRead, question, "x"); return err },
		"no cursor":       func() error { _, err := cursors.Place(cat, UsageRead, question, "x"); return err },
		"another cursor":  func() error { _, err := cursors.Place(cat, UsageRead, question, "AAAA"); return err },
	} {
		log = nil
		if err := ask(); err != ErrDenied {
			t.Errorf("%s: %v", name, err)
		}
		if len(log) == 0 || log[len(log)-1].Allow || log[len(log)-1].Rule == "" {
			t.Errorf("%s: the audit has %+v", name, log)
		}
	}
}

// What a caller gave or got is a copy. Changing it afterwards changes no decision.
func TestNobodyChangesADecisionAfterwards(t *testing.T) {
	store := office()
	bob := within(t, store, "bob", nil)
	filter := bob.Filter(UsageTotal)
	total := SealTotal(3, filter)
	terms := filter.Terms()
	terms.Projects["q"], terms.Needs[0] = 0, "color"
	if again := filter.Terms(); len(again.Projects) != 1 || again.Needs[0] != FactOwner || mustBuiltin(t).needs[Usage][0] != FactOwner {
		t.Errorf("the filter has %+v", again)
	}
	if _, err := OpenTotal(bob, UsageTotal, total); err != nil {
		t.Errorf("the total of a filter whose copy was changed: %v", err)
	}
	projects := []string{"p"}
	res := UsageResource("u", "ann", "", since+1)
	res.Projects = Known(projects)
	closed := Seal("text", res)
	projects[0] = "q"
	if _, err := Open(bob, UsageRead, closed); err != nil {
		t.Errorf("the resource of sealed data was changed: %v", err)
	}
	store.join(ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"})
	store.join(ontology.Link{Kind: ontology.Holds, From: "cat", To: "account"})
	task := must2(t)(TaskResource(store, "t"))
	projects = task.Projects.value
	given := Given{"account", 1, map[Item]bool{task.Item.value: true}}
	cat := within(t, store, "cat", nil, given)
	items := cat.Filter(TaskRead)
	items.Terms().Items[item("p", Task, "other", "")] = true
	if len(items.Terms().Items) != 1 {
		t.Error("the items of a filter were changed")
	}
	clear(given.Items)
	permit, err := cat.Permit(TaskChange, task)
	if err != nil {
		t.Fatalf("what the tool gave was changed after the start: %v", err)
	}
	projects[0] = "q"
	if err := permit.Check(store, TaskChange, must2(t)(TaskResource(store, "t"))); err != nil {
		t.Errorf("the resource of a permit was changed: %v", err)
	}
}

// A page is whole or an error. A row that is refused is left out, but a row about which
// nothing could be read or recorded ends the page, and the cursor does not go past it.
func TestAPageIsWholeOrAnError(t *testing.T) {
	cursors, question := newCursors(t, 1, "first"), Question{Method: "ListUsage"}
	rows := []Sealed[string]{usage("cat", 9), usage("ann", 9), usage("cat", 9)}
	broken := errors.New("disk")
	page := func(g *Guard) ([]string, string, error) {
		open, err := OpenAll(g, UsageRead, rows)
		next, errNext := cursors.Mark(g, UsageRead, question, "3")
		if (err == nil) != (errNext == nil) || (err == nil) != (next != "") {
			t.Errorf("the page says %v, and its cursor %q, %v", err, next, errNext)
		}
		return open, next, err
	}
	if open, _, err := page(within(t, office(), "cat", nil)); err != nil || len(open) != 2 {
		t.Errorf("a page with a foreign row: %v, %v", open, err)
	}
	for at := range rows {
		seen := 0
		g := mustBuiltin(t).Within(office(), Session{"cat", start + 100, Web}, func(Entry) error {
			if seen++; seen == at+1 {
				return broken
			}
			return nil
		})
		if open, _, err := page(g); err != ErrUnavailable || open != nil {
			t.Errorf("row %d is not recorded: %v, %v", at, open, err)
		}
	}
	for left := 1; left <= 2*len(rows); left++ {
		if open, _, err := page(within(t, &failsAt{office(), left}, "cat", nil)); err != ErrUnavailable || open != nil {
			t.Errorf("read %d fails: %v, %v", left, open, err)
		}
	}
	// A filter that could not be made lets no row through. The empty page is an error too.
	g := within(t, &failsAt{office(), 1}, "cat", nil)
	if !g.Filter(UsageRead).Terms().nothing() {
		t.Error("the filter lets rows through")
	}
	if open, err := OpenAll(g, UsageRead, []Sealed[string]{}); err != ErrUnavailable || open != nil {
		t.Errorf("a page after a filter that failed: %v, %v", open, err)
	}
	ended := within(t, office(), "cat", nil)
	ended.End()
	for name, g := range map[string]*Guard{"no guard": nil, "an ended one": ended, "one without an audit": mustBuiltin(t).Within(office(), Session{"cat", start + 100, Web}, nil)} {
		if open, err := OpenAll(g, UsageRead, rows); err != ErrUnavailable || open != nil {
			t.Errorf("%s: %v, %v", name, open, err)
		}
	}
}

// The audit has a refusal for a filter exactly when no row can be read with it.
func TestAFilterIsRecordedOnlyWhenItRefuses(t *testing.T) {
	for person, want := range map[string]int{"cat": 0, "ann": 0, "nobody": 1} {
		var log []Entry
		within(t, office(), person, &log).Filter(UsageRead)
		if len(log) != want || want == 1 && log[0].Allow {
			t.Errorf("%q: %+v", person, log)
		}
	}
}
