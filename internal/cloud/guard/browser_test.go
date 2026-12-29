package guard_test

import (
	"bytes"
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
