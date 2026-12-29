package web_test

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// post is a change that a page can make. Its action comes from the guard, and who may do it
// from the table.
type post struct {
	thing string // What it is about besides the project: "person", "repository" or nothing.
	alone bool   // It is about a person and no project, or about a project that is not there yet.
	// fits says of a person whether the change makes sense for them, so that a page offers it.
	fits func(s *site, whom, place string) bool
	// ready brings the site into the state for a change that is allowed.
	ready func(s *site, whom, place string)
}

var posts = map[string]post{
	"/people/end-access":    {thing: "person", alone: true, fits: isActive},
	"/people/remove":        {thing: "person", alone: true, fits: isActive},
	"/people/take-back":     {thing: "person", alone: true, fits: func(_ *site, whom, _ string) bool { return whom == "removed" }, ready: func(s *site, whom, _ string) { s.byAdmin(s.dir.Remove, whom) }},
	"/people/make-admin":    {thing: "person", alone: true, fits: func(_ *site, whom, _ string) bool { return whom != "removed" && whom != "admin" }},
	"/people/dismiss-admin": {thing: "person", alone: true, fits: func(_ *site, whom, _ string) bool { return whom == "admin" }, ready: func(s *site, whom, _ string) { s.byAdmin(s.dir.Grant, whom) }},
	"/projects/create":      {alone: true},
	"/projects/rename":      {},
	"/projects/members/add": {thing: "person", ready: func(s *site, whom, place string) { s.takeOut(whom, place) }},
	"/projects/members/remove": {thing: "person", fits: func(_ *site, whom, _ string) bool { return whom != "lead" }, ready: func(s *site, whom, place string) {
		s.takeOut(whom, place)
		s.add(place, whom)
	}},
	"/projects/members/make-admin": {thing: "person", fits: func(_ *site, whom, _ string) bool { return whom != "lead" }, ready: func(s *site, whom, place string) {
		s.takeOut(whom, place)
		s.add(place, whom)
	}},
	"/projects/members/dismiss-admin": {thing: "person", fits: func(_ *site, whom, _ string) bool { return whom == "lead" }, ready: func(s *site, whom, place string) {
		if placeOf[whom] == place && whom == "lead" {
			return
		}
		s.takeOut(whom, place)
		s.add(place, whom)
		ok(s.t, s.projects.Appoint(s.t.Context(), s.who("admin"), cloud.NewOperation(), s.ids[place], s.ids[whom]))
	}},
	"/projects/repositories/add":    {},
	"/projects/repositories/remove": {thing: "repository"},
}

func isActive(_ *site, whom, _ string) bool { return whom != "removed" }

func (s *site) byAdmin(do func(ctx context.Context, who people.Subject, operation, person string) error, whom string) {
	s.t.Helper()
	ok(s.t, do(s.t.Context(), s.who("admin"), cloud.NewOperation(), s.ids[whom]))
}

// takeOut takes somebody out of a project, if they are in it.
func (s *site) takeOut(whom, place string) {
	s.t.Helper()
	if placeOf[whom] != place {
		return
	}
	if whom == "lead" {
		ok(s.t, s.projects.Dismiss(s.t.Context(), s.who("admin"), cloud.NewOperation(), s.ids[place], s.ids[whom]))
	}
	if err := s.projects.RemoveMember(s.t.Context(), s.who("admin"), cloud.NewOperation(), s.ids[place], s.ids[whom]); err != nil && whom != "lead" {
		s.t.Fatal(err)
	}
}

// actionOf is the first action of a route: the change, or what a page reads.
func (s *site) actionOf(route string) string {
	s.t.Helper()
	rule, found := strings.CutPrefix(s.guard.Rules()[route], "browser: ")
	if !found {
		s.t.Fatalf("%s has the rule %q", route, s.guard.Rules()[route])
	}
	return strings.FieldsFunc(rule, func(r rune) bool { return r == ',' || r == ' ' })[0]
}

// form is the order of a page about these things.
func (s *site) form(path, whom, place string) url.Values {
	one, out := posts[path], url.Values{"operation": {cloud.NewOperation()}}
	if !one.alone {
		out.Set("project", s.ids[place])
	}
	switch one.thing {
	case "person":
		out.Set("person", cmp.Or(s.ids[whom], "person_unknown"))
	case "repository":
		out.Set("repository", cmp.Or(s.ids["repository of "+place], "repository_none"))
	}
	switch path {
	case "/projects/create", "/projects/rename":
		out.Set("name", "A new name")
	case "/projects/repositories/add":
		out.Set("address", "https://git.example.org/team/new.git")
	}
	return out
}

// Every route is in one of the tests here. One that is added later has to come too.
func TestEveryRouteIsHeldAgainstTheTable(t *testing.T) {
	s := newSite(t)
	want := []string{"GET /sign-in", "POST /sign-in", "GET /sign-in/callback", "POST /sign-out", "GET /signed-out", "GET /style.css"}
	for path := range posts {
		want = append(want, "POST "+path)
	}
	for path := range gets(s) {
		want = append(want, "GET "+path)
	}
	got := slices.Sorted(maps.Keys(s.guard.Rules()))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the routes are\n%v\nand those of the tests\n%v", got, want)
	}
	rights := readTable(t)
	for route, rule := range s.guard.Rules() {
		actions, signedIn := strings.CutPrefix(rule, "browser: ")
		if !signedIn {
			continue
		}
		for action := range strings.SplitSeq(actions, ", ") {
			action, _, _ = strings.Cut(action, " ")
			cells := rights.cells[action]
			if cells == nil || !strings.Contains(cells["channels"], "web") || strings.HasPrefix(route, "GET ") && cells["kind"] != "read" {
				t.Errorf("%s asks for %q, which is %v", route, action, cells)
			}
		}
	}
}

// What each kind of person can change about each person and project is what the cells of the
// table say. A refusal changes nothing.
func TestAChangeGoesByTheTable(t *testing.T) {
	rights, refusing := readTable(t), full(t)
	state := refusing.state()
	granted, refused := 0, 0
	for path, one := range posts {
		action := refusing.actionOf("POST " + path)
		for _, who := range callers {
			for _, place := range places {
				for _, whom := range append(slices.Clone(active), "removed", "ended", "unknown") {
					if one.alone && place != places[0] || one.thing != "person" && whom != active[0] {
						continue // The same as one that is tried.
					}
					name := fmt.Sprintf("%s by %s about %s in %s", path, who, whom, place)
					allowed := false
					switch {
					case one.alone && one.thing == "person":
						allowed = rights.about(action, who, whom)
					case one.alone:
						allowed = rights.says(action, who, "", "")
					default:
						allowed = rights.says(action, who, place, "")
					}
					last := allowed && rights.stays(action, whom)
					there := whom != "unknown" && (one.thing != "repository" || address[place] != "")
					if noSense(path, who, whom) {
						continue // The rights say yes, and it makes no sense. TestWhatMakesNoSense has these.
					}
					if allowed && there && !last {
						granted++
						t.Run(name, func(t *testing.T) {
							t.Parallel()
							changeIsMade(t, path, action, who, whom, place, rights.cells[action]["receipt"] == "receipt")
						})
						continue
					}
					refused++
					want := 404
					switch {
					case !slices.Contains(active, who):
						want = 401
					case last:
						want = 409
					}
					res := refusing.browsers[who].submit(path, refusing.form(path, whom, place))
					page := text(res)
					if res.StatusCode != want {
						t.Errorf("%s: %d, want %d", name, res.StatusCode, want)
					}
					isPlainPage(t, page)
					refusing.tellsNothing(rights, who, name, page)
				}
			}
		}
	}
	if after := refusing.state(); after != state {
		t.Errorf("the refusals changed something:\n%s\n%s", state, after)
	}
	if granted < 40 || refused < 400 || len(refusing.troubles) > 0 {
		t.Errorf("%d were allowed and %d refused, troubles %v", granted, refused, refusing.troubles)
	}
}

// noSense are the changes that the cells allow and that cannot be made of these people: to
// take back somebody who is here, to give anything to somebody who was removed, or a project
// admin who puts themselves in or out.
func noSense(path, who, whom string) bool {
	project := strings.HasPrefix(path, "/projects/members/")
	return who == "admin" && whom == "removed" && path != "/people/take-back" || who == "admin" && whom == "admin" && (path == "/people/take-back" || path == "/people/make-admin") ||
		who == "lead" && project && (whom == "lead" || whom == "removed")
}

func TestWhatMakesNoSense(t *testing.T) {
	s := full(t)
	state, tried := s.state(), 0
	for path, one := range posts {
		for _, who := range []string{"admin", "lead"} {
			for _, whom := range []string{"admin", "lead", "removed"} {
				if one.thing != "person" || !noSense(path, who, whom) {
					continue
				}
				tried++
				res := s.browsers[who].submit(path, s.form(path, whom, "orchard"))
				if page := text(res); res.StatusCode >= 500 {
					t.Errorf("%s by %s about %s: %d %s", path, who, whom, res.StatusCode, headline(page))
				}
				// Whoever is removed once more is as before, but for the time.
				if after := s.state(); after != state && whom != "removed" {
					t.Errorf("%s by %s about %s changed something", path, who, whom)
				} else {
					state = after
				}
			}
		}
	}
	if tried < 10 || len(s.troubles) > 0 {
		t.Error(tried, s.troubles)
	}
}

func changeIsMade(t *testing.T, path, action, who, whom, place string, receipt bool) {
	s := full(t)
	if ready := posts[path].ready; ready != nil && whom != "removed" {
		ready(s, whom, place)
	}
	before, form := s.state(), s.form(path, whom, place)
	res := s.browsers[who].submit(path, form)
	page := text(res)
	if res.StatusCode != 200 || !strings.Contains(page, "<h1>Done</h1>") || strings.Contains(page, "so an older copy of its database would not have it") != receipt {
		t.Fatalf("%d %s", res.StatusCode, headline(page))
	}
	isPlainPage(t, page)
	log, err := s.audit()
	ok(t, err)
	if e := log[0]; e.Actor != s.ids[who] || e.Action != action || e.Rule == "" || strings.Contains(e.Rule, ":") {
		t.Errorf("the entry in the audit is %+v", e)
	}
	if who == whom && s.browsers[who].get("/").StatusCode == 401 {
		return // They ended their own access, and heard of it.
	}
	after := s.state()
	if after == before {
		t.Error("nothing was changed")
	}
	// A reload sends the same form again.
	if again := s.browsers[who].submit(path, form); again.StatusCode != 200 && who != whom || s.state() != after {
		t.Errorf("the same form again: %d, and the state is\n%s\nafter\n%s", again.StatusCode, s.state(), after)
	}
}

// gets has every page with the addresses that it is asked for, and by the table who gets it.
func gets(s *site) map[string]func(rights table, who string) map[string]bool {
	q := func(path string, pairs ...string) string {
		v := url.Values{}
		for i := 0; i < len(pairs); i += 2 {
			v.Set(pairs[i], cmp.Or(s.ids[pairs[i+1]], pairs[i+1]))
		}
		return path + "?" + v.Encode()
	}
	everybody := append(slices.Clone(active), "removed", "ended", "person_unknown")
	all := func(path string) func(table, string) map[string]bool {
		return func(_ table, who string) map[string]bool { return map[string]bool{path: slices.Contains(active, who)} }
	}
	words := map[string]string{"end-access": "/people/end-access", "remove": "/people/remove", "take-back": "/people/take-back", "make-admin": "/people/make-admin", "dismiss-admin": "/people/dismiss-admin"}
	within := map[string]string{"remove-member": "/projects/members/remove", "make-admin": "/projects/members/make-admin", "dismiss-admin": "/projects/members/dismiss-admin", "remove-repository": "/projects/repositories/remove"}
	return map[string]func(table, string) map[string]bool{
		"/":               all("/"),
		"/people":         all("/people"),
		"/projects":       all("/projects"),
		"/usage":          all("/usage"),
		"/usage/people":   all("/usage/people"),
		"/usage/projects": all("/usage/projects"),
		"/people/person": func(r table, who string) map[string]bool {
			out := map[string]bool{}
			for _, whom := range everybody {
				out[q("/people/person", "person", whom)] = whom != "person_unknown" && r.about("person.read", who, whom)
			}
			return out
		},
		"/people/confirm": func(r table, who string) map[string]bool {
			out := map[string]bool{q("/people/confirm", "person", "target", "do", "purge"): false, q("/people/confirm", "person", "target"): false}
			for _, whom := range everybody {
				for word, path := range words {
					out[q("/people/confirm", "person", whom, "do", word)] = whom != "person_unknown" && r.about("person.read", who, whom) && r.about(s.actionOf("POST "+path), who, whom) && !r.stays(s.actionOf("POST "+path), whom) && posts[path].fits(s, whom, "")
				}
			}
			return out
		},
		"/projects/project": func(r table, who string) map[string]bool {
			out := map[string]bool{q("/projects/project", "project", "project_unknown"): false}
			for _, place := range places {
				out[q("/projects/project", "project", place)] = r.says("project.read", who, place, "")
			}
			return out
		},
		"/projects/member": func(r table, who string) map[string]bool {
			out := map[string]bool{}
			for _, place := range places {
				for _, whom := range everybody {
					out[q("/projects/member", "project", place, "person", whom)] = placeOf[whom] == place && r.says("project.read", who, place, "") && r.says("member.read", who, place, whom)
				}
			}
			return out
		},
		"/projects/confirm": func(r table, who string) map[string]bool {
			out := map[string]bool{}
			for _, place := range places {
				for word, path := range within {
					may := r.says("project.read", who, place, "") && r.says(s.actionOf("POST "+path), who, place, "")
					if posts[path].thing == "repository" {
						out[q("/projects/confirm", "project", place, "do", word, "repository", cmp.Or(s.ids["repository of "+place], "repository_none"))] = may && address[place] != ""
						continue
					}
					for _, whom := range everybody {
						out[q("/projects/confirm", "project", place, "do", word, "person", whom)] = may && placeOf[whom] == place && posts[path].fits(s, whom, place)
					}
				}
			}
			return out
		},
	}
}

// Each page is there for whom the table says, and no page has a word about anything that its
// reader may not see.
func TestAPageGoesByTheTable(t *testing.T) {
	rights, s := readTable(t), full(t)
	shown, refused := 0, 0
	for path, asks := range gets(s) {
		for _, who := range callers {
			for target, may := range asks(rights, who) {
				res := s.browsers[who].get(target)
				page := text(res)
				want := 404
				switch {
				case !slices.Contains(active, who):
					want = 401
				case may:
					want = 200
				}
				if res.StatusCode != want {
					t.Errorf("%s for %s: %d, want %d", target, who, res.StatusCode, want)
				}
				if want == 200 {
					shown++
				} else {
					refused++
				}
				isPlainPage(t, page)
				s.tellsNothing(rights, who, path, page)
			}
		}
	}
	if shown < 60 || refused < 300 || len(s.troubles) > 0 {
		t.Errorf("%d pages were shown and %d refused, troubles %v", shown, refused, s.troubles)
	}
}

// secrets are the words that only some may read, each with who they are by the table.
func (s *site) secrets(rights table) map[string]func(who string) bool {
	out := map[string]func(string) bool{}
	for _, whom := range append(slices.Clone(active), "removed", "ended") {
		out[emailOf(whom)] = func(who string) bool { return rights.about("person.read", who, whom) }
	}
	for _, place := range places {
		out[names[place]] = func(who string) bool { return rights.says("project.read", who, place, "") }
		if address[place] != "" {
			out[address[place]] = func(who string) bool { return rights.says("repository.read", who, place, "") }
		}
	}
	return out
}

func (s *site) tellsNothing(rights table, who, name, page string) {
	s.t.Helper()
	for word, may := range s.secrets(rights) {
		if strings.Contains(page, html.EscapeString(word)) && !may(who) {
			s.t.Errorf("%s tells %s of %s", name, who, word)
		}
		if strings.ContainsAny(word, "<&") && strings.Contains(page, word) {
			s.t.Errorf("%s does not escape %s", name, word)
		}
	}
}

// The lists have all of what the table lets somebody read, not only nothing else.
func TestAListHasEverythingThatItsReaderMaySee(t *testing.T) {
	rights, s := readTable(t), full(t)
	for _, who := range active {
		all := text(s.browsers[who].get("/people")) + text(s.browsers[who].get("/projects"))
		for _, place := range places {
			if rights.says("project.read", who, place, "") {
				page := text(s.browsers[who].get("/projects/project?project=" + s.ids[place]))
				if a := address[place]; a != "" && !strings.Contains(page, a) {
					t.Errorf("%s does not see %s", who, a)
				}
				all += page
			}
		}
		for word, may := range s.secrets(rights) {
			if may(who) && !strings.Contains(all, html.EscapeString(word)) {
				t.Errorf("%s does not see %s", who, word)
			}
		}
		// Who is an admin is told to whom rights.read says yes.
		for _, whom := range active {
			if !rights.about("person.read", who, whom) {
				continue
			}
			page := text(s.browsers[who].get("/people/person?person=" + s.ids[whom]))
			if strings.Contains(page, "<dt>Admin of the Cloud</dt>") != rights.about("rights.read", who, whom) {
				t.Errorf("%s about the role of %s: %s", who, whom, page)
			}
		}
	}
}

var (
	links = regexp.MustCompile(`href="([^"]*)"`)
	forms = regexp.MustCompile(`(?s)<form method="post" action="([^"]*)">(.*?)</form>`)
	input = regexp.MustCompile(`name="([^"]*)"(?: value="([^"]*)")?`)
)

// crawl follows each link from the start, and gives the forms with what they are about.
func (s *site) crawl(who string) map[string]url.Values {
	s.t.Helper()
	b, out, seen, open := s.browsers[who], map[string]url.Values{}, map[string]bool{"/style.css": true}, []string{"/"}
	for len(open) > 0 {
		target := open[0]
		open = open[1:]
		path, _, _ := strings.Cut(target, "#")
		if seen[path] || path == "" {
			continue
		}
		seen[path] = true
		if readable, _ := url.QueryUnescape(path); strings.ContainsAny(readable, "@<") || strings.Contains(readable, "Orchard") {
			s.t.Errorf("a name is in the address %s", path)
		}
		res := b.get(path)
		page := text(res)
		if res.StatusCode != 200 {
			s.t.Errorf("%s follows a link to %s and gets %d", who, path, res.StatusCode)
		}
		for _, m := range links.FindAllStringSubmatch(page, -1) {
			open = append(open, html.UnescapeString(m[1]))
		}
		for _, m := range forms.FindAllStringSubmatch(page, -1) {
			v := url.Values{}
			for _, f := range input.FindAllStringSubmatch(m[2], -1) {
				v.Add(f[1], html.UnescapeString(f[2]))
			}
			if m[1] != "/sign-out" {
				out[m[1]+" "+v.Get("project")+" "+v.Get("person")+v.Get("repository")] = v
			}
		}
	}
	if len(seen) < 10 {
		s.t.Errorf("%s got to %d pages only", who, len(seen))
	}
	return out
}

// A page offers a change to those who may make it by the table, and to nobody else.
func TestWhatIsOfferedGoesByTheTable(t *testing.T) {
	rights, s := readTable(t), full(t)
	state := s.state()
	for _, who := range active {
		want := []string{}
		for path, one := range posts {
			action := s.actionOf("POST " + path)
			switch {
			case one.alone && one.thing == "person":
				for _, whom := range append(slices.Clone(active), "removed", "ended") {
					if rights.about("person.read", who, whom) && rights.about(action, who, whom) && !rights.stays(action, whom) && one.fits(s, whom, "") {
						want = append(want, path+"  "+s.ids[whom])
					}
				}
			case one.alone:
				if rights.says(action, who, "", "") {
					want = append(want, path+"  ")
				}
			default:
				for _, place := range places {
					if !rights.says(action, who, place, "") {
						continue
					}
					switch {
					case one.thing == "repository" && address[place] != "":
						want = append(want, path+" "+s.ids[place]+" "+s.ids["repository of "+place])
					case one.fits != nil:
						for whom, in := range placeOf {
							if in == place && one.fits(s, whom, place) {
								want = append(want, path+" "+s.ids[place]+" "+s.ids[whom])
							}
						}
					case one.thing != "repository":
						want = append(want, path+" "+s.ids[place]+" ")
					}
				}
			}
		}
		slices.Sort(want)
		found := s.crawl(who)
		if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, want) {
			t.Errorf("%s is offered\n%s\nwant\n%s", who, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for name, form := range found {
			if len(form["operation"]) != 1 || form.Get("operation") == "" {
				t.Errorf("%s has no order of its own: %v", name, form)
			}
		}
	}
	if len(s.troubles) > 0 || s.state() != state {
		t.Error("to look at the pages changed something, or went wrong", s.troubles)
	}
	// The log and the addresses are kept by others, so there is no name in them.
	for word := range s.secrets(rights) {
		if strings.Contains(s.log.String(), word) || strings.Contains(s.log.String(), url.QueryEscape(word)) {
			t.Errorf("the log has %s", word)
		}
	}
	for name, id := range s.ids {
		if strings.Contains(s.log.String(), id) {
			t.Errorf("the log has the id of %s", name)
		}
	}
	// What was only looked at is in no line of the audit as something that was tried.
	log, err := s.audit()
	ok(t, err)
	for _, e := range log {
		if rights.cells[e.Action]["kind"] != "read" && strings.HasPrefix(e.Rule, "refused:") {
			t.Errorf("a page left the entry %+v", e)
		}
	}
}

func headline(page string) string {
	_, page, _ = strings.Cut(page, "<h1>")
	page, _, _ = strings.Cut(page, "</main>")
	return page
}
