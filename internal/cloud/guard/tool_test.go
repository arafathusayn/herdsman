package guard_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

// A route for tools takes the token of a tool for exactly this address, and each refusal says
// where another one comes from.
func TestTheRuleForTools(t *testing.T) {
	w := peopletest.NewWorld(t, peopletest.OnMemory(memory.New()))
	tool := func(path string, h guard.Handler) guard.Route {
		r := route(path, guard.Tool("/about", "project.read"), h)
		r.Method, r.Refuse = "POST", func(w http.ResponseWriter, status int) { w.WriteHeader(status); _, _ = io.WriteString(w, "form") }
		return r
	}
	g, err := guard.New(guard.Options{SignIns: w.Service, Rights: rights{"project.read", "!change"}, Address: w.Home.String(), Log: slog.New(slog.DiscardHandler)},
		tool("/mcp", hello), tool("/other", hello), route("/in", guard.SignedIn("project.read"), hello), route("/usage", guard.Usage("project.read"), hello), route("/page", guard.Browser("project.read"), hello),
		tool("/gone", func(w http.ResponseWriter, _ *http.Request, _ people.Subject) { guard.Deny(w, people.ErrNotSignedIn) }))
	if err != nil {
		t.Fatal(err)
	}
	access, command := w.LetIn("ann").Access, w.SignIn("ann").Access
	const about = `Bearer resource_metadata="https://cloud.example.org/about"`
	for name, x := range map[string]struct {
		target, token, origin string
		status                int
		asks                  string
	}{
		"right":                 {"POST /mcp", access, "", 200, ""},
		"from the own address":  {"POST /mcp", access, w.Home.String(), 200, ""},
		"from another address":  {"POST /mcp", access, "https://evil.example", 403, ""},
		"another one, no token": {"POST /mcp", "", "https://evil.example", 403, ""},
		"no token":              {"POST /mcp", "", "", 401, about},
		"one of a command":      {"POST /mcp", command, "", 401, about + `, error="invalid_token"`},
		"at another route":      {"POST /other", access, "", 401, about + `, error="invalid_token"`},
		"at one of a command":   {"GET /in", access, "", 401, "Bearer"},
		"at one of the usage":   {"GET /usage", access, "", 401, "Bearer"},
		"at a page":             {"GET /page", access, "", 401, ""},
		"the handler says no":   {"POST /gone", access, "", 401, about + `, error="invalid_token"`},
	} {
		method, path, _ := strings.Cut(x.target, " ")
		r := httptest.NewRequest(method, path, nil)
		if x.token != "" {
			r.Header.Set("Authorization", "Bearer "+x.token)
		}
		if x.origin != "" {
			r.Header.Set("Origin", x.origin)
		}
		out := httptest.NewRecorder()
		g.ServeHTTP(out, r)
		if asks := out.Header().Get("WWW-Authenticate"); out.Code != x.status || asks != x.asks {
			t.Errorf("%s: %d %q", name, out.Code, asks)
		}
	}
}

func TestARouteForToolsHasToBeSafe(t *testing.T) {
	w := peopletest.NewWorld(t, peopletest.OnMemory(memory.New()))
	whole := guard.Options{SignIns: w.Service, Rights: rights{"project.read", "!change"}, Address: w.Home.String(), Log: slog.New(slog.DiscardHandler)}
	without := whole
	without.Address = ""
	for name, x := range map[string]struct {
		o    guard.Options
		rule guard.Rule
		want string
	}{
		"a change":             {whole, guard.Tool("/about", "project.read", "!change"), "make a change"},
		"no action":            {whole, guard.Tool("/about"), "names no action"},
		"an unknown action":    {whole, guard.Tool("/about", "project.eat"), "do not know"},
		"nowhere to learn":     {whole, guard.Tool("", "project.read"), "is missing"},
		"a Cloud with no home": {without, guard.Tool("/about", "project.read"), "is missing"},
	} {
		if _, err := guard.New(x.o, route("/mcp", x.rule, hello)); err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
