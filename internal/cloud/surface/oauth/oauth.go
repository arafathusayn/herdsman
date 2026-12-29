// Package oauth is where an AI tool asks a person to let it read, and gets its tokens. It
// speaks OAuth 2.1 in the form that MCP asks for. What a yes means, how long it lasts and what
// ends it is in the packages people, grants and clients.
//
// The addresses that go out come from the settings of the Cloud, never from a request.
package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
)

const (
	// Resource is the path of what the tokens are good for.
	Resource = "/mcp"
	// AboutResource is where a tool that has no token yet learns whom to ask for one.
	AboutResource = "/.well-known/oauth-protected-resource" + Resource

	aboutServer = "/.well-known/oauth-authorization-server"
	authorize   = "/oauth/authorize"
	consent     = "/oauth/consent"
	token       = "/oauth/token"
	own         = "/ai-tools"
	ownEnd      = "/ai-tools/end"

	// maxForm is the most bytes of a form. All that is in one has a limit far below that.
	maxForm = 16 << 10
	// longestState is the most that a tool can have carried back to it. What waits for a
	// person has to fit into a cookie.
	longestState = 1000
)

// SignIns gives a tool its tokens, and says who a session belongs to. *people.Service does.
type SignIns interface {
	AuthenticateBrowser(ctx context.Context, secret string) (people.Subject, error)
	Redeem(ctx context.Context, code string, t people.Tool, verifier string) (people.Tokens, error)
	RenewMCP(ctx context.Context, renewal, client, resource string) (people.Tokens, error)
	AuthenticateMCP(ctx context.Context, access, resource string) (people.Subject, error)
	SignOut(ctx context.Context, token string) error
}

// Grants is what a person decides about their tools. *grants.Grants does.
type Grants interface {
	Agree(ctx context.Context, who people.Subject, t people.Tool, challenge string) (people.Code, error)
	List(ctx context.Context, who people.Subject) ([]people.Grant, error)
	End(ctx context.Context, who people.Subject, id string) error
}

// Clients knows the tools that an admin registered. *clients.Clients does.
type Clients interface {
	Asking(ctx context.Context, client, redirect string) (name string, err error)
	Name(ctx context.Context, client string) (string, error)
}

// People says who somebody is and whom they see. *directory.Directory does.
type People interface {
	WhoAmI(ctx context.Context, who people.Subject) (directory.Me, error)
	List(ctx context.Context, who people.Subject, size int, after string) (directory.Page, error)
}

// Projects says which projects somebody sees. *projects.Projects does.
type Projects interface {
	List(ctx context.Context, who people.Subject, size int, mark string) ([]projects.Listed, string, error)
}

// Limit says whether a caller may ask now. *limit.Limit does.
type Limit interface{ Take(caller string) bool }

// Options is what the routes need. All of it is needed.
type Options struct {
	// Address is the public one of the Cloud, without a path.
	Address  string
	SignIns  SignIns
	Grants   Grants
	Clients  Clients
	People   People
	Projects Projects
	Waiting  *Waiting
	// Calls counts what comes from one Caller to the two routes that need no sign-in.
	Calls  Limit
	Caller func(*http.Request) string
	// Refused gets why a tool got no tokens. The tool does not hear it.
	Refused func(people.Reason)
	// Trouble gets an error that nobody outside can do anything about.
	Trouble func(error)
}

// Routes gives the pages for people and the routes for tools.
func Routes(o Options) []guard.Route {
	page := func(method, path string, rule guard.Rule, h guard.Handler) guard.Route {
		return guard.Route{Method: method, Path: path, Rule: rule, Handler: h, Refuse: refusePage, MaxBody: maxForm}
	}
	const about = "a tool has to learn where to ask, and it holds nothing but addresses"
	return []guard.Route{
		{Method: http.MethodGet, Path: AboutResource, Rule: guard.Open(about), Handler: o.aboutResource},
		{Method: http.MethodGet, Path: aboutServer, Rule: guard.Open(about), Handler: o.aboutServer},
		{Method: http.MethodPost, Path: token, Rule: guard.Open("what it takes is the proof itself"), Handler: o.token, Refuse: refuseTool, MaxBody: maxForm},
		page(http.MethodGet, authorize, guard.Page("whoever comes from a tool may not be signed in yet"), o.authorize),
		page(http.MethodGet, consent, guard.Browser("person.read", "rights.read", "project.read").Seeing(waitingCookie), o.ask),
		page(http.MethodPost, consent, guard.Browser("mcp_grant.make").Seeing(waitingCookie), o.answer),
		page(http.MethodGet, own, guard.Browser("mcp_grant.read"), o.own),
		page(http.MethodPost, ownEnd, guard.Browser("mcp_grant.end"), o.end),
	}
}

func (o Options) resource() string { return o.Address + Resource }

func (o Options) aboutResource(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
	writeJSON(w, http.StatusOK, map[string]any{
		"resource": o.resource(), "resource_name": "Herdsman Cloud",
		"authorization_servers": []string{o.Address}, "bearer_methods_supported": []string{"header"},
	})
}

func (o Options) aboutServer(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer": o.Address, "authorization_endpoint": o.Address + authorize, "token_endpoint": o.Address + token,
		"response_types_supported": []string{"code"}, "response_modes_supported": []string{"query"},
		"grant_types_supported":            []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"none"},
		"authorization_response_iss_parameter_supported": true,
	})
}

// authorize takes the request of a tool. Until the tool and its address are known to be right,
// the person gets a page and is sent nowhere. Afterwards the tool hears what is wrong.
func (o Options) authorize(w http.ResponseWriter, r *http.Request, _ people.Subject) {
	if !o.Calls.Take(o.Caller(r)) {
		tooMany(w)
		show(w, http.StatusTooManyRequests, "too-many", nil)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["client_id"]) != 1 || len(q["redirect_uri"]) != 1 {
		show(w, http.StatusBadRequest, "unknown", nil)
		return
	}
	a := request{Client: q.Get("client_id"), Redirect: q.Get("redirect_uri"), Challenge: q.Get("code_challenge")}
	name, err := o.Clients.Asking(r.Context(), a.Client, a.Redirect)
	if err != nil {
		o.fail(w, err)
		return
	}
	if state := q["state"]; len(state) == 1 && isState(state[0]) {
		a.State = state[0]
	}
	if word, why := o.wrong(q); word != "" {
		o.sendBack(w, a, url.Values{"error": {word}, "error_description": {why}})
		return
	}
	sealed, a := o.Waiting.begin(a)
	guard.SetCookie(w, waitingCookie, sealed, waitingLife)
	if secret, ok := guard.Cookie(r, guard.SessionCookie); ok {
		if _, err := o.SignIns.AuthenticateBrowser(r.Context(), secret); err == nil {
			seeOther(w, consent)
			return
		} else if !errors.Is(err, people.ErrNotSignedIn) {
			o.fail(w, err)
			return
		}
	}
	show(w, http.StatusOK, "sign-in", struct{ Name, Request string }{name, o.Waiting.shown(a, "")})
}

// wrong says what a tool did wrong, in the words of OAuth, or nothing.
func (o Options) wrong(q url.Values) (word, why string) {
	for name, all := range q {
		if len(all) > 1 {
			if name == "resource" {
				return "invalid_target", "only one resource can be asked for"
			}
			return "invalid_request", "a parameter is there twice"
		}
	}
	switch {
	case q.Has("state") && !isState(q.Get("state")):
		return "invalid_request", "state is too long, or has letters that it cannot have"
	case !q.Has("response_type"):
		return "invalid_request", "response_type is missing"
	case q.Get("response_type") != "code":
		return "unsupported_response_type", "only response_type=code is supported"
	case q.Get("code_challenge_method") != "S256" || !people.IsChallenge(q.Get("code_challenge")):
		return "invalid_request", "a code_challenge with code_challenge_method=S256 is needed"
	case q.Get("resource") != o.resource():
		return "invalid_target", "resource has to be " + o.resource()
	}
	return "", ""
}

// isState takes what RFC 6749 allows in a state. The empty one is as good as none.
func isState(text string) bool {
	return len(text) <= longestState && !strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r > 0x7e })
}

// sendBack sends the browser to the address of a tool that was found right. The answer is in
// the address alone, and names this Cloud, so that a tool with several servers cannot mix them
// up. The page that comes next does not hear where the browser was.
func (o Options) sendBack(w http.ResponseWriter, a request, answer url.Values) {
	answer.Set("iss", o.Address)
	if a.State != "" {
		answer.Set("state", a.State)
	}
	with := "?"
	if strings.Contains(a.Redirect, "?") {
		with = "&"
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	seeOther(w, a.Redirect+with+answer.Encode())
}

// seeOther writes no text, as http.Redirect can: an address with a code would be in it.
func seeOther(w http.ResponseWriter, address string) {
	w.Header().Set("Location", address)
	w.WriteHeader(http.StatusSeeOther)
}

func tooMany(w http.ResponseWriter) { w.Header().Set("Retry-After", "10") }

// fail says to a person at a browser that something did not work.
func (o Options) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, clients.ErrUnknown):
		show(w, http.StatusBadRequest, "unknown", nil)
	case errors.Is(err, people.ErrTooManyCodes):
		tooMany(w)
		show(w, http.StatusTooManyRequests, "too-many", nil)
	case errors.Is(err, people.ErrNotSignedIn):
		show(w, http.StatusUnauthorized, "sign-in-first", nil)
	default:
		o.Trouble(err)
		show(w, http.StatusServiceUnavailable, "trouble", nil)
	}
}

// day writes a time for a person.
func day(at time.Time) string { return at.UTC().Format("2006-01-02 15:04 UTC") }
