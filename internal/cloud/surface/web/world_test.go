package web_test

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/web"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

func init() { sqlite.Calls = storetest.NoNesting }

func options(clock sqlite.Clock) sqlite.Options {
	return sqlite.Options{Kinds: kinds.Of(ontology.Builtin()), Actions: slices.Concat(peoplechange.Actions(), projects.Actions()), Clock: clock,
		ReceiptKey: bytes.Repeat([]byte{7}, 32), Program: "v1", Limit: 64 << 20, Reserve: 16 << 20}
}

// newSite is a site with nobody in it.
func newSite(t *testing.T) *site {
	t.Helper()
	folder := t.TempDir()
	_, err := sqlite.Init(t.Context(), folder, options(&lateClock{}))
	ok(t, err)
	store, err := sqlite.Open(t.Context(), folder, options(&lateClock{}))
	ok(t, err)
	ok(t, store.MakeOrganisation(t.Context()))
	ok(t, store.Close())
	return siteAt(t, folder)
}

func siteAt(t *testing.T, folder string) *site {
	t.Helper()
	clock := &lateClock{}
	store, err := sqlite.Open(t.Context(), folder, options(clock))
	ok(t, err)
	t.Cleanup(func() { _ = store.Close() })
	organisation, err := store.Organisation(t.Context())
	ok(t, err)
	changes, err := peoplechange.New(store.Joined(), organisation)
	ok(t, err)
	admins, err := peoplechange.NewAdmins(store.People(), changes)
	ok(t, err)
	s := &site{t: t, log: new(bytes.Buffer), folder: folder, store: store, browsers: map[string]*browser{}, ids: map[string]string{}}
	s.World = peopletest.NewWorld(t, peopletest.Fixture{Store: store.People(), Changes: changes, Rights: store,
		Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }})
	clock.World = s.World
	o := s.Options()
	o.Admins = changes // So that the first admin is a real one.
	s.Service, err = people.New(o)
	ok(t, err)
	s.work, err = usagetest.Start(t.Context(), store.Usage(), func() (time.Time, error) { return s.Clock.Now(), nil },
		usage.ClockReading{Boot: "clock_1", Wall: s.Clock.Now(), Elapsed: s.Clock.Elapsed()}, "clock_1")
	ok(t, err)
	rights, err := guard.Table()
	ok(t, err)
	s.dir, err = directory.New(t.Context(), rights, store.Directory(), s.Service, admins)
	ok(t, err)
	s.projects, err = projects.New(t.Context(), projects.Options{Policy: rights, Store: store.Projects(), SignIns: s.Service, IsAddress: rpc.IsAddress,
		Clock: func(ctx context.Context) (projects.Sample, error) {
			now, err := s.work.Sample(ctx)
			return projects.Sample{At: now.Server, Run: now.Clock}, err
		}})
	ok(t, err)
	used, err := figures.New(t.Context(), figures.Options{Policy: rights, Store: store.Figures(), SignIns: s.Service, Measure: rpc.Measure(), Rules: func() *usage.Projects { return s.work }})
	ok(t, err)
	s.guard, err = guard.New(guard.Options{SignIns: s.Service, Rights: rights, Address: s.Home.String(), Log: slog.New(slog.NewJSONHandler(s.log, nil))}, web.Routes(web.Options{
		SignIns: signIns{s.Service, s}, People: answers{s.dir, s}, Projects: s.projects, Figures: used, Full: sqlite.ErrFull,
		Refused: func(r people.Reason) { s.reasons = append(s.reasons, r) }, Trouble: func(err error) { s.troubles = append(s.troubles, err) },
	})...)
	ok(t, err)
	return s
}

// The people of the full site. The names of two things have markup in them.
//
//	admin     is the admin of the Cloud, and in no project
//	lead      is the admin of the orchard
//	member    is in the orchard
//	target    is in the orchard, and the changes are about them
//	outsider  is in the meadow
//	loner     is in no project
//	removed   was removed from the Cloud, and with that from the orchard
//	ended     had their access ended, and has the cookie from before
var (
	active  = []string{"outsider", "loner", "member", "target", "lead", "admin"}
	callers = append([]string{"stranger", "removed", "ended"}, active...)
	places  = []string{"orchard", "meadow", "desert"}
	names   = map[string]string{"orchard": `Orchard <img src=x onerror=alert(1)> & "sons"`, "meadow": "Meadow", "desert": "Desert"}
	address = map[string]string{"orchard": "git.example.org/team/orchard", "meadow": "git.example.org/team/meadow"}
)

func emailOf(name string) string {
	switch name {
	case "admin":
		return peopletest.FirstEmail
	case "target":
		return `<b>target</b>@example.org`
	}
	return name + "@example.org"
}

// who is somebody as the use cases know them.
func (s *site) who(name string) people.Subject {
	s.t.Helper()
	who, err := s.AuthenticateBrowser(s.t.Context(), s.browsers[name].cookies[session])
	ok(s.t, err)
	return who
}

func (s *site) enter(name string) {
	s.t.Helper()
	s.browsers[name] = s.browser()
	s.browsers[name].signIn(name)
	s.ids[name] = s.who(name).Person()
}

func (s *site) add(project, person string) {
	s.t.Helper()
	ok(s.t, s.projects.AddMember(s.t.Context(), s.who("admin"), cloud.NewOperation(), s.ids[project], s.ids[person]))
}

// model is the full site, which is made once. Each test gets a copy of its files.
var model struct {
	once    sync.Once
	files   map[string][]byte
	ids     map[string]string
	cookies map[string]map[string]string
	spent   time.Duration
}

func build(t *testing.T) {
	s := newSite(t)
	began := s.Clock.Now()
	for _, name := range []string{"admin", "lead", "member", "target", "outsider", "loner", "removed", "ended"} {
		s.enter(name)
	}
	admin := s.who("admin")
	for _, place := range places {
		p, err := s.projects.Create(t.Context(), admin, cloud.NewOperation(), names[place])
		ok(t, err)
		s.ids[place] = p.ID
		if address[place] != "" {
			r, err := s.projects.AddRepository(t.Context(), admin, cloud.NewOperation(), p.ID, address[place])
			ok(t, err)
			s.ids["repository of "+place] = r.ID
		}
	}
	for _, name := range []string{"lead", "member", "target", "removed", "ended"} {
		s.add("orchard", name)
	}
	s.add("meadow", "outsider")
	ok(t, s.projects.Appoint(t.Context(), admin, cloud.NewOperation(), s.ids["orchard"], s.ids["lead"]))
	s.Clock.Add(time.Second)
	ok(t, s.dir.Remove(t.Context(), admin, cloud.NewOperation(), s.ids["removed"]))
	ok(t, s.dir.EndAccess(t.Context(), admin, cloud.NewOperation(), s.ids["ended"]))
	s.Clock.Add(time.Second)
	ok(t, s.store.Close())
	files := map[string][]byte{}
	ok(t, filepath.WalkDir(s.folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(s.folder, path)
		if err == nil {
			files[name], err = os.ReadFile(path)
		}
		return err
	}))
	model.cookies = map[string]map[string]string{}
	for name, b := range s.browsers {
		model.cookies[name] = b.cookies
	}
	model.files, model.ids, model.spent = files, s.ids, s.Clock.Now().Sub(began)
}

func full(t *testing.T) *site {
	t.Helper()
	model.once.Do(func() { build(t) })
	if model.files == nil {
		t.Fatal("the model could not be made")
	}
	folder := t.TempDir()
	for name, text := range model.files {
		path := filepath.Join(folder, name)
		ok(t, os.MkdirAll(filepath.Dir(path), 0o700))
		ok(t, os.WriteFile(path, text, 0o600))
	}
	s := siteAt(t, folder)
	s.Clock.Add(model.spent)
	s.ids = maps.Clone(model.ids)
	for name, cookies := range model.cookies {
		s.browsers[name] = &browser{s, maps.Clone(cookies)}
	}
	s.browsers["stranger"] = s.browser()
	return s
}

// state is everything that a page can change, read past the pages.
func (s *site) state() string {
	s.t.Helper()
	var out strings.Builder
	line := func(parts ...string) { out.WriteString(strings.Join(parts, " ") + "\n") }
	ctx, admin := s.t.Context(), s.who("admin")
	all, err := s.dir.List(ctx, admin, 0, "")
	ok(s.t, err)
	for _, p := range all.People {
		line(p.ID, string(p.State), strconv.FormatBool(p.PlatformAdmin != nil && *p.PlatformAdmin), p.Ended.String())
	}
	things, _, err := s.projects.List(ctx, admin, 0, "")
	ok(s.t, err)
	for _, p := range things {
		line(p.ID, p.Name)
		members, _, err := s.projects.Members(ctx, admin, p.ID, 0, "")
		ok(s.t, err)
		for _, m := range members {
			line(" ", m.Person, strconv.FormatBool(m.Admin))
		}
		repositories, _, err := s.projects.Repositories(ctx, admin, p.ID, 0, "")
		ok(s.t, err)
		for _, r := range repositories {
			line(" ", r.ID, r.Address)
		}
	}
	return out.String()
}

// table is rights.txt as this test reads it, by itself and not with the loader.
type table struct {
	cells     map[string]map[string]string
	lastAdmin []string
}

func readTable(t *testing.T) table {
	t.Helper()
	raw, err := os.ReadFile("../../access/rights.txt")
	ok(t, err)
	out := table{cells: map[string]map[string]string{}}
	for line := range strings.Lines(string(raw)) {
		f := strings.Fields(line)
		switch {
		case len(f) == 10 && f[0] == "action":
			out.cells[f[1]] = map[string]string{"kind": f[2], "": "no", "admin": f[4], "lead": f[5], "member": f[6], "owner": f[7], "channels": f[8], "receipt": f[9]}
		case len(f) == 4 && f[0] == "forbid" && f[2] == "last-platform-admin":
			out.lastAdmin = strings.Split(f[3], ",")
		}
	}
	if len(out.cells) < 30 || out.cells["person.read"]["kind"] != "read" || len(out.lastAdmin) == 0 {
		t.Fatalf("the table was not read: %d actions, %v", len(out.cells), out.lastAdmin)
	}
	return out
}

var placeOf = map[string]string{"lead": "orchard", "member": "orchard", "target": "orchard", "outsider": "meadow", "ended": "orchard"}

// role is the row of the table for somebody in one project.
func role(who, place string) string {
	switch {
	case !slices.Contains(active, who):
		return ""
	case who == "admin":
		return "admin"
	case place == "" || placeOf[who] != place:
		return ""
	case who == "lead":
		return "lead"
	}
	return "member"
}

// says is what the cells give somebody over the web in a project, about a thing of somebody.
// Without a project it is about what is in none.
func (r table) says(action, who, place, owner string) bool {
	cells := r.cells[action]
	if cells == nil || !slices.Contains(strings.Split(cells["channels"], ","), "web") || !slices.Contains(active, who) {
		return false
	}
	return cells[role(who, place)] == "yes" || who == owner && cells["owner"] == "yes"
}

// about is the same for a thing of a person, who is in the projects that they are in.
func (r table) about(action, who, whom string) bool {
	place := placeOf[whom]
	if strings.HasPrefix(action, "rights.") || strings.HasPrefix(action, "platform_admin.") {
		place = "" // What somebody may do is in no project.
	}
	return r.says(action, who, place, whom)
}

func (s *site) audit() (out []audit.Entry, err error) {
	err = s.store.Read(s.t.Context(), func(v sqlite.View) (err error) { out, err = v.Audit(1 << 20); return err })
	return out, err
}

// stays says that the rule about the last admin refuses this.
func (r table) stays(action, whom string) bool {
	return whom == "admin" && slices.Contains(r.lastAdmin, action)
}
