package web_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

func contains(t *testing.T, res *http.Response, status int, words ...string) string {
	t.Helper()
	page := text(res)
	if res.StatusCode != status {
		t.Errorf("%d, want %d: %s", res.StatusCode, status, headline(page))
	}
	for _, word := range words {
		if !strings.Contains(page, word) {
			t.Errorf("without %q: %s", word, headline(page))
		}
	}
	isPlainPage(t, page)
	return page
}

func TestAnotherSiteMakesNoChange(t *testing.T) {
	s := full(t)
	state, admin := s.state(), s.browsers["admin"]
	for path := range posts {
		for _, origin := range []http.Header{nil, {"Origin": {"null"}}, {"Origin": {"https://evil.example"}}} {
			if res := admin.sendForm("POST", path, origin, s.form(path, "target", "orchard")); res.StatusCode != 403 {
				t.Errorf("%s from %v: %d", path, origin, res.StatusCode)
			}
		}
		contains(t, admin.sendForm("POST", path, http.Header{"Origin": {"https://evil.example"}}, nil), 403, "nothing was changed")
		if s.guard.Rules()["GET "+path] != "" {
			t.Errorf("a link can go to %s", path)
		}
	}
	if s.state() != state {
		t.Error("something was changed")
	}
}

// A form counts only as this Cloud makes it: each field once, and in the body.
func TestAFormThatIsNotWhole(t *testing.T) {
	s := full(t)
	state, admin := s.state(), s.browsers["admin"]
	for path := range posts {
		whole := s.form(path, "target", "orchard")
		for name := range whole {
			without := url.Values{}
			for other, value := range whole {
				if without[other] = value; other == name {
					delete(without, other)
				}
			}
			contains(t, admin.submit(path, without), 400, "Nothing was changed")
			contains(t, admin.submit(path+"?"+name+"="+url.QueryEscape(whole.Get(name)), without), 400)
			without[name] = []string{whole.Get(name), whole.Get(name)}
			contains(t, admin.submit(path, without), 400)
			if name != "name" { // This can be any text.
				without[name] = []string{"<b>\n"}
				page := contains(t, admin.submit(path, without), 400)
				if strings.Contains(page, "&lt;b&gt;") {
					t.Errorf("%s says again what was in %s", path, name)
				}
			}
		}
	}
	if s.state() != state || len(s.troubles) > 0 {
		t.Error("something was changed", s.troubles)
	}
}

// Each kind of refusal has words of its own, and changes nothing.
func TestAnAnswerSaysWhyNot(t *testing.T) {
	s := full(t)
	s.byAdmin(s.dir.Grant, "loner")
	s.byAdmin(s.dir.Revoke, "loner")
	used := s.form("/people/end-access", "ended", "")
	contains(t, s.browsers["admin"].submit("/people/end-access", used), 200, "Done")
	reused := s.form("/people/end-access", "target", "")
	reused.Set("operation", used.Get("operation"))
	named := func(name string) url.Values {
		f := s.form("/projects/create", "", "")
		f.Set("name", name)
		return f
	}
	repository := func(address string) url.Values {
		f := s.form("/projects/repositories/add", "", "orchard")
		f.Set("address", address)
		return f
	}
	state := s.state()
	for name, x := range map[string]struct {
		path   string
		form   url.Values
		status int
		words  string
	}{
		"an order used for another": {"/people/end-access", reused, 409, "used already"},
		"not removed":               {"/people/take-back", s.form("/people/take-back", "target", ""), 409, "has not been removed"},
		"the last admin":            {"/people/remove", s.form("/people/remove", "admin", ""), 409, "The last admin has to stay"},
		"a name that is taken":      {"/projects/create", named("Meadow"), 409, "The name is taken"},
		"no name":                   {"/projects/create", named(""), 400, "does not take this name"},
		"a name with a line":        {"/projects/create", named("a\nb"), 400, "does not take this name"},
		"a member already":          {"/projects/members/add", s.form("/projects/members/add", "target", "orchard"), 409, "in the project already"},
		"still an admin":            {"/projects/members/remove", s.form("/projects/members/remove", "lead", "orchard"), 409, "Still an admin"},
		"no address of Git":         {"/projects/repositories/add", repository("/home/me/x"), 400, "not an address that Git has"},
		"a repository twice":        {"/projects/repositories/add", repository("https://git.example.org/team/orchard"), 409, "in the project already"},
	} {
		t.Run(name, func(t *testing.T) {
			contains(t, s.browsers["admin"].submit(x.path, x.form), x.status, x.words, "Nothing was changed", `href="/"`)
		})
	}
	if s.state() != state || len(s.troubles) > 0 {
		t.Error("something was changed", s.troubles)
	}
	s.broken = sqlite.ErrFull
	contains(t, s.browsers["admin"].get("/"), 503, "There is no room")
	s.broken = errors.New("secret text")
	if page := contains(t, s.browsers["admin"].get("/usage"), 503, "not possible now"); strings.Contains(page, "secret") || len(s.troubles) != 1 {
		t.Error(page, s.troubles)
	}
}

// An address can have a password in it. It is taken off, and no page and no log has it.
func TestAPasswordInAnAddressGoesNowhere(t *testing.T) {
	s := full(t)
	form := s.form("/projects/repositories/add", "", "orchard")
	for _, x := range []struct {
		address string
		status  int
	}{{"https://me:hunter2@git.example.org/team/new.git", 200}, {"hunter2://me@:x", 400}} {
		form.Set("operation", cloud.NewOperation())
		form.Set("address", x.address)
		page := contains(t, s.browsers["admin"].submit("/projects/repositories/add", form), x.status)
		page += contains(t, s.browsers["admin"].get("/projects/project?project="+s.ids["orchard"]), 200, "git.example.org/team/new")
		if strings.Contains(page+s.log.String()+s.state(), "hunter2") {
			t.Error("the password is kept")
		}
	}
}

func TestAddingByEmail(t *testing.T) {
	s := full(t)
	add := func(who, place, email string) *http.Response {
		f := s.form("/projects/members/add", "", place)
		f.Set("person", email)
		return s.browsers[who].submit("/projects/members/add", f)
	}
	state := s.state()
	// The lead learns nothing about who else is in the Cloud.
	unseen, unknown := text(add("lead", "orchard", "loner@example.org")), contains(t, add("lead", "orchard", "nobody@example.org"), 404, "Nobody found")
	if unseen != unknown || strings.Contains(unseen, "@") {
		t.Errorf("%s\n%s", unseen, unknown)
	}
	contains(t, add("admin", "orchard", "removed@example.org"), 404, "Nobody found")
	if s.state() != state {
		t.Error("something was changed")
	}
	contains(t, add("admin", "orchard", " LONER@example.ORG "), 200, "Done")
	contains(t, s.browsers["lead"].get("/projects/project?project="+s.ids["orchard"]), 200, "loner@example.org")

	// Two accounts can have the same email, one after the other.
	b := s.browser()
	back, v := b.begin("other")
	v.Proof.Email = "loner@example.org"
	if res := b.get(back); res.StatusCode != 303 {
		t.Fatal(res.StatusCode)
	}
	contains(t, add("admin", "meadow", "loner@example.org"), 409, "Several people have this email")
}

// Whoever takes away their own access hears that it is done.
func TestWhoeverRemovesThemselvesHearsOfIt(t *testing.T) {
	s := full(t)
	s.byAdmin(s.dir.Grant, "loner")
	me := s.browsers["admin"]
	contains(t, me.get("/people/confirm?do=remove&person="+s.ids["admin"]), 200, "This is you. You are signed out and cannot sign in again", `<strong>first@example.org</strong>`)
	contains(t, me.get("/people/confirm?do=dismiss-admin&person="+s.ids["admin"]), 200, "This is you. Only another admin")
	contains(t, me.submit("/people/remove", s.form("/people/remove", "admin", "")), 200, "Done", "remove this person")
	contains(t, me.get("/"), 401, `action="/sign-in"`)
}

// A page can be older than the rights of its reader.
func TestAFormFromBeforeARightWasLost(t *testing.T) {
	s := full(t)
	s.byAdmin(s.dir.Grant, "loner")
	loner := s.browsers["loner"]
	form := s.crawl("loner")["/people/remove  "+s.ids["target"]]
	if form == nil {
		t.Fatal("it is not offered")
	}
	s.byAdmin(s.dir.Revoke, "loner")
	state := s.state()
	contains(t, loner.submit("/people/remove", form), 404, "Nothing was changed")
	contains(t, loner.get("/people/confirm?do=remove&person="+s.ids["target"]), 404)
	if s.state() != state {
		t.Error("it was done")
	}
}

func TestAConfirmPageNamesWhatItIsAbout(t *testing.T) {
	s := full(t)
	admin := s.browsers["admin"]
	const target, orchard = `&lt;b&gt;target&lt;/b&gt;@example.org`, `Orchard &lt;img src=x onerror=alert(1)&gt; &amp; &#34;sons&#34;`
	for _, do := range []string{"end-access", "remove", "make-admin"} {
		contains(t, admin.get("/people/confirm?do="+do+"&person="+s.ids["target"]), 200, "<strong>"+target+"</strong>", "Cancel", s.ids["target"])
	}
	for _, do := range []string{"make-admin", "remove-member"} {
		contains(t, admin.get("/projects/confirm?do="+do+"&project="+s.ids["orchard"]+"&person="+s.ids["target"]), 200, "<strong>"+target+", in the project "+orchard+"</strong>", "Cancel")
	}
	contains(t, admin.get("/projects/confirm?do=remove-repository&project="+s.ids["orchard"]+"&repository="+s.ids["repository of orchard"]), 200, "<strong>git.example.org/team/orchard, in the project "+orchard+"</strong>")
}

func TestWhereThereIsNothing(t *testing.T) {
	s := full(t)
	loner, admin := s.browsers["loner"], s.browsers["admin"]
	contains(t, loner.get("/projects"), 200, "You are in no project yet")
	contains(t, loner.get("/people"), 200, "loner@example.org")
	contains(t, admin.get("/projects/project?project="+s.ids["desert"]), 200, "Nobody is in this project yet", "No repository is in this project yet")
	for _, path := range []string{"/usage", "/usage/projects"} {
		contains(t, loner.get(path), 200, "There is no usage in these days")
	}
}

// A long list comes in pages, and each thing is on one of them.
func TestLongLists(t *testing.T) {
	s := full(t)
	admin, want := s.browsers["admin"], []string{}
	for i := range 120 {
		name := fmt.Sprintf("Field %03d", i)
		p, err := s.projects.Create(t.Context(), s.who("admin"), cloud.NewOperation(), name)
		ok(t, err)
		want = append(want, name)
		_, err = s.projects.AddRepository(t.Context(), s.who("admin"), cloud.NewOperation(), s.ids["desert"], fmt.Sprintf("git.example.org/field/%03d", i))
		ok(t, err)
		if i == 0 {
			s.ids["field"] = p.ID
		}
	}
	for start, row := range map[string]*regexp.Regexp{
		"/projects": regexp.MustCompile(`>(Field \d+)<`),
		"/projects/project?project=" + s.ids["desert"]: regexp.MustCompile(`<span class="name">git.example.org/field/(\d+)<`),
	} {
		got, pages, target := []string{}, 0, start
		for target != "" && pages < 10 {
			page := contains(t, admin.get(target), 200)
			if pages > 0 != strings.Contains(page, ">First page<") {
				t.Errorf("page %d of %s: %v to the first page", pages, start, pages == 0)
			}
			pages++
			for _, m := range row.FindAllStringSubmatch(page, -1) {
				got = append(got, "Field "+strings.TrimPrefix(m[1], "Field "))
			}
			target = ""
			if m := regexp.MustCompile(`href="([^"#]*)[^"]*">Next page<`).FindStringSubmatch(page); m != nil {
				target = strings.ReplaceAll(m[1], "&amp;", "&")
			}
		}
		slices.Sort(got)
		if pages != 3 || !slices.Equal(got, want) {
			t.Errorf("%s: %d things on %d pages", start, len(got), pages)
		}
	}
	contains(t, admin.get("/projects?after=nonsense"), 409, "The list has changed")
	contains(t, admin.get("/people?after=nonsense"), 409, "The list has changed")
}

// A form belongs to the sign-in that its page was made in. What was sent then and comes again
// after another sign-in would undo what was done in between.
func TestAFormFromAnEarlierSignIn(t *testing.T) {
	s := full(t)
	ok(t, s.dir.Grant(t.Context(), s.who("admin"), cloud.NewOperation(), s.ids["loner"]))
	old := s.crawl("admin")
	rename := old["/projects/rename "+s.ids["orchard"]+" "]
	if len(old) < 20 || rename == nil {
		t.Fatal("too few forms", len(old))
	}
	rename.Set("name", "First")
	contains(t, s.browsers["admin"].submit("/projects/rename", rename), 200, "Done")
	ok(t, renamed(s, "Later"))
	contains(t, s.browsers["admin"].submit("/projects/rename", rename), 200, "Done")

	secrets := []string{s.who("admin").Computer(), s.browsers["admin"].cookies[session]}
	s.browsers["other"] = s.browser()
	for _, again := range []string{"admin", "loner"} { // The same person, and another one at the same computer.
		s.browsers["other"].signIn(again)
		state := s.state()
		tried := map[string]bool{}
		for key, form := range old {
			path, _, _ := strings.Cut(key, " ")
			tried[path] = true
			if path == "/projects/create" {
				form.Set("name", "New")
			}
			if path == "/projects/members/add" {
				form.Set("person", s.ids["ended"])
			}
			contains(t, s.browsers["other"].submit(path, form), 409, "This page is from an earlier sign-in", "Open it again", "Nothing was changed")
			for _, secret := range append(secrets, s.who("admin").Computer()) {
				if strings.Contains(form.Encode(), secret) {
					t.Error("the form has what only the server and the browser know")
				}
			}
		}
		if s.state() != state || !strings.Contains(state, "Later") {
			t.Errorf("a form changed something after %s signed in", again)
		}
		if missing := len(posts) - len(tried); missing > 1 { // Nobody can be taken back twice at once.
			t.Errorf("%d kinds of forms were not tried", missing)
		}
	}
}

func renamed(s *site, name string) error {
	_, err := s.projects.Rename(s.t.Context(), s.who("admin"), cloud.NewOperation(), s.ids["orchard"], name)
	return err
}

// words is what somebody reads on a page.
func words(page string) string {
	_, page, _ = strings.Cut(page, "<main")
	return regexp.MustCompile(`<[^>]*>`).ReplaceAllString(page, " ")
}

// Two accounts can have one email. Wherever somebody is chosen or changed, the id tells them
// apart. It is there for everybody, so it says nothing about people whom the reader cannot see.
func TestTwoPeopleWithOneEmail(t *testing.T) {
	s, _ := season(t)
	b := s.browser()
	back, v := b.begin("twin")
	v.Proof.Email = "member@example.org"
	if res := b.get(back); res.StatusCode != 303 {
		t.Fatal(res.StatusCode)
	}
	s.browsers["twin"] = b
	s.ids["twin"] = s.who("twin").Person()
	s.add("orchard", "twin")
	s.byAdmin(s.dir.Grant, "loner")
	admin, orchard := s.browsers["admin"], "project="+s.ids["orchard"]
	for _, path := range []string{"/people", "/projects/project?" + orchard} {
		page := words(contains(t, admin.get(path), 200))
		for _, whom := range []string{"member", "twin"} {
			if !strings.Contains(page, s.ids[whom]) {
				t.Errorf("%s does not tell which one is %s", path, whom)
			}
		}
	}
	for _, whom := range []string{"member", "twin"} {
		for _, path := range []string{
			"/people/person?", "/people/confirm?do=end-access&", "/people/confirm?do=remove&", "/people/confirm?do=make-admin&",
			"/projects/member?" + orchard + "&", "/projects/confirm?do=make-admin&" + orchard + "&", "/projects/confirm?do=remove-member&" + orchard + "&", "/usage/people?",
		} {
			page := words(contains(t, admin.get(path+"person="+s.ids[whom]), 200))
			if !strings.Contains(page, "member@example.org") || !strings.Contains(page, s.ids[whom]) {
				t.Errorf("%s does not tell which one is %s: %s", path, whom, page)
			}
		}
	}
	for _, path := range []string{"/usage/people", "/usage/projects"} {
		if page := words(contains(t, admin.get(path), 200)); !strings.Contains(page, s.ids["member"]) {
			t.Errorf("%s does not tell which one it is", path)
		}
	}
	// In the meadow nobody sees the two, and the page is made in the same way.
	page := words(contains(t, s.browsers["outsider"].get("/people"), 200))
	if !strings.Contains(page, s.ids["outsider"]) || strings.Contains(page, "member@") {
		t.Error(page)
	}
}

// Whoever is removed loses their projects and roles, and nobody gives them back with the access.
func TestARemovalSaysWhatIsLost(t *testing.T) {
	s := full(t)
	admin := s.browsers["admin"]
	for _, path := range []string{"/people/person?person=" + s.ids["lead"], "/people/confirm?do=remove&person=" + s.ids["lead"]} {
		contains(t, admin.get(path), 200, "taken out of all projects", "lose every admin role", "Taking them back does not bring these back")
	}
	contains(t, admin.submit("/people/remove", s.form("/people/remove", "lead", "")), 200, "Done")
	for _, path := range []string{"/people/person?person=" + s.ids["lead"], "/people/confirm?do=take-back&person=" + s.ids["lead"]} {
		contains(t, admin.get(path), 200, "projects and admin roles have to be given again")
	}
	contains(t, admin.submit("/people/take-back", s.form("/people/take-back", "lead", "")), 200, "Taking them back gave them no project and no admin role")
	s.Clock.Add(2 * time.Second) // Proof from before the end does not count.
	s.browsers["lead"].signIn("lead")
	contains(t, s.browsers["lead"].get("/projects"), 200, "You are in no project yet") // So the words are true.
}

// The answer to a new project is right also when the form comes again later.
func TestTheAnswerAboutANewProject(t *testing.T) {
	s := full(t)
	admin, form := s.browsers["admin"], s.form("/projects/create", "", "")
	first := contains(t, admin.submit("/projects/create", form), 200, "Done", "the project was made")
	m := regexp.MustCompile(`href="(/projects/project\?project=[^"]*)"`).FindStringSubmatch(first)
	if m == nil {
		t.Fatal(first)
	}
	contains(t, admin.get(m[1]), 200, "<h1>A new name</h1>")
	_, s.ids["new"], _ = strings.Cut(m[1], "=")
	s.add("new", "loner")
	again := contains(t, admin.submit("/projects/create", form), 200, m[0])
	if strings.Contains(again, "no members") || strings.Contains(again, "you are none") {
		t.Error("it speaks of who is in the project now")
	}
}

// Somebody can be known here without a sign-in.
func TestWhoCanBeAdded(t *testing.T) {
	s := full(t)
	f := s.form("/projects/members/add", "", "orchard")
	f.Set("person", "nobody@example.org")
	contains(t, s.browsers["admin"].submit("/projects/members/add", f), 404, "a sign-in or a usage report")
	contains(t, s.browsers["admin"].get("/projects/project?project="+s.ids["orchard"]), 200, "a sign-in or a usage report")
}

// seen is some use that has an AI tool of its own, so that a page shows it or not.
type seen struct{ tool, who, place string }

// season is a site where people worked, one of them before the lead became an admin again.
func season(t *testing.T) (*site, []seen) {
	t.Helper()
	s := full(t)
	s.Clock.Add(time.Minute)
	var all []seen
	total := int64(1_234_567)
	work := func(tool, who, place string) {
		t.Helper()
		s.Clock.Add(time.Second)
		now, err := s.work.Sample(t.Context())
		ok(t, err)
		member, link := s.link(ontology.ProjectMember, s.ids[who], s.ids[place]), s.link("includes", s.ids[place], s.ids["repository of "+place])
		record := usage.Record{Series: usage.Series{Session: "session " + tool, Service: tool, Day: now.Server.UTC().Truncate(24 * time.Hour), Run: "run " + tool,
			Project: s.ids[place], Membership: member, Repository: s.ids["repository of "+place], Link: link},
			Account: usage.Company, Tally: usage.Tally{Counts: usage.Counts{usage.Total: total}}, Sample: now, Last: time.Second}
		s.Clock.Add(5 * time.Second)
		got, err := s.work.Accept(t.Context(), usage.Source{Person: s.ids[who], Installation: "computer"}, []usage.Record{record})
		if err != nil || !slices.Equal(got, []usage.Verdict{usage.Accepted}) {
			t.Fatal(tool, got, err)
		}
		all = append(all, seen{tool, who, place})
	}
	work("work-early", "member", "orchard")
	ok(t, s.projects.Dismiss(t.Context(), s.who("admin"), cloud.NewOperation(), s.ids["orchard"], s.ids["lead"]))
	s.Clock.Add(time.Second)
	ok(t, s.projects.Appoint(t.Context(), s.who("admin"), cloud.NewOperation(), s.ids["orchard"], s.ids["lead"]))
	s.Clock.Add(time.Second)
	work("work-late", "member", "orchard")
	work("work-target", "target", "orchard")
	work("work-meadow", "outsider", "meadow")
	used := 42.5
	kept := usage.NewReports(s.store.Usage())
	for _, who := range active {
		tool := "report-" + who
		if refused, err := kept.Keep(t.Context(), s.ids[who], []usage.Report{
			{ID: tool, Time: s.Clock.Now(), Fact: usage.Tokens{Service: tool, Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Total: total, usage.Input: 0}, Complete: true}}},
			{ID: tool + "-limit", Time: s.Clock.Now(), Fact: usage.Limit{Service: tool, Account: usage.Personal, Name: "<i>weekly</i>", Window: 7 * 24 * time.Hour, Used: &used, Applies: true}},
		}); err != nil || refused > 0 {
			t.Fatal(refused, err)
		}
		all = append(all, seen{tool: tool, who: who})
	}
	return s, all
}

// link gives the generation of a link.
func (s *site) link(kind ontology.Kind, from, to string) (generation int64) {
	s.t.Helper()
	ok(s.t, s.store.Read(s.t.Context(), func(v sqlite.View) error {
		links, err := v.LinksFrom(from)
		for _, l := range links {
			if l.Kind == kind && l.To == to {
				generation = l.Generation
			}
		}
		return err
	}))
	if generation == 0 {
		s.t.Fatalf("no %s from %s to %s", kind, from, to)
	}
	return generation
}

// What each kind of person sees of the usage is what the cells of the table say of each fact.
func TestUsageGoesByTheTable(t *testing.T) {
	rights := readTable(t)
	s, all := season(t)
	count := 0
	for _, who := range callers {
		for _, target := range []seen{{tool: "/usage"}, {tool: "/usage/people"}, {tool: "/usage/people", who: "target"}, {tool: "/usage/people", who: "loner"}, {tool: "/usage/projects"}, {tool: "/usage/projects", place: "orchard"}, {tool: "/usage/projects", place: "meadow"}} {
			q := url.Values{}
			if target.who != "" {
				q.Set("person", s.ids[target.who])
			}
			if target.place != "" {
				q.Set("project", s.ids[target.place])
			}
			name := fmt.Sprintf("%v for %s", target, who)
			res := s.browsers[who].get(target.tool + "?" + q.Encode())
			page := text(res)
			isPlainPage(t, page)
			if want := map[bool]int{true: 200, false: 401}[slices.Contains(active, who)]; res.StatusCode != want {
				t.Errorf("%s: %d", name, res.StatusCode)
			}
			for _, one := range all {
				about := target.tool == "/usage/projects" == (one.place != "") && (target.who == "" || target.who == one.who) && (target.place == "" || target.place == one.place) && (target.tool != "/usage" || one.who == who)
				cells := rights.cells["usage.read"]
				cell := cells[role(who, one.place)]
				want := about && slices.Contains(active, who) && (cell == "yes" || cell == "since-role" && one.tool != "work-early" || one.who == who && cells["owner"] == "yes")
				if got := strings.Contains(page, one.tool+","); got != want {
					t.Errorf("%s shows %s: %v", name, one.tool, got)
				}
				if want {
					count++
				}
			}
			s.tellsNothing(rights, who, name, page)
		}
	}
	if count < 25 || len(s.troubles) > 0 {
		t.Error(count, s.troubles)
	}
	page := contains(t, s.browsers["target"].get("/usage"), 200, "1\u202f234\u202f567", "<td>0</td>", "not known", "&lt;i&gt;weekly&lt;/i&gt;, 7 days", "42.5%")
	if strings.Contains(page, "Incomplete") {
		t.Error("it is complete")
	}
	contains(t, s.browsers["lead"].get("/usage/projects"), 200, "The whole project, since you are its admin", "Incomplete", "herdsman does not send it yet")
	if page := text(s.browsers["member"].get("/usage/projects")); strings.Contains(page, "The whole project") {
		t.Error("a member sees the total of a project")
	}
}

func TestTheDaysOfUsage(t *testing.T) {
	s, _ := season(t)
	b := s.browsers["target"]
	contains(t, b.get("/usage"), 200, `value="2029-12-27"`, `value="2030-01-02"`, "/usage?first=2029-12-04&amp;last=2030-01-02")
	contains(t, b.get("/usage?first=2030-01-01&last=2030-01-01"), 200, "There is no usage in these days")
	for _, days := range []string{"first=2030-01-02&last=2030-01-01", "first=2020-01-01&last=2030-01-01", "first=x&last=2030-01-01"} {
		contains(t, b.get("/usage?"+days), 400, "at most 366 days")
	}
}

// Somebody whose sign-in ends while a page is made gets no word of it.
func TestAListIsDroppedWhenTheSessionEnds(t *testing.T) {
	s := full(t)
	b := s.browsers["admin"]
	s.during = func() { ok(t, s.SignOut(t.Context(), b.cookies[session])) }
	if page := contains(t, b.get("/usage"), 401); strings.Contains(page, "@") {
		t.Error(page)
	}
}
