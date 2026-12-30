package projects_test

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage/projects"
)

func TestWhichProjectAFolderCountsFor(t *testing.T) {
	relinked, rejoined := repository("p", web), repository("p", web)
	relinked.Link, rejoined.Membership = 2, 2
	pWeb, pAPI, qWeb, qAPI := repository("p", web), repository("p", api), repository("q", web), repository("q", api)
	remotes := func(origin []string, others ...string) map[string][]string {
		return map[string][]string{"origin": origin, "upstream": others}
	}
	list := func(all ...projects.Repository) []projects.Repository { return all }
	for _, c := range []struct {
		name    string
		remotes map[string][]string
		list    []projects.Repository
		yes     []projects.Yes
		want    projects.Reason
	}{
		{"its own", remotes([]string{web, web}), list(pWeb), []projects.Yes{yes(nil, pWeb)}, ""},
		{"no remote", nil, list(pWeb), []projects.Yes{yes(nil, pWeb)}, projects.NotCertain},
		{"no origin", map[string][]string{"upstream": {web}}, list(pWeb), []projects.Yes{yes(nil, pWeb)}, projects.NotCertain},
		{"a push address of its own", remotes([]string{web, api}), list(pWeb, pAPI), []projects.Yes{yes(nil, pWeb, pAPI)}, projects.NotCertain},
		{"an address that is none", remotes([]string{""}), list(pWeb), []projects.Yes{yes(nil, pWeb)}, projects.NotCertain},
		{"an unknown one", remotes([]string{"example.org/own/web"}), list(pWeb), []projects.Yes{yes(nil, pWeb)}, projects.NoProject},
		{"without a yes", remotes([]string{web}), list(pWeb, qAPI), []projects.Yes{yes(nil, qAPI)}, projects.NoYes},
		{"added after the yes", remotes([]string{web}), list(pWeb, pAPI), []projects.Yes{yes(nil, pAPI)}, projects.NotCovered},
		{"linked again", remotes([]string{web}), list(relinked), []projects.Yes{yes(nil, pWeb)}, projects.NotCovered},
		{"a person who came back", remotes([]string{web}), list(rejoined), []projects.Yes{yes(nil, pWeb)}, projects.NotCovered},
		{"moved", remotes([]string{web}), list(qWeb), []projects.Yes{yes(nil, pWeb)}, projects.NoYes},
		{"in two projects with a yes", remotes([]string{web}), list(pWeb, qWeb), []projects.Yes{yes(nil, pWeb), yes(nil, qWeb)}, projects.TwoProjects},
		{"in two, and one has a yes", remotes([]string{web}), list(pWeb, qWeb), []projects.Yes{yes(nil, pWeb)}, ""},
		{"in two, and one yes is old", remotes([]string{web}), list(pWeb, qWeb), []projects.Yes{yes(nil, pWeb), yes(nil, qAPI)}, projects.TwoProjects},
		{"another remote of the project", remotes([]string{web}, api), list(pWeb, pAPI), []projects.Yes{yes(nil, pWeb)}, ""},
		{"another remote of another project", remotes([]string{web}, api), list(pWeb, qAPI), []projects.Yes{yes(nil, pWeb)}, projects.OtherRemote},
		{"another remote without an address, and a link without one", remotes([]string{web}, ""), list(pWeb, repository("q", "")), []projects.Yes{yes(nil, pWeb)}, ""},
		{"another remote that nobody knows", remotes([]string{web}, "example.org/own/web", ""), list(pWeb), []projects.Yes{yes(nil, pWeb)}, ""},
	} {
		b := newBench(t)
		b.terms.Yes, b.look.Repositories = c.yes, c.list
		b.Use(b.terms)
		b.looks()
		at := projects.Checkout{Remotes: c.remotes}
		b.Reserve("s", "codex", false, b.now())
		b.Confirm("s", &at, &at)
		if got := b.Why("s"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTheFolderAtTheStart(t *testing.T) {
	replaced := folder(web)
	replaced.File++
	for _, c := range []struct {
		name          string
		before, after *projects.Checkout
		want          projects.Reason
	}{
		{"the same", folder(web), &projects.Checkout{Device: 1, File: 2, Remotes: map[string][]string{"origin": {web}}}, ""},
		{"no answer before the start", nil, folder(web), projects.NotCertain},
		{"no answer after it", folder(web), nil, projects.NotCertain},
		{"another repository", folder(api), folder(web), projects.NotCertain},
		{"another folder", replaced, folder(web), projects.NotCertain},
	} {
		b := newBench(t)
		b.looks()
		b.Reserve("s", "codex", false, b.now())
		if why := b.Why("s"); why != projects.NotConfirmed {
			t.Errorf("before the confirmation: %q", why)
		}
		b.Confirm("s", c.before, c.after)
		b.Confirm("s", folder(web), folder(web)) // A second one changes nothing.
		b.Check("s", folder(web))
		if got := b.Why("s"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestAFolderThatChangesStopsItsSessionForGood(t *testing.T) {
	b := newBench(t)
	b.looks()
	b.begin("s", "codex")
	b.begin("other", "codex")
	want := func(want projects.Reason) {
		t.Helper()
		if got := b.Why("s"); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	b.Check("s", nil)
	want(projects.NotChecked)
	b.Check("s", folder(web))
	want("")
	b.Book = projects.Open(b.Kept(), b.now())
	b.Use(b.terms)
	want(projects.NoLook)
	b.looks()
	want(projects.NotChecked)
	b.Check("s", folder(web))
	want("")
	b.Check("s", folder(api))
	b.Check("s", folder(web))
	want(projects.RemotesChanged)
	b.Book = projects.Open(b.Kept(), b.now())
	b.Check("s", folder(web))
	want(projects.RemotesChanged)
	b.Use(b.terms)
	b.looks()
	b.Check("other", folder(web))
	if why := b.Why("other"); why != "" {
		t.Errorf("another session: %q", why)
	}
}

func TestWhatRests(t *testing.T) {
	for name, change := range map[string]func(*projects.Terms){
		"no sign-in at the Cloud": func(t *projects.Terms) { t.SignIn = "" },
		"no sign-in for reports":  func(t *projects.Terms) { t.Reports = "" },
		"the service":             func(t *projects.Terms) { t.Services = []string{"claude"} },
	} {
		b := newBench(t)
		change(&b.terms)
		b.look.SignIn = b.terms.SignIn
		b.Use(b.terms)
		b.begin("s", "codex")
		b.looks()
		if why := b.Why("s"); why != projects.Resting {
			t.Errorf("%s: %q", name, why)
		}
	}
}
