package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/grants"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/limit"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/mcp"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

func init() { sqlite.Calls = storetest.NoNesting }

func ok(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type lateClock struct{ *peopletest.World }

func (c *lateClock) Now() time.Time {
	if c.World == nil {
		return time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	}
	return c.Clock.Now()
}

// site is a Cloud with the real store, rights and guard. Only Google and the clock are not
// real.
type site struct {
	*peopletest.World
	t        *testing.T
	guard    *guard.Guard
	people   *directory.Directory
	projects *projects.Projects
	grants   *grants.Grants
	tool     people.Tool
	log      *bytes.Buffer
	troubles []error
	admin    people.Subject
	// during runs in each list, before it is read. fails is what the list gives then.
	during func()
	fails  error
}

type listed struct {
	*directory.Directory
	s *site
}

func (l listed) List(ctx context.Context, who people.Subject, size int, after string) (directory.Page, error) {
	if l.s.during != nil {
		l.s.during()
	}
	if l.s.fails != nil {
		return directory.Page{}, l.s.fails
	}
	return l.Directory.List(ctx, who, size, after)
}

func newSite(t *testing.T) *site {
	t.Helper()
	folder, clock := t.TempDir(), &lateClock{}
	o := sqlite.Options{Kinds: kinds.Of(ontology.Builtin()), Actions: slices.Concat(peoplechange.Actions(), projects.Actions(), clients.Actions()), Clock: clock,
		ReceiptKey: bytes.Repeat([]byte{7}, 32), Program: "v1", Limit: 64 << 20, Reserve: 16 << 20}
	_, err := sqlite.Init(t.Context(), folder, o)
	ok(t, err)
	store, err := sqlite.Open(t.Context(), folder, o)
	ok(t, err)
	t.Cleanup(func() { _ = store.Close() })
	ok(t, store.MakeOrganisation(t.Context()))
	organisation, err := store.Organisation(t.Context())
	ok(t, err)
	changes, err := peoplechange.New(store.Joined(), organisation)
	ok(t, err)
	admins, err := peoplechange.NewAdmins(store.People(), changes)
	ok(t, err)
	s := &site{t: t, log: new(bytes.Buffer)}
	s.World = peopletest.NewWorld(t, peopletest.Fixture{Store: store.People(), Changes: changes, Rights: store,
		Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }})
	clock.World = s.World
	settings := s.Options()
	settings.Admins, settings.Rights = changes, store
	s.Service, err = people.New(settings)
	ok(t, err)
	rights, err := guard.Table()
	ok(t, err)
	registered, err := clients.New(t.Context(), rights, store.Clients(), s.Service)
	ok(t, err)
	s.grants, err = grants.New(rights, store.Grants(), s.Service, registered)
	ok(t, err)
	s.people, err = directory.New(t.Context(), rights, store.Directory(), s.Service, admins)
	ok(t, err)
	s.projects, err = projects.New(t.Context(), projects.Options{Policy: rights, Store: store.Projects(), SignIns: s.Service, IsAddress: func(string) bool { return true },
		Clock: func(context.Context) (projects.Sample, error) {
			return projects.Sample{At: s.Clock.Now(), Run: "run"}, nil
		}})
	ok(t, err)
	s.guard, err = guard.New(guard.Options{SignIns: s.Service, Rights: rights, Address: s.Home.String(), Log: slog.New(slog.NewJSONHandler(s.log, nil))},
		mcp.Routes(mcp.Options{People: listed{s.people, s}, Projects: s.projects, Calls: limit.New(100, 1, s.Clock.Now), About: "/.well-known/about", Version: "v1",
			Trouble: func(err error) { s.troubles = append(s.troubles, err) }})...)
	ok(t, err)
	v := s.Visit("first")
	v.Proof.Email = peopletest.FirstEmail
	session, err := s.FinishBrowser(t.Context(), v.Secret, v.Back)
	ok(t, err)
	s.admin, err = s.AuthenticateBrowser(t.Context(), session.Secret)
	ok(t, err)
	one, err := registered.Add(t.Context(), s.admin, cloud.NewOperation(), "Helper", []string{peopletest.Tool.Redirect})
	ok(t, err)
	s.tool = people.Tool{Client: one.ID, Redirect: peopletest.Tool.Redirect, Resource: peopletest.Tool.Resource}
	return s
}

// Agree is the yes of somebody at the page of the Cloud.
func (s *site) Agree(who people.Subject) people.Code {
	s.t.Helper()
	code, err := s.grants.Agree(s.t.Context(), who, s.tool, peopletest.ChallengeOf(peopletest.Verifier))
	ok(s.t, err)
	return code
}

// LetIn gives the tokens of a tool for somebody.
func (s *site) LetIn(subject string) people.Tokens {
	s.t.Helper()
	got, err := s.Redeem(s.t.Context(), s.Agree(s.InBrowser(subject)).Secret, s.tool, peopletest.Verifier)
	ok(s.t, err)
	return got
}

func (s *site) project(name string, members ...people.Subject) string {
	s.t.Helper()
	p, err := s.projects.Create(s.t.Context(), s.admin, cloud.NewOperation(), name)
	ok(s.t, err)
	for _, who := range members {
		ok(s.t, s.projects.AddMember(s.t.Context(), s.admin, cloud.NewOperation(), p.ID, who.Person()))
	}
	return p.ID
}

// through is a tool of somebody.
func (s *site) through(who people.Subject) *caller {
	s.t.Helper()
	got, err := s.Redeem(s.t.Context(), s.Agree(who).Secret, s.tool, peopletest.Verifier)
	ok(s.t, err)
	return s.caller(got.Access)
}

// caller is an AI tool that speaks the newest revision, unless a test changes something.
type caller struct {
	s     *site
	token string
}

func (s *site) caller(token string) *caller { return &caller{s, token} }

const (
	modern  = "2026-07-28"
	earlier = "2025-11-25"
	meta    = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
)

type reply struct {
	status int
	header http.Header
	body   string
	Result map[string]json.RawMessage `json:"result"`
	ID     json.RawMessage            `json:"id"`
	Error  struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// send sends a body as it is. A header without a value is left out.
func (c *caller) send(body string, header ...string) (out reply) {
	c.s.t.Helper()
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	for _, one := range header {
		name, value, _ := strings.Cut(one, ": ")
		if value == "" {
			r.Header.Del(name)
		} else {
			r.Header.Add(name, value)
		}
	}
	w := httptest.NewRecorder()
	c.s.guard.ServeHTTP(w, r)
	out.status, out.header, out.body = w.Code, w.Header(), w.Body.String()
	if out.body != "" {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Header().Get("Content-Type") != "application/json" {
			c.s.t.Errorf("%v %v %s", err, w.Header(), out.body)
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Mcp-Session-Id") != "" {
		c.s.t.Error(w.Header())
	}
	return out
}

func headers(method, name string) []string {
	return []string{"MCP-Protocol-Version: " + modern, "Mcp-Method: " + method, "Mcp-Name: " + name}
}

// call calls a tool with these arguments in the newest revision.
func (c *caller) call(name, arguments string) reply {
	c.s.t.Helper()
	return c.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+arguments+`,`+meta+`}}`, headers("tools/call", name)...)
}

// rows gives what a call shows: the names or emails, sorted, and the mark of the next page.
func (c *caller) rows(name, arguments string) (out []string, next string) {
	c.s.t.Helper()
	got := c.call(name, arguments)
	var shown, again struct {
		People   []struct{ ID, Email string }
		Projects []struct{ ID, Name string }
		Next     string `json:"next_page_token"`
	}
	var content []struct{ Type, Text string }
	ok(c.s.t, json.Unmarshal(got.Result["content"], &content))
	if got.status != 200 || string(got.Result["isError"]) != "false" || len(content) != 1 || content[0].Type != "text" {
		c.s.t.Fatalf("%d %s", got.status, got.body)
	}
	ok(c.s.t, json.Unmarshal(got.Result["structuredContent"], &shown))
	ok(c.s.t, json.Unmarshal([]byte(content[0].Text), &again))
	if len(shown.People) != len(again.People) || len(shown.Projects) != len(again.Projects) || shown.Next != again.Next {
		c.s.t.Errorf("the text says something else: %s", got.body)
	}
	for _, p := range shown.People {
		out = append(out, p.Email)
	}
	for _, p := range shown.Projects {
		out = append(out, p.Name)
	}
	slices.Sort(out)
	return out, shown.Next
}
