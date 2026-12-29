package guard_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

// rights are the actions of a test. Those of a change begin with an exclamation mark.
type rights []string

func (rights) Changes(action string) bool { return strings.HasPrefix(action, "!") }

func (r rights) Known(action string) bool { return slices.Contains(r, action) }

func hello(w http.ResponseWriter, r *http.Request, who people.Subject) {
	_, _ = io.WriteString(w, "hello "+who.Person()+r.Header.Get("Authorization"))
}

func route(path string, rule guard.Rule, h guard.Handler) guard.Route {
	return guard.Route{Method: "GET", Path: path, Rule: rule, Handler: h}
}

type cloud struct {
	*peopletest.World
	*guard.Guard
	log *bytes.Buffer
}

// newCloud serves /open, /in and /usage, and what else is given.
func newCloud(t *testing.T, more ...guard.Route) cloud {
	t.Helper()
	w, log := peopletest.NewWorld(t, peopletest.OnMemory(memory.New())), new(bytes.Buffer)
	routes := append(more, route("/open", guard.Open("a test"), hello), route("/in", guard.SignedIn("project.read"), hello), route("/usage", guard.Usage("usage.add"), hello))
	g, err := guard.New(guard.Options{SignIns: w.Service, Rights: rights{"project.read", "!change", "usage.add"}, Log: slog.New(slog.NewJSONHandler(log, nil))}, routes...)
	if err != nil {
		t.Fatal(err)
	}
	return cloud{w, g, log}
}

func (c cloud) get(path string, authorization ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header["Authorization"] = authorization
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	return w
}

func (c cloud) signIn(t *testing.T) (access, person string) {
	t.Helper()
	challenge, err := c.Service.Challenge()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Service.Exchange(t.Context(), challenge, c.Google.Token(c.proof(c.Home.Nonce(challenge))), c.Computer)
	if err != nil {
		t.Fatal(err)
	}
	who, err := c.Service.Authenticate(t.Context(), out.Access)
	if err != nil {
		t.Fatal(err)
	}
	return out.Access, who.Person()
}

func (c cloud) proof(nonce string) people.Proof {
	now := c.Clock.Now()
	return people.Proof{Identity: people.Identity{Issuer: peopletest.Issuer, Subject: "ada"}, Email: "ada@example.org", Client: peopletest.Client, Nonce: nonce, Issued: now, Expires: now.Add(people.Tolerance * 60)}
}

func TestARouteWithoutARuleIsNotServed(t *testing.T) {
	c := newCloud(t)
	whole := guard.Options{SignIns: c.Service, Rights: rights{"project.read"}, Log: slog.New(slog.DiscardHandler)}
	for name, x := range map[string]struct {
		o      guard.Options
		routes []guard.Route
		want   string
	}{
		"no rule":             {whole, []guard.Route{route("/x", guard.Rule{}, hello)}, "names no rule"},
		"open without reason": {whole, []guard.Route{route("/x", guard.Open(""), hello)}, "does not say why"},
		"no action":           {whole, []guard.Route{route("/x", guard.SignedIn(), hello)}, "names no action"},
		"unknown action":      {whole, []guard.Route{route("/x", guard.SignedIn("project.read", "project.eat"), hello)}, "do not know"},
		"unknown for usage":   {whole, []guard.Route{route("/x", guard.Usage("eat"), hello)}, "do not know"},
		"no sign-ins":         {guard.Options{Rights: whole.Rights, Log: whole.Log}, []guard.Route{route("/x", guard.SignedIn("project.read"), hello)}, "nobody here"},
		"no rights":           {guard.Options{SignIns: c.Service, Log: whole.Log}, []guard.Route{route("/x", guard.SignedIn("project.read"), hello)}, "nobody here"},
		"no handler":          {whole, []guard.Route{route("/x", guard.Open("x"), nil)}, "no handler"},
		"no method":           {whole, []guard.Route{{Path: "/x", Rule: guard.Open("x"), Handler: hello}}, "method"},
		"a limit below zero":  {whole, []guard.Route{{Method: "GET", Path: "/x", Rule: guard.Open("x"), Handler: hello, MaxBody: -1}}, "below zero"},
		"no path":             {whole, []guard.Route{route("", guard.Open("x"), hello)}, "path"},
		"an odd path":         {whole, []guard.Route{route("/a b", guard.Open("x"), hello)}, "plain"},
		"twice":               {whole, []guard.Route{route("/x", guard.Open("x"), hello), route("/x", guard.SignedIn("project.read"), hello)}, "twice"},
		"no log":              {guard.Options{}, nil, "log"},
	} {
		if g, err := guard.New(x.o, x.routes...); err == nil || g != nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOnlyTheRightTokenGetsThrough(t *testing.T) {
	c := newCloud(t)
	access, person := c.signIn(t)
	google := c.Google.Token(c.proof(""))
	for name, x := range map[string]struct {
		path   string
		header []string
		status int
		body   string
	}{
		"open":                    {"/open", nil, 200, "hello "},
		"open ignores a token":    {"/open", []string{"Bearer " + access}, 200, "hello "},
		"signed in":               {"/in", []string{"Bearer " + access}, 200, "hello " + person},
		"any case of the scheme":  {"/in", []string{"bearer " + access}, 200, "hello " + person},
		"usage":                   {"/usage", []string{"Bearer " + google}, 200, "hello " + person},
		"nothing":                 {"/in", nil, 401, "sign in again\n"},
		"nothing for usage":       {"/usage", nil, 401, "sign in again\n"},
		"empty":                   {"/in", []string{"Bearer "}, 401, "sign in again\n"},
		"another scheme":          {"/in", []string{"Basic " + access}, 401, "sign in again\n"},
		"two headers":             {"/in", []string{"Bearer " + access, "Bearer " + access}, 401, "sign in again\n"},
		"two tokens":              {"/in", []string{"Bearer " + access + ", Bearer x"}, 401, "sign in again\n"},
		"a made-up token":         {"/in", []string{"Bearer x"}, 401, "sign in again\n"},
		"in the address":          {"/in?access_token=" + access, nil, 401, "sign in again\n"},
		"usage token for reading": {"/in", []string{"Bearer " + google}, 401, "sign in again\n"},
		"access token for usage":  {"/usage", []string{"Bearer " + access}, 401, "sign in again\n"},
		"unknown path":            {"/nothing", []string{"Bearer " + access}, 404, "not found, or not yours\n"},
		"below a path":            {"/in/x", []string{"Bearer " + access}, 404, "not found, or not yours\n"},
		"a trailing slash":        {"/open/", nil, 404, "not found, or not yours\n"},
		"an encoded letter":       {"/%6fpen", nil, 404, "not found, or not yours\n"},
		"an encoded slash":        {"/in%2Fx", []string{"Bearer " + access}, 404, "not found, or not yours\n"},
		"dots":                    {"/x/../open", nil, 404, "not found, or not yours\n"},
		"another spelling":        {"//in", []string{"Bearer " + access}, 404, "not found, or not yours\n"},
	} {
		w := c.get(x.path, x.header...)
		if w.Code != x.status || w.Body.String() != x.body {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" || (w.Code == 401) != (w.Header().Get("WWW-Authenticate") != "") {
			t.Errorf("%s: %v", name, w.Header())
		}
	}
	for _, method := range []string{"POST", "HEAD", "OPTIONS", "CONNECT", "get"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/open", nil)
		r.Method = method
		if c.ServeHTTP(w, r); w.Code != 404 {
			t.Errorf("%s: %d", method, w.Code)
		}
	}
}

// everybody takes any token for the same person, so only the form of the header can refuse.
type everybody struct {
	*people.Service
	who people.Subject
}

func (e everybody) Authenticate(context.Context, string) (people.Subject, error) { return e.who, nil }

func (e everybody) AuthenticateUsage(ctx context.Context, s string) (people.Subject, error) {
	return e.Authenticate(ctx, s)
}

func TestTheFormOfTheHeader(t *testing.T) {
	real := newCloud(t)
	access, _ := real.signIn(t)
	who, err := real.Service.Authenticate(t.Context(), access)
	if err != nil {
		t.Fatal(err)
	}
	g, err := guard.New(guard.Options{SignIns: everybody{real.Service, who}, Rights: rights{"x"}, Log: slog.New(slog.DiscardHandler)}, route("/in", guard.SignedIn("x"), hello))
	if err != nil {
		t.Fatal(err)
	}
	c := cloud{Guard: g}
	for header, want := range map[string]int{"Bearer a": 200, "Bearer a b": 401, "Bearer a,b": 401, "Bearer  a": 401, "Bearer a\tb": 401, "Bearer": 401, "Basic a": 401, "a": 401} {
		if w := c.get("/in", header); w.Code != want {
			t.Errorf("%q: %d", header, w.Code)
		}
	}
}

// Each route but an open one refuses somebody who was removed, whose access was ended, or
// whose 24 hours are over.
func TestAnEndCountsAtEveryRoute(t *testing.T) {
	for name, end := range map[string]func(cloud, context.Context, string) error{
		"removed": func(c cloud, ctx context.Context, who string) error { return c.Remove(ctx, who) },
		"ended":   func(c cloud, ctx context.Context, who string) error { return c.EndAccess(ctx, who) },
		"a day":   func(c cloud, _ context.Context, _ string) error { c.Clock.Add(24 * 60 * people.Tolerance); return nil },
	} {
		c := newCloud(t)
		access, person := c.signIn(t)
		google := c.Google.Token(c.proof(""))
		if err := end(c, t.Context(), person); err != nil {
			t.Fatal(name, err)
		}
		for path, rule := range c.Rules() {
			token := access
			if strings.HasPrefix(rule, "usage") {
				token = google
			}
			want := 401
			switch {
			case strings.HasPrefix(rule, "open"):
				want = 200
			case name == "removed" && token == google: // The provider still vouches for them.
				want = 403
			}
			if w := c.get(strings.TrimPrefix(path, "GET "), "Bearer "+token); w.Code != want {
				t.Errorf("%s: %s answers %d", name, path, w.Code)
			}
		}
	}
}

// A sender drops what it has at a 500, so each trouble that can pass is a 503.
func TestATroubleIsNoRefusal(t *testing.T) {
	c := newCloud(t, route("/panic", guard.Open("a test"), func(http.ResponseWriter, *http.Request, people.Subject) { panic("ada@example.org") }))
	access, _ := c.signIn(t)
	google := c.Google.Token(c.proof(""))
	c.Google.Down(true)
	check := func(path, token string) {
		t.Helper()
		if w := c.get(path, "Bearer "+token); w.Code != 503 || w.Header().Get("Retry-After") != "30" {
			t.Errorf("%s: %d %v", path, w.Code, w.Header())
		}
	}
	check("/panic", "")
	check("/usage", google)
	c.Clock.Correct(2 * people.Tolerance)
	check("/in", access)

	broken, err := guard.New(guard.Options{SignIns: failing{}, Rights: rights{"x"}, Log: slog.New(slog.NewJSONHandler(c.log, nil))}, route("/in", guard.SignedIn("x"), hello))
	if err != nil {
		t.Fatal(err)
	}
	c.Guard = broken
	check("/in", access)
	for _, not := range []string{"ada@", "secret text", access, google} {
		if strings.Contains(c.log.String(), not) {
			t.Errorf("the log has %q:\n%s", not, c.log)
		}
	}
	if !strings.Contains(c.log.String(), `"refused":"clock"`) || !strings.Contains(c.log.String(), `"panic":"string"`) {
		t.Errorf("the log does not say why:\n%s", c.log)
	}
}

type failing struct{}

func (failing) Authenticate(context.Context, string) (people.Subject, error) {
	return people.Subject{}, errors.New("secret text")
}

func (failing) Follow(context.Context, people.Subject) (*people.Answer, error) {
	return nil, errors.New("secret text")
}

func (f failing) AuthenticateBrowser(ctx context.Context, s string) (people.Subject, error) {
	return f.Authenticate(ctx, s)
}

func (f failing) AuthenticateUsage(ctx context.Context, s string) (people.Subject, error) {
	return f.Authenticate(ctx, s)
}

func (f failing) AuthenticateMCP(ctx context.Context, s, _ string) (people.Subject, error) {
	return f.Authenticate(ctx, s)
}

// A surface can have a form for its refusals. The status and the headers stay ours.
func TestARouteWritesItsRefusals(t *testing.T) {
	in := route("/form", guard.SignedIn("project.read"), hello)
	broken := route("/broken", guard.Open("a test"), func(http.ResponseWriter, *http.Request, people.Subject) { panic("x") })
	in.Refuse = func(w http.ResponseWriter, status int) { w.WriteHeader(status); _, _ = io.WriteString(w, "form") }
	broken.Refuse = in.Refuse
	c := newCloud(t, in, broken)
	access, _ := c.signIn(t)
	check := func(path, token string, status int, header string) {
		t.Helper()
		w := c.get(path, "Bearer "+token)
		if w.Code != status || w.Body.String() != "form" || w.Header().Get(header) == "" {
			t.Errorf("%s: %d %q %v", path, w.Code, w.Body, w.Header())
		}
	}
	check("/form", "x", 401, "WWW-Authenticate")
	check("/broken", "", 503, "Retry-After")
	if w := c.get("/in", "Bearer x"); w.Code != 401 || w.Body.String() != "sign in again\n" {
		t.Errorf("without a form: %d %q", w.Code, w.Body)
	}
	c.Clock.Correct(2 * people.Tolerance)
	check("/form", access, 503, "Retry-After")
}

func TestTheGuardKnowsTheActionsOfTheTable(t *testing.T) {
	table, err := guard.Table()
	if err != nil {
		t.Fatal(err)
	}
	for action, want := range map[string]bool{"person.read": true, "person.fly": false} {
		_, err := guard.New(guard.Options{SignIns: failing{}, Rights: table, Log: slog.New(slog.DiscardHandler)}, route("/x", guard.SignedIn(action), hello))
		if (err == nil) != want {
			t.Errorf("%s: %v", action, err)
		}
	}
}

// Of an answer that a handler could not finish nothing goes out, and of one that is too long
// neither.
func TestHalfAnAnswerStaysHere(t *testing.T) {
	c := newCloud(t, route("/half", guard.Open("a test"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		w.Header().Set("X-Half", "yes")
		_, _ = io.WriteString(w, strings.Repeat("x", 10_000))
		panic("later")
	}), route("/long", guard.Open("a test"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		for _, err := w.Write(nil); err == nil; {
			_, err = w.Write(make([]byte, 64<<10))
		}
	}), route("/longer", guard.Open("a test"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		_, _ = io.WriteString(w, strings.Repeat("x", 4<<20+1))
	}), route("/gone", guard.Open("a test"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		_, _ = io.WriteString(w, "x")
		panic(http.ErrAbortHandler)
	}))
	for _, path := range []string{"/half", "/long", "/longer"} {
		if w := c.get(path); w.Code != 503 || strings.Contains(w.Body.String(), "x") || w.Header().Get("X-Half") != "" {
			t.Errorf("%s: %d %.40q %v", path, w.Code, w.Body, w.Header())
		}
	}
	s := httptest.NewServer(c)
	defer s.Close()
	if resp, err := http.Get(s.URL + "/gone"); err == nil {
		resp.Body.Close()
		t.Error("an aborted answer has the status", resp.StatusCode)
	}
}

func TestTheLogHasOnlyOurNames(t *testing.T) {
	c := newCloud(t)
	access, person := c.signIn(t)
	c.get("/in?q=find-me", "Bearer "+access)
	c.get("/find-me", "Bearer "+access)
	log := c.log.String()
	for _, not := range []string{access, person, "find-me", "192.0.2.1", "ada"} {
		if strings.Contains(log, not) {
			t.Errorf("the log has %q:\n%s", not, log)
		}
	}
	for _, want := range []string{`"route":"GET /in"`, `"rule":"signed in: project.read"`, `"status":200`, `"status":404`, `"request":"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log has no %s:\n%s", want, log)
		}
	}
}

// The rest of a body that is too long is not read: the connection ends.
func TestATooLongBodyEndsTheConnection(t *testing.T) {
	c := newCloud(t, guard.Route{Method: "POST", Path: "/body", Rule: guard.Open("a test"), Handler: func(_ http.ResponseWriter, r *http.Request, _ people.Subject) {
		_, _ = io.Copy(io.Discard, r.Body)
	}})
	s := httptest.NewServer(c)
	defer s.Close()
	for size, ended := range map[int]bool{1 << 20: false, 1<<20 + 100: true} {
		resp, err := http.Post(s.URL+"/body", "text/plain", strings.NewReader(strings.Repeat("x", size)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Close != ended {
			t.Errorf("%d bytes: the connection ends: %v", size, resp.Close)
		}
	}
}

func TestABodyHasALimit(t *testing.T) {
	var got error
	c := newCloud(t, guard.Route{Method: "POST", Path: "/body", Rule: guard.Open("a test"), Handler: func(_ http.ResponseWriter, r *http.Request, _ people.Subject) {
		_, got = io.Copy(io.Discard, r.Body)
	}})
	for size, wrong := range map[int]bool{1 << 20: false, 1<<20 + 1: true} {
		c.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/body", strings.NewReader(strings.Repeat("x", size))))
		if (got != nil) != wrong {
			t.Errorf("%d bytes: %v", size, got)
		}
	}
}
