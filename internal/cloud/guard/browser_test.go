package guard_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

// echo says who asks, and what of the credentials it can see.
func echo(w http.ResponseWriter, r *http.Request, who people.Subject) {
	_, _ = io.WriteString(w, "hello "+who.Person()+r.Header.Get("Authorization")+r.Header.Get("Cookie"))
}

// newPages serves pages beside the routes of newCloud.
func newPages(t *testing.T, more ...guard.Route) (cloud, string, string) {
	t.Helper()
	w, log := peopletest.NewWorld(t, peopletest.OnMemory(memory.New())), new(bytes.Buffer)
	routes := append(more, route("/in", guard.SignedIn("project.read"), echo), route("/open", guard.Open("a test"), echo), route("/usage", guard.Usage("usage.add"), echo),
		route("/me", guard.Browser("project.read"), echo), route("/page", guard.Page("a test"), echo),
		guard.Route{Method: "POST", Path: "/me", Rule: guard.Browser("!change"), Handler: echo}, guard.Route{Method: "POST", Path: "/page", Rule: guard.Page("a test"), Handler: echo})
	g, err := guard.New(guard.Options{SignIns: w.Service, Rights: rights{"project.read", "!change", "usage.add"}, Address: w.Home.String(), Log: slog.New(slog.NewJSONHandler(log, nil))}, routes...)
	w.OK(err)
	v := w.Visit("ann")
	session, err := w.FinishBrowser(t.Context(), v.Secret, v.Back)
	w.OK(err)
	who, err := w.AuthenticateBrowser(t.Context(), session.Secret)
	w.OK(err)
	return cloud{w, g, log}, session.Secret, who.Person()
}

func (c cloud) send(method, path string, header http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header = header
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	return w
}

const elsewhere = "from here"

func TestOnlyTheCookieOpensAPage(t *testing.T) {
	c, secret, person := newPages(t)
	tokens := c.SignIn("ann")
	mine, home := guard.SessionCookie+"="+secret, c.Home.String()
	for name, x := range map[string]struct {
		request string
		header  http.Header
		status  int
		body    string
	}{
		"the session":              {"GET /me", http.Header{"Cookie": {mine}}, 200, "hello " + person},
		"among others":             {"GET /me", http.Header{"Cookie": {"a=b; " + mine}}, 200, "hello " + person},
		"nothing":                  {"GET /me", http.Header{}, 401, ""},
		"an empty one":             {"GET /me", http.Header{"Cookie": {guard.SessionCookie + "="}}, 401, ""},
		"twice":                    {"GET /me", http.Header{"Cookie": {mine + "; " + mine}}, 401, ""},
		"twice in two headers":     {"GET /me", http.Header{"Cookie": {mine, guard.SessionCookie + "=x"}}, 401, ""},
		"without the prefix":       {"GET /me", http.Header{"Cookie": {"herdsman-session=" + secret}}, 401, ""},
		"with a bearer":            {"GET /me", http.Header{"Cookie": {mine}, "Authorization": {"Bearer " + tokens.Access}}, 401, ""},
		"with an empty bearer":     {"GET /me", http.Header{"Cookie": {mine}, "Authorization": {""}}, 401, ""},
		"an access token":          {"GET /me", http.Header{"Cookie": {guard.SessionCookie + "=" + tokens.Access}}, 401, ""},
		"a renewal token":          {"GET /me", http.Header{"Cookie": {guard.SessionCookie + "=" + tokens.Renewal}}, 401, ""},
		"a bearer alone":           {"GET /me", http.Header{"Authorization": {"Bearer " + secret}}, 401, ""},
		"in the address":           {"GET /me?session=" + secret, http.Header{}, 401, ""},
		"at a call":                {"GET /in", http.Header{"Cookie": {mine}}, 401, ""},
		"as a bearer at a call":    {"GET /in", http.Header{"Authorization": {"Bearer " + secret}}, 401, ""},
		"at the intake":            {"GET /usage", http.Header{"Cookie": {mine}}, 401, ""},
		"a call beside a cookie":   {"GET /in", http.Header{"Cookie": {mine}, "Authorization": {"Bearer " + tokens.Access}}, 200, "hello " + person},
		"open beside a cookie":     {"GET /open", http.Header{"Cookie": {mine}}, 200, "hello "},
		"a page sees its cookies":  {"GET /page", http.Header{"Cookie": {"a=b"}, "Authorization": {"Bearer x"}}, 200, "hello a=b"},
		"a change":                 {"POST /me", http.Header{"Cookie": {mine}, "Origin": {home}}, 200, "hello " + person},
		"without an origin":        {"POST /me", http.Header{"Cookie": {mine}}, 403, elsewhere},
		"from null":                {"POST /me", http.Header{"Cookie": {mine}, "Origin": {"null"}}, 403, elsewhere},
		"from another site":        {"POST /me", http.Header{"Cookie": {mine}, "Origin": {"https://evil.example"}}, 403, elsewhere},
		"from a subdomain":         {"POST /me", http.Header{"Cookie": {mine}, "Origin": {"https://x.cloud.example.org"}}, 403, elsewhere},
		"from another port":        {"POST /me", http.Header{"Cookie": {mine}, "Origin": {home + ":8443"}}, 403, elsewhere},
		"over http":                {"POST /me", http.Header{"Cookie": {mine}, "Origin": {strings.Replace(home, "https", "http", 1)}}, 403, elsewhere},
		"from two":                 {"POST /me", http.Header{"Cookie": {mine}, "Origin": {home, home}}, 403, elsewhere},
		"a page from here":         {"POST /page", http.Header{"Origin": {home}}, 200, "hello "},
		"a page without an origin": {"POST /page", http.Header{}, 403, elsewhere},
		"a page from elsewhere":    {"POST /page", http.Header{"Origin": {"https://evil.example"}}, 403, elsewhere},
	} {
		method, path, _ := strings.Cut(x.request, " ")
		got := c.send(method, path, x.header)
		if got.Code != x.status || !strings.Contains(got.Body.String(), x.body) || x.status == 200 && got.Body.String() != x.body {
			t.Errorf("%s: %d %q", name, got.Code, got.Body)
		}
		csp := got.Header().Get("Content-Security-Policy")
		if inBrowser := path[:3] == "/me" || path == "/page"; inBrowser != strings.Contains(csp, "frame-ancestors 'none'") || inBrowser != strings.HasPrefix(csp, "default-src 'none'") ||
			inBrowser != (got.Header().Get("X-Frame-Options") == "DENY") || inBrowser != (got.Header().Get("Referrer-Policy") == "same-origin") || got.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: the headers %v", name, got.Header())
		} else if (got.Header().Get("WWW-Authenticate") != "") != (got.Code == 401 && !inBrowser) {
			t.Errorf("%s: asks for %q", name, got.Header().Get("WWW-Authenticate"))
		}
	}
	for _, text := range []string{secret, tokens.Access, tokens.Renewal, "evil.example"} {
		if strings.Contains(c.log.String(), text) {
			t.Errorf("the log has %q", text)
		}
	}
	if !strings.Contains(c.log.String(), "from another site") {
		t.Error("the log does not say why", c.log)
	}
}

// A page that takes the answer of a person has to know what the answer is about, and that is
// in a cookie of its own. It sees that one and no other.
func TestAPageSeesOneCookieBesideTheSession(t *testing.T) {
	const name = "__Host-other"
	c, secret, person := newPages(t, route("/asks", guard.Browser("project.read").Seeing(name), echo))
	mine := guard.SessionCookie + "=" + secret
	for what, x := range map[string]struct {
		cookies []string
		status  int
		body    string
	}{
		"with it":          {[]string{mine, name + "=x", "a=b"}, 200, "hello " + person + name + "=x"},
		"twice":            {[]string{mine, name + "=x", name + "=y"}, 200, "hello " + person + name + "=x; " + name + "=y"},
		"without":          {[]string{mine, "a=b"}, 200, "hello " + person},
		"without session":  {[]string{name + "=x"}, 401, ""},
		"in other letters": {[]string{mine, strings.ToLower(name) + "=x"}, 200, "hello " + person},
	} {
		got := c.send("GET", "/asks", http.Header{"Cookie": {strings.Join(x.cookies, "; ")}})
		if got.Code != x.status || x.status == 200 && got.Body.String() != x.body || strings.Contains(got.Body.String(), secret) {
			t.Errorf("%s: %d %q", what, got.Code, got.Body)
		}
	}
	if got := c.Rules()["GET /asks"]; got != "browser: project.read, with the cookie "+name {
		t.Errorf("the rule is called %q", got)
	}
	for what, rule := range map[string]guard.Rule{
		"the session itself": guard.Browser("project.read").Seeing(guard.SessionCookie),
		"at a call":          guard.SignedIn("project.read").Seeing(name),
		"at an open page":    guard.Page("a test").Seeing(name),
	} {
		o := guard.Options{SignIns: c.Service, Rights: rights{"project.read"}, Address: c.Home.String(), Log: slog.New(slog.DiscardHandler)}
		if _, err := guard.New(o, route("/x", rule, echo)); err == nil || !strings.Contains(err.Error(), "may not see this cookie") {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// The answer to a form can lead to one more origin, when the page says so. Nothing else gets
// into the policy.
func TestAFormLeadsToOneMorePlace(t *testing.T) {
	usual := "form-action 'self';"
	for origin, want := range map[string]string{
		"https://tool.example": "form-action 'self' https://tool.example;", "http://127.0.0.1:4000": "form-action 'self' http://127.0.0.1:4000;",
		"": usual, "*": usual, "https:": usual, "https://": usual, "https://*": usual, "https://*.example": usual, "javascript://a": usual,
		"https://a; script-src *": usual, "https://a;script-src": usual, "https://a 'unsafe-inline'": usual, "https://a/path": usual, "https://a@b": usual, "https://A": usual,
	} {
		c, _, _ := newPages(t, route("/form", guard.Page("a test"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) { guard.FormsTo(w, origin) }))
		csp := c.send("GET", "/form", http.Header{}).Header().Values("Content-Security-Policy")
		if len(csp) != 1 || !strings.Contains(csp[0], want) || !strings.HasPrefix(csp[0], "default-src 'none'; style-src 'self'; form-action") || !strings.HasSuffix(csp[0], "; base-uri 'none'; frame-ancestors 'none'") {
			t.Errorf("%q: %q", origin, csp)
		}
	}
}

// Every end ends an answer that a page is still making.
func TestAnAnswerForABrowserEndsWithItsSession(t *testing.T) {
	var during func()
	slow := route("/slow", guard.Browser("project.read"), func(w http.ResponseWriter, _ *http.Request, who people.Subject) {
		during()
		_, _ = io.WriteString(w, "secrets of "+who.Person())
	})
	for name, end := range map[string]func(c cloud, secret, person string){
		"sign-out":          func(c cloud, secret, _ string) { c.OK(c.SignOut(t.Context(), secret)) },
		"end of the access": func(c cloud, _, person string) { c.OK(c.EndAccess(t.Context(), person)) },
		"removal":           func(c cloud, _, person string) { c.OK(c.Remove(t.Context(), person)) },
		"eight hours":       func(c cloud, _, _ string) { c.Clock.Add(8 * time.Hour) },
	} {
		c, secret, person := newPages(t, slow)
		during = func() { end(c, secret, person) }
		header := http.Header{"Cookie": {guard.SessionCookie + "=" + secret}}
		if got := c.send("GET", "/slow", header); got.Code != 401 && got.Code != 403 || strings.Contains(got.Body.String(), "secrets") {
			t.Errorf("%s: %d %q", name, got.Code, got.Body)
		}
		if got := c.send("GET", "/me", header); got.Code != 401 {
			t.Errorf("after %s: %d", name, got.Code)
		}
	}
}

// breaks is a connection on which something happens while the answer goes out.
type breaks struct {
	*httptest.ResponseRecorder
	write, flush func() error
}

func (b breaks) Write(p []byte) (int, error)      { return len(p), b.write() }
func (b breaks) FlushError() error                { return b.flush() }
func (b breaks) SetWriteDeadline(time.Time) error { return nil }

// What a page has made is taken back once when the connection breaks under its answer. A call
// has made it for a program, which can hold it already or ask again, unless the call says that
// it is worth nothing to one that missed the answer.
func TestWhatNobodyHearsOfIsTakenBackInABrowser(t *testing.T) {
	broken, fine := errors.New("broken"), func() error { return nil }
	for _, x := range []struct {
		name   string
		broken bool
		breaks func(c cloud, person string, leave func()) breaks
	}{
		{"nothing", false, func(cloud, string, func()) breaks { return breaks{write: fine, flush: fine} }},
		{"no flush at all", false, func(cloud, string, func()) breaks {
			return breaks{write: fine, flush: func() error { return http.ErrNotSupported }}
		}},
		{"the write", true, func(_ cloud, _ string, leave func()) breaks {
			return breaks{write: func() error { leave(); return broken }, flush: fine}
		}},
		{"the flush", true, func(_ cloud, _ string, leave func()) breaks {
			return breaks{write: fine, flush: func() error { leave(); return broken }}
		}},
		{"the end of the session", true, func(c cloud, person string, _ func()) breaks {
			return breaks{write: fine, flush: func() error { return c.EndAccess(context.Background(), person) }}
		}},
		{"a failure", true, func(cloud, string, func()) breaks {
			return breaks{write: func() error { return broken }, flush: fine}
		}},
	} {
		for path, takenBack := range map[string]bool{"/enter-page": true, "/enter-call": false, "/enter-heard": true} {
			undone := 0
			var secret string
			var c cloud
			enter := func(w http.ResponseWriter, r *http.Request, _ people.Subject) {
				made := guard.Made
				if path == "/enter-heard" {
					made = guard.MadeIfHeard
				}
				made(r.Context(), func(ctx context.Context) {
					undone++
					if ctx.Err() != nil {
						t.Error("the clean-up ends with the call")
					}
				})
				who, err := c.Service.AuthenticateBrowser(r.Context(), secret)
				if err := errors.Join(err, guard.AnswerFor(r.Context(), who)); err != nil {
					t.Error(err)
				}
				if x.name == "a failure" { // It was taken back before this began to go out.
					http.Error(w, "", http.StatusServiceUnavailable)
					return
				}
				http.Redirect(w, r, "/", http.StatusSeeOther)
			}
			var person string
			c, secret, person = newPages(t, route("/enter-page", guard.Page("a test"), enter), route("/enter-call", guard.Open("a test"), enter), route("/enter-heard", guard.Open("a test"), enter))
			ctx, leave := context.WithCancel(t.Context())
			w := x.breaks(c, person, leave)
			w.ResponseRecorder = httptest.NewRecorder()
			cut := false
			func() {
				defer func() { cut = recover() == http.ErrAbortHandler }()
				c.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path, nil))
			}()
			leave()
			want := 0
			if x.broken && takenBack || x.name == "a failure" {
				want = 1
			}
			if undone != want || cut != x.broken {
				t.Errorf("%s at %s: undone %d times, cut %v", x.name, path, undone, cut)
			}
		}
	}
}

func TestARouteForABrowserHasToBeSafe(t *testing.T) {
	c := newCloud(t)
	whole := guard.Options{SignIns: c.Service, Rights: rights{"project.read", "!change"}, Address: c.Home.String(), Log: slog.New(slog.DiscardHandler)}
	homeless := whole
	homeless.Address = ""
	for name, x := range map[string]struct {
		o    guard.Options
		rule guard.Rule
		want string
	}{
		"a change with a GET":         {whole, guard.Browser("!change"), "with a GET"},
		"also beside a question":      {whole, guard.Browser("project.read", "!change"), "with a GET"},
		"a page without an address":   {homeless, guard.Page("x"), "address"},
		"a session without one":       {homeless, guard.Browser("project.read"), "address"},
		"a page without a reason":     {whole, guard.Page(""), "does not say why"},
		"a session without actions":   {whole, guard.Browser(), "names no action"},
		"an action that nobody knows": {whole, guard.Browser("eat"), "do not know"},
	} {
		if _, err := guard.New(x.o, route("/x", x.rule, echo)); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
