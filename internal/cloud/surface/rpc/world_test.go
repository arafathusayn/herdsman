package rpc_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
)

func init() { sqlite.Calls = storetest.NoNesting }

// lateClock lets the store be opened before the world brings its clock.
type lateClock struct{ clock *peopletest.Clock }

func (c *lateClock) Now() time.Time { return c.clock.Now() }

// site is a Cloud with the real store, rights, guard and HTTP. Only Google and the clock
// are not real.
type site struct {
	*peopletest.World
	t        *testing.T
	folder   string
	store    *sqlite.Store
	admins   *peoplechange.Admins
	guard    *guard.Guard
	answers  *directory.Directory
	projects *projects.Projects
	figures  *figures.Figures
	work     *usage.Projects
	measure  figures.Measure
	server   *httptest.Server
	troubles []error
	secret   string            // of the client for programs on a computer
	ids      map[string]string // person by name
	tokens   map[string]people.Tokens
	orders   int
	given    people.Tokens                 // by the last call over HTTP that gives some
	before   func()                        // runs before each use case, when it is there
	after    func()                        // runs after each one, within the handler
	handled  func()                        // runs after each handler, before the guard looks again
	exchange *cloudv1beta1.ExchangeRequest // of a sign-in that a test prepared
}

func noError(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newSite is a site with nobody in it.
func newSite(t *testing.T) *site { t.Helper(); return empty.copy(t) }

var empty = &model{build: func(t *testing.T) *site { return siteOf(t, 0) }}

// options are those of a store that takes so many bytes. 0 is the usual number.
func options(clock sqlite.Clock, limit int64) sqlite.Options {
	return sqlite.Options{Kinds: kinds.Of(ontology.Builtin()), Actions: slices.Concat(peoplechange.Actions(), projects.Actions(), clients.Actions()), Clock: clock, ReceiptKey: bytes.Repeat([]byte{7}, 32), Program: "v1", Limit: limit, Reserve: limit / 3}
}

// siteOf makes one from nothing.
func siteOf(t *testing.T, limit int64) *site {
	t.Helper()
	folder, clock := t.TempDir(), new(peopletest.Clock)
	_, err := sqlite.Init(t.Context(), folder, options(clock, limit))
	noError(t, err)
	store, err := sqlite.Open(t.Context(), folder, options(clock, limit))
	noError(t, err)
	noError(t, errors.Join(store.MakeOrganisation(t.Context()), store.Close()))
	return siteAt(t, folder, limit)
}

// siteAt opens the site of a folder.
func siteAt(t *testing.T, folder string, limit int64) *site {
	t.Helper()
	clock := &lateClock{new(peopletest.Clock)}
	store, err := sqlite.Open(t.Context(), folder, options(clock, limit))
	noError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	organisation, err := store.Organisation(t.Context())
	noError(t, err)
	port, err := peoplechange.New(store.Joined(), organisation)
	noError(t, err)
	s := &site{t: t, folder: folder, store: store, measure: rpc.Measure(), ids: map[string]string{}, tokens: map[string]people.Tokens{}}
	s.admins, err = peoplechange.NewAdmins(store.People(), port)
	noError(t, err)
	s.World = peopletest.NewWorld(t, peopletest.Fixture{Store: store.People(), Changes: port,
		Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }})
	clock.clock = s.Clock
	o := s.Options()
	o.Admins, o.Rights = port, store
	s.Service, err = people.New(o)
	noError(t, err)
	s.startWork("clock_1")
	s.serve(s.Service, store.Directory())
	return s
}

// startWork begins a run of the Cloud's clock, as a server does before it listens.
func (s *site) startWork(run string) {
	s.t.Helper()
	var err error
	s.work, err = usagetest.Start(s.t.Context(), s.store.Usage(), func() (time.Time, error) { return s.Clock.Now(), nil },
		usage.ClockReading{Boot: run, Wall: s.Clock.Now(), Elapsed: s.Clock.Elapsed()}, run)
	noError(s.t, err)
}

// serve starts the server with these sign-ins and this store of the answers.
func (s *site) serve(signIns *people.Service, answers directory.Store) {
	s.t.Helper()
	rights, err := guard.Table()
	noError(s.t, err)
	dir, err := directory.New(s.t.Context(), rights, answers, signIns, s.admins)
	noError(s.t, err)
	s.answers = dir
	s.projects, err = projects.New(s.t.Context(), projects.Options{Policy: rights, Store: s.store.Projects(), SignIns: signIns, IsAddress: rpc.IsAddress,
		Clock: func(ctx context.Context) (projects.Sample, error) {
			now, err := s.work.Sample(ctx)
			return projects.Sample{At: now.Server, Run: now.Clock}, err
		}})
	noError(s.t, err)
	s.figures, err = figures.New(s.t.Context(), figures.Options{Policy: rights, Store: s.store.Figures(), SignIns: signIns, Measure: s.measure,
		Rules: func() *usage.Projects { return s.work }})
	noError(s.t, err)
	tools, err := clients.New(s.t.Context(), rights, s.store.Clients(), signIns)
	noError(s.t, err)
	routes := rpc.Routes(rpc.Options{
		About: rpc.About{Installation: "installation_1", Address: s.Home.String(), Version: "v1", Issuer: "https://google.example", ClientID: "desktop", Domain: "example.org"},
		ClientSecret: func(id string) string {
			if id == "desktop" {
				return s.secret
			}
			return ""
		},
		SignIns: noting{signIns, s}, People: around{dir, s}, Projects: s.projects, Figures: s.figures, Clients: tools, Full: sqlite.ErrFull, Trouble: func(err error) { s.troubles = append(s.troubles, err) },
	})
	for i, route := range routes {
		routes[i].Handler = func(w http.ResponseWriter, r *http.Request, who people.Subject) {
			route.Handler(w, r, who)
			if s.handled != nil {
				s.handled()
			}
		}
	}
	s.guard, err = guard.New(guard.Options{SignIns: signIns, Rights: rights, Log: slog.New(slog.DiscardHandler), Missing: rpc.Missing}, routes...)
	noError(s.t, err)
	if s.server != nil {
		s.server.Close()
	}
	s.server = httptest.NewServer(s.guard)
	s.t.Cleanup(s.server.Close)
}

// step runs one use case between the two hooks.
func step[T any](s *site, fn func() (T, error)) (T, error) {
	if s.before != nil {
		s.before()
	}
	out, err := fn()
	if s.after != nil {
		s.after()
	}
	return out, err
}

func plain(s *site, fn func() error) error {
	_, err := step(s, func() (struct{}, error) { return struct{}{}, fn() })
	return err
}

// noting keeps the tokens that a call gives, also when nobody hears of them.
type noting struct {
	*people.Service
	s *site
}

func (n noting) keep(fn func() (people.Tokens, error)) (people.Tokens, error) {
	out, err := fn()
	if err == nil {
		n.s.given = out
	}
	return out, err
}

func (n noting) Exchange(ctx context.Context, challenge, token, computer string) (people.Tokens, error) {
	return n.keep(func() (people.Tokens, error) { return n.Service.Exchange(ctx, challenge, token, computer) })
}

func (n noting) Renew(ctx context.Context, renewal string) (people.Tokens, error) {
	return n.keep(func() (people.Tokens, error) {
		return step(n.s, func() (people.Tokens, error) { return n.Service.Renew(ctx, renewal) })
	})
}

func (n noting) Extend(ctx context.Context, renewal, token string) (people.Tokens, error) {
	return n.keep(func() (people.Tokens, error) {
		return step(n.s, func() (people.Tokens, error) { return n.Service.Extend(ctx, renewal, token) })
	})
}

// around puts the hooks around what is asked about people.
type around struct {
	People rpc.People // With a name, so that a new call has to come here too.
	s      *site
}

func (a around) WhoAmI(ctx context.Context, who people.Subject) (directory.Me, error) {
	return step(a.s, func() (directory.Me, error) { return a.People.WhoAmI(ctx, who) })
}

func (a around) List(ctx context.Context, who people.Subject, size int, after string) (directory.Page, error) {
	return step(a.s, func() (directory.Page, error) { return a.People.List(ctx, who, size, after) })
}

func (a around) Remove(ctx context.Context, who people.Subject, operation, person string) error {
	return plain(a.s, func() error { return a.People.Remove(ctx, who, operation, person) })
}

func (a around) TakeBack(ctx context.Context, who people.Subject, operation, person string) error {
	return plain(a.s, func() error { return a.People.TakeBack(ctx, who, operation, person) })
}

func (a around) EndAccess(ctx context.Context, who people.Subject, operation, person string) error {
	return plain(a.s, func() error { return a.People.EndAccess(ctx, who, operation, person) })
}

func (a around) Purge(ctx context.Context, who people.Subject, operation, person string) error {
	return plain(a.s, func() error { return a.People.Purge(ctx, who, operation, person) })
}

func (a around) Grant(ctx context.Context, who people.Subject, operation, person string) error {
	return plain(a.s, func() error { return a.People.Grant(ctx, who, operation, person) })
}

func (a around) Revoke(ctx context.Context, who people.Subject, operation, person string) error {
	return plain(a.s, func() error { return a.People.Revoke(ctx, who, operation, person) })
}

// enter signs somebody in. The first one is the first admin.
func (s *site) enter(name string) {
	s.t.Helper()
	challenge := s.Challenge()
	proof := s.Proof(name, s.Home.Nonce(challenge))
	if name == "admin" {
		proof.Email = peopletest.FirstEmail
	}
	tokens, err := s.Service.Exchange(s.t.Context(), challenge, s.Google.Token(proof), peopletest.Computer)
	noError(s.t, err)
	who, err := s.Authenticate(s.t.Context(), tokens.Access)
	noError(s.t, err)
	s.ids[name], s.tokens[name] = who.Person(), tokens
}

func (s *site) project(id string) {
	s.t.Helper()
	noError(s.t, s.store.Write(s.t.Context(), func(tx sqlite.Tx) error { return tx.AddNode(graph.Node{ID: id, Kind: "project"}) }))
}

func (s *site) link(kind, name, project string) {
	s.t.Helper()
	s.linkID(kind, s.ids[name], project)
}

func (s *site) unlink(kind, name, project string) {
	s.t.Helper()
	s.order("link.end", kind, s.ids[name], project)
}

func (s *site) linkID(kind, person, project string) {
	s.t.Helper()
	s.order("link.add", kind, person, project)
}

// order makes a change of the setup, which nobody is asked about.
func (s *site) order(action, kind, person, project string) {
	s.t.Helper()
	s.orders++
	n := strconv.Itoa(s.orders)
	op, err := operation.New("setup", "setup", n, []byte(n))
	noError(s.t, err)
	_, err = s.store.Changes().Do(s.t.Context(), op, receipt.Change{Action: action, Actor: "setup", Rule: "setup",
		IDs: map[string]string{"link": "link_" + n, "kind": kind, "from": person, "to": project}})
	noError(s.t, err)
}

// model is a site that was made once. Each test gets a copy of its files, which costs much
// less than to sign everybody in again.
type model struct {
	build func(*testing.T) *site
	once  sync.Once
	files map[string][]byte
	made  *site
}

func (m *model) copy(t *testing.T) *site {
	t.Helper()
	m.once.Do(func() {
		made := m.build(t)
		noError(t, made.store.Close())
		files := map[string][]byte{}
		noError(t, filepath.WalkDir(made.folder, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			name, err := filepath.Rel(made.folder, path)
			if err == nil {
				files[name], err = os.ReadFile(path)
			}
			return err
		}))
		m.made, m.files = made, files
	})
	if m.files == nil {
		t.Fatal("the model could not be made")
	}
	folder := t.TempDir()
	for name, text := range m.files {
		path := filepath.Join(folder, name)
		noError(t, errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, text, 0o600)))
	}
	s := siteAt(t, folder, 0)
	s.ids, s.tokens, s.orders = maps.Clone(m.made.ids), maps.Clone(m.made.tokens), m.made.orders
	return s
}

// full is the site of the table of rights: an admin, somebody of each role in the orchard,
// somebody whom the changes are about, and one who is in another project.
func full(t *testing.T) *site { t.Helper(); return fullModel.copy(t) }

var fullModel = &model{build: func(t *testing.T) *site {
	s := newSite(t)
	s.project("project_orchard")
	s.project("project_meadow")
	for _, name := range []string{"admin", "lead", "member", "target", "outsider"} {
		s.enter(name)
	}
	s.link("admin_of", "lead", "project_orchard")
	s.link("member_of", "member", "project_orchard")
	s.link("member_of", "target", "project_orchard")
	s.link("member_of", "outsider", "project_meadow")
	return s
}}

// bearer sends a token as it is, unlike the client of the SDK, which looks after it.
type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.token != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (s *site) as(name string) *http.Client {
	return &http.Client{Transport: &binding.Transport{Base: bearer{s.tokens[name].Access}}}
}

func (s *site) people(name string) cloudv1beta1.PeopleService {
	return cloudv1beta1.NewPeopleServiceClient(s.as(name), s.server.URL)
}

func (s *site) sessions(name string) cloudv1beta1.SessionService {
	return cloudv1beta1.NewSessionServiceClient(s.as(name), s.server.URL)
}

// change calls one of the changes of people.
func (s *site) change(name, method, operation, person string) (cloud.Code, *cloudv1beta1.Change) {
	s.t.Helper()
	var err error
	var out interface{ GetChange() *cloudv1beta1.Change }
	switch c, ctx := s.people(name), s.t.Context(); method {
	case "GrantPlatformAdmin":
		out, err = c.GrantPlatformAdmin(ctx, &cloudv1beta1.GrantPlatformAdminRequest{OperationId: operation, PersonId: person})
	case "RevokePlatformAdmin":
		out, err = c.RevokePlatformAdmin(ctx, &cloudv1beta1.RevokePlatformAdminRequest{OperationId: operation, PersonId: person})
	case "EndAccess":
		out, err = c.EndAccess(ctx, &cloudv1beta1.EndAccessRequest{OperationId: operation, PersonId: person})
	case "RemovePerson":
		out, err = c.RemovePerson(ctx, &cloudv1beta1.RemovePersonRequest{OperationId: operation, PersonId: person})
	case "TakeBackPerson":
		out, err = c.TakeBackPerson(ctx, &cloudv1beta1.TakeBackPersonRequest{OperationId: operation, PersonId: person})
	case "PurgePerson":
		out, err = c.PurgePerson(ctx, &cloudv1beta1.PurgePersonRequest{OperationId: operation, PersonId: person})
	default:
		s.t.Fatal("no call", method)
	}
	if err != nil {
		if cloud.CodeOf(err) == "" {
			s.t.Fatalf("%s of %s: an error without a code: %v", method, name, err)
		}
		return cloud.CodeOf(err), nil
	}
	return "", out.GetChange()
}

func (s *site) audit() []entry {
	s.t.Helper()
	var out []entry
	noError(s.t, s.store.Read(s.t.Context(), func(v sqlite.View) (err error) { out, err = v.Audit(1 << 20); return err }))
	return out
}

type entry = audit.Entry

func (s *site) email(name string) string {
	if name == "admin" {
		return peopletest.FirstEmail
	}
	return name + "@example.org"
}
