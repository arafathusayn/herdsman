package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	"github.com/arafathusayn/herdsman/internal/cloud/surface/oauth"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/web"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

func init() { sqlite.Calls = storetest.NoNesting }

const (
	session, attempt, waiting = "__Host-herdsman-session", "__Host-herdsman-sign-in", "__Host-herdsman-tool"

	back = "https://tool.example/back"
)

type lateClock struct{ *peopletest.World }

func (c *lateClock) Now() time.Time {
	if c.World == nil {
		return time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	}
	return c.Clock.Now()
}

func ok(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// site is a Cloud with the real store, rights, guard and pages. Only Google and the clock
// are not real.
type site struct {
	*peopletest.World
	t        *testing.T
	guard    *guard.Guard
	clients  *clients.Clients
	projects *projects.Projects
	log      *bytes.Buffer
	mu       sync.Mutex // for reasons and troubles
	reasons  []people.Reason
	troubles []error
	admin    people.Subject
	// hears runs when a tool has its tokens and has not heard of them.
	hears func(people.Tokens)
	// held runs when the new tokens were looked at, before the answer goes out.
	held  func()
	fails error // What every yes gives.
}

type signIns struct {
	*people.Service
	s *site
}

func (i signIns) Redeem(ctx context.Context, code string, t people.Tool, verifier string) (people.Tokens, error) {
	out, err := i.Service.Redeem(ctx, code, t, verifier)
	if err == nil && i.s.hears != nil {
		i.s.hears(out)
	}
	return out, err
}

func (i signIns) AuthenticateMCP(ctx context.Context, access, resource string) (people.Subject, error) {
	who, err := i.Service.AuthenticateMCP(ctx, access, resource)
	if i.s.held != nil {
		i.s.held()
	}
	return who, err
}

type yes struct {
	*grants.Grants
	s *site
}

func (y yes) Agree(ctx context.Context, who people.Subject, t people.Tool, challenge string) (people.Code, error) {
	if y.s.fails != nil {
		return people.Code{}, y.s.fails
	}
	return y.Grants.Agree(ctx, who, t, challenge)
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
	dir, err := directory.New(t.Context(), rights, store.Directory(), s.Service, admins)
	ok(t, err)
	s.projects, err = projects.New(t.Context(), projects.Options{Policy: rights, Store: store.Projects(), SignIns: s.Service, IsAddress: func(string) bool { return true },
		Clock: func(context.Context) (projects.Sample, error) {
			return projects.Sample{At: s.Clock.Now(), Run: "run"}, nil
		}})
	ok(t, err)
	s.clients, err = clients.New(t.Context(), rights, store.Clients(), s.Service)
	ok(t, err)
	allowed, err := grants.New(rights, store.Grants(), s.Service, s.clients)
	ok(t, err)
	asks := oauth.NewWaiting(s.Clock.Now)
	refused := func(r people.Reason) { s.mu.Lock(); defer s.mu.Unlock(); s.reasons = append(s.reasons, r) }
	trouble := func(err error) { s.mu.Lock(); defer s.mu.Unlock(); s.troubles = append(s.troubles, err) }
	s.guard, err = guard.New(guard.Options{SignIns: s.Service, Rights: rights, Address: s.Home.String(), Log: slog.New(slog.NewJSONHandler(s.log, nil))}, append(
		web.Routes(web.Options{SignIns: s.Service, People: dir, Projects: s.projects, Full: sqlite.ErrFull, Refused: refused, Trouble: trouble, Tools: asks}),
		oauth.Routes(oauth.Options{Address: s.Home.String(), SignIns: signIns{s.Service, s}, Grants: yes{allowed, s}, Clients: s.clients, People: dir, Projects: s.projects,
			Waiting: asks, Calls: limit.New(50, 1, s.Clock.Now), Caller: func(r *http.Request) string { return r.RemoteAddr }, Refused: refused, Trouble: trouble})...)...)
	ok(t, err)
	s.admin = s.Who(s.SignIn("first"))
	return s
}

// register gives the id of a new tool.
func (s *site) register(name string, addresses ...string) string {
	s.t.Helper()
	one, err := s.clients.Add(s.t.Context(), s.admin, cloud.NewOperation(), name, addresses)
	ok(s.t, err)
	return one.ID
}

// deaf is a connection that breaks when the answer goes out.
type deaf struct{ *httptest.ResponseRecorder }

func (deaf) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func (s *site) serve(r *http.Request) *http.Response { return s.serveTo(httptest.NewRecorder(), r) }

func (s *site) serveTo(w interface {
	http.ResponseWriter
	Result() *http.Response
}, r *http.Request) *http.Response {
	func() {
		defer func() {
			if p := recover(); p != nil && p != http.ErrAbortHandler {
				panic(p)
			}
		}()
		s.guard.ServeHTTP(w, r)
	}()
	return w.Result()
}

// browser keeps cookies as a browser does.
type browser struct {
	s       *site
	cookies map[string]string
}

func (s *site) browser() *browser { return &browser{s, map[string]string{}} }

func (b *browser) send(method, target string, form url.Values, header http.Header) *http.Response {
	b.s.t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	if method == "POST" {
		r.Header.Set("Origin", b.s.Home.String())
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	maps.Copy(r.Header, header)
	for _, name := range slices.Sorted(maps.Keys(b.cookies)) {
		r.AddCookie(&http.Cookie{Name: name, Value: b.cookies[name]})
	}
	res := b.s.serve(r)
	for _, c := range res.Cookies() {
		if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode || c.MaxAge == 0 {
			b.s.t.Errorf("a cookie that is not safe: %s", c.Name)
		}
		if b.cookies[c.Name] = c.Value; c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		}
	}
	if res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		b.s.t.Errorf("%s %s: %v", method, target, res.Header)
	}
	return res
}

func (b *browser) get(target string) *http.Response {
	b.s.t.Helper()
	return b.send("GET", target, nil, nil)
}

func (b *browser) post(target string, form url.Values) *http.Response {
	b.s.t.Helper()
	return b.send("POST", target, form, nil)
}

func text(res *http.Response) string {
	var b bytes.Buffer
	_, _ = b.ReadFrom(res.Body)
	return b.String()
}

// google goes through the sign-in that a form began, and gives where the browser is sent then.
func (b *browser) google(form url.Values, subject string) string {
	b.s.t.Helper()
	page := text(b.post("/sign-in", form))
	m := regexp.MustCompile(`content="0;url=([^"]*)"`).FindStringSubmatch(page)
	if m == nil || b.cookies[attempt] == "" {
		b.s.t.Fatal(page)
	}
	v := b.s.LastVisit(people.Begun{Secret: b.cookies[attempt], Address: html.UnescapeString(m[1])}, subject).Back
	res := b.get(callback(v))
	if res.StatusCode != 303 || b.cookies[session] == "" {
		b.s.t.Fatalf("%d %v %s", res.StatusCode, res.Header, text(res))
	}
	return res.Header.Get("Location")
}

func callback(v people.Back) string {
	return web.Callback + "?" + url.Values{"state": {v.State}, "iss": {v.Issuer}, "code": {v.Code}}.Encode()
}

func (b *browser) signIn(subject string) *browser {
	b.s.t.Helper()
	if to := b.google(nil, subject); to != "/" {
		b.s.t.Fatal("after a sign-in of its own the browser is at", to)
	}
	return b
}

// tool is an AI tool of one person.
type tool struct {
	s        *site
	id, back string
	verifier string
	state    string
	tokens   tokens
}

func (s *site) tool(id string) *tool {
	return &tool{s: s, id: id, back: back, verifier: peopletest.Verifier, state: "st-1"}
}

func (x *tool) request() url.Values {
	return url.Values{"response_type": {"code"}, "client_id": {x.id}, "redirect_uri": {x.back}, "state": {x.state}, "scope": {"anything"},
		"code_challenge": {peopletest.ChallengeOf(x.verifier)}, "code_challenge_method": {"S256"}, "resource": {x.s.Home.String() + "/mcp"}}
}

func (x *tool) address() string { return "/oauth/authorize?" + x.request().Encode() }

// form is what a page of a question sends with this answer.
func form(page, answer string) url.Values {
	out := url.Values{}
	if m := regexp.MustCompile(`name="request" value="([^"]+)"`).FindStringSubmatch(page); m != nil {
		out.Set("request", m[1])
	}
	if answer != "" {
		out.Set("answer", answer)
	}
	return out
}

// answer is what a tool finds in the address that a browser brings.
func (x *tool) answer(res *http.Response) url.Values {
	x.s.t.Helper()
	to := res.Header.Get("Location")
	if res.StatusCode != 303 || !strings.HasPrefix(to, x.back+"?") {
		x.s.t.Fatalf("%d %v %s", res.StatusCode, res.Header, text(res))
	}
	q, err := url.ParseQuery(strings.TrimPrefix(to, x.back+"?"))
	ok(x.s.t, err)
	if !slices.Equal(q["iss"], []string{x.s.Home.String()}) || q.Get("state") != x.state {
		x.s.t.Errorf("the tool hears %v", q)
	}
	if body := text(res); body != "" || res.Header.Get("Referrer-Policy") != "no-referrer" {
		x.s.t.Errorf("beside the address there is %q, %v", body, res.Header)
	}
	return q
}

// ask goes to the question in a browser with a session.
func (x *tool) ask(b *browser) (page string) {
	x.s.t.Helper()
	if res := b.get(x.address()); res.StatusCode != 303 || res.Header.Get("Location") != "/oauth/consent" {
		x.s.t.Fatalf("%d %v %s", res.StatusCode, res.Header, text(res))
	}
	res := b.get("/oauth/consent")
	if page = text(res); res.StatusCode != 200 {
		x.s.t.Fatal(res.StatusCode, page)
	}
	return page
}

func (x *tool) code(b *browser) string {
	x.s.t.Helper()
	q := x.answer(b.post("/oauth/consent", form(x.ask(b), "yes")))
	if q.Get("code") == "" || q.Has("error") {
		x.s.t.Fatal(q)
	}
	return q.Get("code")
}

type tokens struct {
	Access  string `json:"access_token"`
	Renewal string `json:"refresh_token"`
	Type    string `json:"token_type"`
	Lasts   int    `json:"expires_in"`
	Error   string `json:"error"`
	Why     string `json:"error_description"`
}

func (s *site) token(form url.Values) (int, tokens) {
	s.t.Helper()
	r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	res := s.serve(r)
	var out tokens
	if err := json.Unmarshal([]byte(text(res)), &out); err != nil || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json" {
		s.t.Errorf("%v %v", err, res.Header)
	}
	// The tool hears no reason, so all of these are one answer.
	if out.Error == "invalid_grant" && out.Why != "it is not known, over, used, or was made for another request; ask the person again" {
		s.t.Errorf("a refusal says %q", out.Why)
	}
	return res.StatusCode, out
}

func (x *tool) redeem(code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {x.id}, "redirect_uri": {x.back}, "code_verifier": {x.verifier}, "resource": {x.s.Home.String() + "/mcp"}}
}

func (x *tool) renewal() url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {x.tokens.Renewal}, "client_id": {x.id}, "resource": {x.s.Home.String() + "/mcp"}}
}

// letIn does all of it.
func (x *tool) letIn(b *browser) *tool {
	x.s.t.Helper()
	x.take(x.redeem(x.code(b)))
	return x
}

func (x *tool) take(form url.Values) {
	x.s.t.Helper()
	status, got := x.s.token(form)
	if status != 200 || got.Access == "" || got.Renewal == "" || got.Type != "Bearer" || got.Lasts <= 0 || got.Lasts > 300 || got.Error != "" {
		x.s.t.Fatalf("%d %+v", status, got)
	}
	x.tokens = got
}

// reads says whether the tool can read now.
func (x *tool) reads(what string, want bool) {
	x.s.t.Helper()
	_, err := x.s.AuthenticateMCP(x.s.t.Context(), x.tokens.Access, x.s.Home.String()+"/mcp")
	if (err == nil) != want || err != nil && !errors.Is(err, people.ErrNotSignedIn) {
		x.s.t.Errorf("%s: %v", what, err)
	}
}
