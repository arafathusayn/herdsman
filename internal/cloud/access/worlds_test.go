package access

import (
	"flag"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

var everyWorld = flag.Bool("every-world", false, "check every small world, also those that differ only in the rights of others; takes minutes")

const (
	none = iota
	isMember
	isAdmin
	isBoth
)

// world is an organisation with three people, two projects, two repositories and one task
// list, written as plain facts.
type world struct {
	platformAdmin, removed [3]bool
	role                   [3][2]int
	has                    [2][2]bool // project, repository
	list                   int        // 0 is in no project, 1 in the first, 2 in the second
	key                    int        // of the first person: 0 none, 1 the tool answers it, 2 the tool answered the one before it
}

const (
	// start is when each world begins, in milliseconds.
	start int64 = 1_800_000_000_000
	// since is when every Project Admin got the role.
	since = start + 5
)

var (
	personIDs     = []string{"ann", "bob", "cat"}
	projectIDs    = []string{"p", "q"}
	repositoryIDs = []string{"r", "s"}
)

// The world is also the store that the evaluator reads.
func (w *world) links() []ontology.Link {
	out := make([]ontology.Link, 0, 16)
	for i, who := range personIDs {
		if w.platformAdmin[i] {
			out = append(out, ontology.Link{Kind: ontology.PlatformAdmin, From: who, To: "org"})
		}
		for j, project := range projectIDs {
			if w.role[i][j]&isMember != 0 {
				out = append(out, ontology.Link{Kind: ontology.ProjectMember, From: who, To: project, Since: start + 1})
			}
			if w.role[i][j]&isAdmin != 0 {
				out = append(out, ontology.Link{Kind: ontology.ProjectAdmin, From: who, To: project, Since: since})
			}
		}
	}
	for j, project := range projectIDs {
		for k, repository := range repositoryIDs {
			if w.has[j][k] {
				out = append(out, ontology.Link{Kind: ontology.Includes, From: project, To: repository})
			}
		}
	}
	if w.list > 0 {
		out = append(out, ontology.Link{Kind: ontology.Tracks, From: projectIDs[w.list-1], To: "l"})
	}
	if w.key > 0 {
		out = append(out, ontology.Link{Kind: ontology.Holds, From: "ann", To: "account"})
	}
	return append(out, ontology.Link{Kind: ontology.InList, From: "t", To: "l"})
}

type memory struct {
	nodes    map[string]ontology.Node
	all      []ontology.Link
	err      map[string]error // by id
	revision int64
	seen     map[string]int64 // by person and project
}

var kinds = ontology.Builtin()

// put stores a node as the real store does: only one that fits its kind.
func (m *memory) put(n ontology.Node) {
	if err := kinds.CheckNode(n); err != nil {
		panic(err)
	}
	m.nodes[n.ID] = n
}

// join stores a link that fits its kind and its nodes. Its time and its generation are
// filled in when they are not given.
func (m *memory) join(l ontology.Link) {
	l.Since, l.Generation = max(l.Since, start), max(l.Generation, 1)
	if err := kinds.CheckLink(l, m.nodes[l.From], m.nodes[l.To], m.all); err != nil {
		panic(err)
	}
	m.all = append(m.all, l)
}

// change changes the links of a kind that is there, without a check.
func (m *memory) change(kind ontology.Kind, f func(*ontology.Link)) {
	for i := range m.all {
		if m.all[i].Kind == kind {
			f(&m.all[i])
		}
	}
}

func (m *memory) drop(kind ontology.Kind) {
	m.all = slices.DeleteFunc(m.all, func(l ontology.Link) bool { return l.Kind == kind })
}

func person(id string, more ...string) ontology.Node {
	n := ontology.Node{ID: id, Kind: ontology.Person, Attrs: map[string]string{"issuer": "i", "subject": "s-" + id, "email": id + "@example.com"}}
	for i := 0; i < len(more); i += 2 {
		n.Attrs[more[i]] = more[i+1]
	}
	return n
}

// places are the nodes that every world has beside its people.
var places = []ontology.Node{
	{ID: "org", Kind: ontology.Organisation, Attrs: map[string]string{"name": "Org", "domain": "example.com"}},
	{ID: "p", Kind: ontology.Project, Attrs: map[string]string{"name": "P"}},
	{ID: "q", Kind: ontology.Project, Attrs: map[string]string{"name": "Q"}},
	{ID: "r", Kind: ontology.Repository, Attrs: map[string]string{"address": "example.com/r"}},
	{ID: "s", Kind: ontology.Repository, Attrs: map[string]string{"address": "example.com/s"}},
	{ID: "l", Kind: ontology.TaskList, Attrs: map[string]string{"tool": "tool", "workspace": "w", "native_id": "n-l"}},
	{ID: "t", Kind: ontology.Task, Attrs: map[string]string{"title": "T", "native_id": "n-t"}},
	{ID: "account", Kind: ontology.Account, Attrs: map[string]string{"tool": "tool", "native_id": "n-a"}},
}

func (m *memory) Revision() (int64, error) { return m.revision, m.err["revision"] }

func (m *memory) Seen(person, project string) (int64, error) {
	return m.seen[person+" in "+project], m.err["seen"]
}

// item names something in the list l while that is in a project, in the tests' own words.
func item(project string, kind Type, id, version string) Item {
	return Item{"tool", "w", project, "l", 1, kind, id, version}
}

// given is what the tool gives to ann: the task, one comment and one older version, to the
// key that they have now or to the one before it.
func (w *world) given() []Given {
	if w.key == 0 || w.list == 0 {
		return nil
	}
	in := projectIDs[w.list-1]
	return []Given{{"account", []int64{1, 0}[w.key-1], map[Item]bool{
		item(in, Task, "n-t", ""): true, item(in, Comment, "c1", ""): true, item(in, Task, "n-t", "v2"): true,
	}}}
}

func (w *world) store() *memory {
	m := &memory{nodes: make(map[string]ontology.Node, 11)}
	for _, n := range places {
		m.put(n)
	}
	for i, who := range personIDs {
		if w.removed[i] {
			m.put(person(who, "removed", "2026-01-01"))
		} else {
			m.put(person(who))
		}
	}
	for _, l := range w.links() {
		m.join(l)
	}
	return m
}

func (m *memory) Node(id string) (ontology.Node, bool, error) {
	n, ok := m.nodes[id]
	return n, ok, m.err["node "+id]
}

func (m *memory) LinksFrom(id string) ([]ontology.Link, error) {
	return m.where(func(l ontology.Link) bool { return l.From == id }), m.err["from "+id]
}

func (m *memory) LinksTo(id string) ([]ontology.Link, error) {
	return m.where(func(l ontology.Link) bool { return l.To == id }), m.err["to "+id]
}

func (m *memory) where(keep func(ontology.Link) bool) []ontology.Link {
	var out []ontology.Link
	for _, l := range m.all {
		if keep(l) {
			out = append(out, l)
		}
	}
	return out
}

// lastAdmin says whether a person is the only Platform Admin who has access.
func (w *world) lastAdmin(person int) bool {
	for i := range personIDs {
		if i != person && w.platformAdmin[i] && !w.removed[i] {
			return false
		}
	}
	return w.platformAdmin[person]
}

// thing is a resource and, in plain facts, the projects that it is in and its owner.
type thing struct {
	res      Resource
	projects []int
	owner    int // -1 is nobody
	at       int64
	// hidden: the tool does not give it to the first person's key.
	hidden bool
}

func must(t testing.TB, res Resource, err error) Resource {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// things lists everything that the world has, as the store would build it and as the
// facts say it.
func (w *world) things(t testing.TB, g Graph) []thing {
	var out []thing
	for i, who := range personIDs {
		var in []int
		for j := range projectIDs {
			if w.role[i][j] != none {
				in = append(in, j)
			}
			membership, err := MembershipResource(g, projectIDs[j], who)
			appointment, err2 := AppointmentResource(g, projectIDs[j], who)
			out = append(out, thing{res: must(t, membership, err), projects: []int{j}, owner: i},
				thing{res: must(t, appointment, err2), projects: []int{j}, owner: i})
		}
		res, err := PersonResource(g, who)
		rights, err2 := RightsResource(g, who)
		connection, err3 := ConnectionResource(g, who, "account")
		out = append(out, thing{res: must(t, res, err), projects: in, owner: i},
			thing{res: MCPGrantResource("g-"+who, who), owner: i},
			thing{res: must(t, rights, err2), owner: i}, thing{res: must(t, connection, err3), owner: i})
		for _, at := range []int64{since, since + 1} {
			out = append(out, thing{UsageResource("u", who, "", at), nil, i, at, false})
			for j, project := range projectIDs {
				out = append(out, thing{UsageResource("u"+project, who, project, at), []int{j}, i, at, false})
			}
		}
	}
	for j, project := range projectIDs {
		out = append(out, thing{res: ProjectResource(project), projects: []int{j}, owner: -1})
		res, err := ProjectListResource(g, project, "l")
		out = append(out, thing{res: must(t, res, err), projects: []int{j}, owner: -1})
		for _, repository := range repositoryIDs {
			res, err := ProjectRepositoryResource(g, project, repository)
			out = append(out, thing{res: must(t, res, err), projects: []int{j}, owner: -1})
		}
	}
	for k, repository := range repositoryIDs {
		var in []int
		for j := range projectIDs {
			if w.has[j][k] {
				in = append(in, j)
			}
		}
		res, err := RepositoryResource(g, repository)
		out = append(out, thing{res: must(t, res, err), projects: in, owner: -1})
	}
	var in []int
	if w.list > 0 {
		in = []int{w.list - 1}
	}
	list, err := TaskListResource(g, "l")
	list = must(t, list, err)
	task, err := TaskResource(g, "t")
	task = must(t, task, err)
	return append(out,
		thing{res: list, projects: in, owner: -1}, thing{res: task, projects: in, owner: -1},
		thing{res: CommentResource(task, "c1", "ann"), projects: in, owner: 0}, thing{res: CommentResource(task, "c2", ""), projects: in, owner: -1, hidden: true},
		thing{res: VersionResource(task, "v1"), projects: in, owner: -1, hidden: true}, thing{res: VersionResource(task, "v2"), projects: in, owner: -1},
		thing{res: NewProjectResource("new"), owner: -1}, thing{res: Resource{Type: Audit}, owner: -1},
		thing{res: MCPClientResource("c"), owner: -1})
}

// facts are what the oracle needs to know when this person asks for this thing.
func (w *world) facts(person int, x thing, ch Channel) asked {
	q := asked{
		signedIn: true, removed: w.removed[person], platformAdmin: w.platformAdmin[person], own: x.owner == person,
		lastAdmin: x.owner >= 0 && w.lastAdmin(x.owner), ch: ch, given: person == 0 && w.key == 1 && !x.hidden,
	}
	for _, j := range x.projects {
		q.inOne = q.inOne || w.role[person][j]&isMember != 0
		if w.role[person][j]&isAdmin != 0 {
			q.runsOne, q.duringRole = true, x.at > since
		}
	}
	return q
}

// worlds calls f with every world. The person who asks is always the first one; the names
// mean nothing, so the others are covered by the worlds where they stand first. Without
// -every-world only one of three has values at a time: the platform rights of the others,
// the repositories, and the key of the first person.
func worlds(f func(*world)) int {
	count := 0
	for own := range 2 * 2 * 4 * 4 {
		for others := range 3 * 3 * 3 * 3 {
			for rest := range 16 * 16 * 3 * 3 {
				rights, repositories, key := rest%16, rest/16%16, rest/768
				if (rights != 0 && repositories != 0 || key != 0 && rights+repositories != 0) && !*everyWorld {
					continue
				}
				w := world{list: rest / 256 % 3, key: key}
				w.platformAdmin = [3]bool{own&1 != 0, rights&1 != 0, rights&2 != 0}
				w.removed = [3]bool{own&2 != 0, rights&4 != 0, rights&8 != 0}
				w.role = [3][2]int{{own / 4 % 4, own / 16}, {others % 3, others / 3 % 3}, {others / 9 % 3, others / 27}}
				for bit := range 4 {
					w.has[bit/2][bit%2] = repositories>>bit&1 != 0
				}
				f(&w)
				count++
			}
		}
	}
	return count
}

func (w *world) over(g Graph, ch Channel) moment {
	return moment{ch, func(person string) (bool, error) { return isLastPlatformAdmin(g, person) }, w.given()}
}

func channelFor(a Action) Channel {
	if a == UsageSend || a == ConnectionMake {
		return Command
	}
	return Web
}

// The whole way, from the links in the store to the answer, against the oracle.
func TestEverySmallWorld(t *testing.T) {
	p := mustBuiltin(t)
	byType := map[Type][]Action{}
	for _, a := range allActions {
		byType[typeOf(a)] = append(byType[typeOf(a)], a)
	}
	questions, about := 0, map[Action]bool{}
	count := worlds(func(w *world) {
		g := w.store()
		s, err := subjectOf(g, "ann", neverEnds)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range w.things(t, g) {
			for j, project := range projectIDs {
				if slices.Contains(x.projects, j) != slices.Contains(x.res.Projects.value, project) {
					t.Fatalf("%+v is in the projects %v in %+v", x.res, x.projects, *w)
				}
			}
			if slices.ContainsFunc(x.res.Projects.value, func(id string) bool { return !slices.Contains(projectIDs, id) }) {
				t.Fatalf("%+v is in something that is no project", x.res)
			}
			for _, a := range byType[x.res.Type] {
				ch := channelFor(a)
				got := p.decide(s, a, x.res, w.over(g, ch))
				if want := oracle(a, w.facts(0, x, ch)); got.Allow != want {
					t.Fatalf("%s on %+v in %+v: %+v, want %v", a, x.res, *w, got, want)
				}
				questions++
				about[a] = true
			}
		}
	})
	for _, a := range allActions {
		// The worlds have no stored key and no agent.
		if !about[a] && a != AccessKeyRead && a != AgentStart {
			t.Errorf("nobody asked for %s", a)
		}
	}
	t.Logf("%d worlds, %d questions", count, questions)
}

// Taking a link away never gives anybody a right that they did not have.
func TestTakingALinkAwayNeverGives(t *testing.T) {
	p := mustBuiltin(t)
	allowed := func(w *world, g *memory) []bool {
		s, _ := subjectOf(g, "ann", neverEnds)
		var out []bool
		for _, x := range w.things(t, g) {
			for _, a := range allActions {
				if typeOf(a) == x.res.Type {
					out = append(out, p.decide(s, a, x.res, w.over(g, channelFor(a))).Allow)
				}
			}
		}
		return out
	}
	links := 0
	worlds(func(w *world) {
		// The third person is like the second. Their rights are left out here.
		if !*everyWorld && (w.role[2] != [2]int{} || w.removed[2]) {
			return
		}
		g := w.store()
		before := allowed(w, g)
		all := g.all
		for i := range all {
			g.all = slices.Delete(slices.Clone(all), i, i+1)
			for j, after := range allowed(w, g) {
				if after && !before[j] {
					t.Fatalf("without %+v the answer %d becomes yes in %+v", all[i], j, *w)
				}
			}
			links++
		}
	})
	t.Logf("%d links taken away", links)
}

// step is one use of an action that changes rights, and what it does to the world.
type step struct {
	action Action
	res    Resource
	do     func(*world)
}

// steps lists every step that changes rights. A person who is removed loses every role.
func (w *world) steps(t testing.TB, g Graph) []step {
	out := []step{{ProjectCreate, NewProjectResource("new"), func(*world) {}}}
	remove := func(i int) func(*world) {
		return func(w *world) { w.removed[i], w.platformAdmin[i], w.role[i] = true, false, [2]int{} }
	}
	for i, who := range personIDs {
		res, err := PersonResource(g, who)
		res = must(t, res, err)
		rights, err := RightsResource(g, who)
		rights = must(t, rights, err)
		out = append(out,
			step{PersonRemove, res, remove(i)},
			step{PersonPurge, res, remove(i)},
			step{PersonRestore, res, func(w *world) { w.removed[i] = false }},
			step{PlatformAdminGrant, rights, func(w *world) { w.platformAdmin[i] = true }},
			step{PlatformAdminRevoke, rights, func(w *world) { w.platformAdmin[i] = false }})
		for j, project := range projectIDs {
			membership, err := MembershipResource(g, project, who)
			membership = must(t, membership, err)
			appointment, err := AppointmentResource(g, project, who)
			appointment = must(t, appointment, err)
			out = append(out,
				step{MemberAdd, membership, func(w *world) { w.role[i][j] |= isMember }},
				step{MemberRemove, membership, func(w *world) { w.role[i][j] &^= isMember }},
				step{ProjectAdminAppoint, appointment, func(w *world) { w.role[i][j] |= isAdmin }},
				step{ProjectAdminRemove, appointment, func(w *world) { w.role[i][j] &^= isAdmin }})
		}
	}
	for j, project := range projectIDs {
		for k, repository := range repositoryIDs {
			res, err := ProjectRepositoryResource(g, project, repository)
			res = must(t, res, err)
			out = append(out,
				step{RepositoryAdd, res, func(w *world) { w.has[j][k] = true }},
				step{RepositoryRemove, res, func(w *world) { w.has[j][k] = false }})
		}
		res, err := ProjectListResource(g, project, "l")
		res = must(t, res, err)
		out = append(out, step{TaskListLink, res, func(w *world) {
			if w.list == 0 { // a list is in one project only, which the ontology checks
				w.list = j + 1
			}
		}}, step{TaskListUnlink, res, func(w *world) {
			if w.list == j+1 {
				w.list = 0
			}
		}})
	}
	return out
}

func TestTheStepsAreTheActionsThatChangeRights(t *testing.T) {
	w := &world{}
	var steps []Action
	for _, s := range w.steps(t, w.store()) {
		if !slices.Contains(steps, s.action) {
			steps = append(steps, s.action)
		}
	}
	for _, r := range mustBuiltin(t).rows {
		if (r.kind == changesRights) != slices.Contains(steps, r.action) {
			t.Errorf("%s is of kind %s, and the steps say something else", r.action, r.kind)
		}
	}
}

// Nobody can raise their own rights. One permitted step of somebody who is no Platform
// Admin leaves every admin of the platform and of the projects as they were, and changes
// only projects that this person runs. It holds for one step from every world, so it holds
// for any number of steps, also by several people together.
func TestNobodyRaisesTheirOwnRights(t *testing.T) {
	p := mustBuiltin(t)
	taken, byOthers := 0, 0
	count := worlds(func(w *world) {
		g := w.store()
		s, _ := subjectOf(g, "ann", neverEnds)
		for _, step := range w.steps(t, g) {
			if !p.decide(s, step.action, step.res, w.over(g, Web)).Allow {
				continue
			}
			taken++
			after := *w
			step.do(&after)
			if w.platformAdmin[0] {
				if !slices.ContainsFunc([]int{0, 1, 2}, func(i int) bool { return after.platformAdmin[i] && !after.removed[i] }) {
					t.Fatalf("%s leaves no platform admin in %+v", step.action, *w)
				}
				continue
			}
			byOthers++
			if after.platformAdmin != w.platformAdmin || after.removed != w.removed {
				t.Fatalf("%s changes the platform in %+v", step.action, *w)
			}
			for j := range projectIDs {
				runs := w.role[0][j]&isAdmin != 0
				for i := range personIDs {
					if after.role[i][j]&isAdmin != w.role[i][j]&isAdmin || !runs && after.role[i][j] != w.role[i][j] {
						t.Fatalf("%s changes a role that is not theirs to change in %+v", step.action, *w)
					}
				}
				if !runs && (after.has[j] != w.has[j] || (after.list == j+1) != (w.list == j+1)) {
					t.Fatalf("%s changes a foreign project in %+v", step.action, *w)
				}
			}
		}
	})
	if byOthers == 0 {
		t.Fatal("nobody but platform admins could do anything, which shows nothing")
	}
	t.Logf("%d worlds, %d permitted steps, %d of them not by a platform admin", count, taken, byOthers)
}

// The same with long random walks, where everybody acts and old usage must stay closed.
func TestLongWalksOpenNothingOld(t *testing.T) {
	p := mustBuiltin(t)
	taken := 0
	for seed := range uint64(2000) {
		rnd := rand.New(rand.NewPCG(seed, 7))
		w := &world{platformAdmin: [3]bool{false, false, true}, list: rnd.IntN(3)}
		for i := range 2 {
			w.role[i] = [2]int{rnd.IntN(4), rnd.IntN(4)}
		}
		readable := func() []bool {
			g := w.store()
			var out []bool
			for _, who := range personIDs[:2] {
				s, _ := subjectOf(g, who, neverEnds)
				for _, x := range w.things(t, g) {
					if x.res.Type == Usage {
						out = append(out, p.decide(s, UsageRead, x.res, w.over(g, Web)).Allow)
					}
				}
			}
			return out
		}
		before := readable()
		for range 60 {
			g := w.store()
			s, _ := subjectOf(g, personIDs[rnd.IntN(2)], neverEnds)
			all := w.steps(t, g)
			step := all[rnd.IntN(len(all))]
			if p.decide(s, step.action, step.res, w.over(g, Web)).Allow {
				step.do(w)
				taken++
			}
		}
		if after := readable(); !slices.Equal(before, after) {
			t.Fatalf("seed %d: what could be read has changed", seed)
		}
	}
	if taken == 0 {
		t.Fatal("no step was permitted, which shows nothing")
	}
	t.Logf("%d steps", taken)
}
