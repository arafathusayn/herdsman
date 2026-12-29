// Package guard stands in front of every route of Herdsman Cloud. A route is served only
// when it names its rule, and what no rule allows gets the same answer as what does not
// exist.
//
// The guard says who asks. Whether that person may do it to this one thing is decided in
// the transaction of the use case, by the actions that the rule names.
package guard

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// maxBody is the most that a request may bring to a route that names no limit of its own.
const maxBody = 1 << 20

// Handler answers a request that the rule let through. Its answer goes out when it is done,
// and only while the sign-in still counts. The subject is nobody on an open route. The
// credential is not in the request any more.
type Handler func(w http.ResponseWriter, r *http.Request, who people.Subject)

// Route is one method and one exact path.
type Route struct {
	Method, Path string
	Rule         Rule
	Handler      Handler
	// Refuse writes the refusals of this route, for a surface that has a form of its own.
	// The headers of a refusal are there already. Without it, a refusal is a line of text.
	Refuse Refuse
	// MaxBody is the most bytes that a request may bring. 0 is for the usual limit.
	MaxBody int64
}

// Refuse writes one of these answers: http.StatusUnauthorized to somebody who has to sign in
// again, http.StatusServiceUnavailable for a trouble that can pass, or, for a browser or an AI
// tool, http.StatusForbidden for what another site asked for.
type Refuse func(w http.ResponseWriter, status int)

func (r Route) name() string { return r.Method + " " + r.Path }

func (r Route) maxBody() int64 { return cmp.Or(r.MaxBody, maxBody) }

// Guard is an http.Handler. Its routes are fixed when it is made.
type Guard struct {
	routes map[string]Route
	who    SignIns
	rights Rights
	home   string
	log    *slog.Logger
	// missing answers a request that has no route.
	missing Missing
}

// Missing answers a request for a path that a surface knows the form of, and that has no
// route. It says false for any other one. The path is as it came, in whatever spelling.
type Missing func(w http.ResponseWriter, method, path string) bool

// Options is what a Guard needs. SignIns and Rights may be missing while every route is
// open. Without Missing, whatever has no route gets a line of text.
type Options struct {
	SignIns SignIns
	Rights  Rights
	// Address is the public one, as a browser writes it into the Origin header. Only the
	// routes for a browser and for AI tools need it.
	Address string
	Log     *slog.Logger
	Missing Missing
}

// New makes a Guard for these routes, or says which one cannot be served.
func New(o Options, routes ...Route) (*Guard, error) {
	if o.Log == nil {
		return nil, errors.New("guard: a log is needed")
	}
	g := &Guard{routes: map[string]Route{}, who: o.SignIns, rights: o.Rights, home: o.Address, log: o.Log, missing: o.Missing}
	for _, r := range routes {
		if err := errors.Join(r.check(), r.Rule.check(o), r.checkBrowser(o)); err != nil {
			return nil, fmt.Errorf("guard: route %q: %w", r.name(), err)
		}
		if _, twice := g.routes[r.name()]; twice {
			return nil, fmt.Errorf("guard: route %q is there twice", r.name())
		}
		g.routes[r.name()] = r
	}
	return g, nil
}

func (r Route) check() error {
	if r.Method == "" || strings.ToUpper(r.Method) != r.Method || !strings.HasPrefix(r.Path, "/") {
		return errors.New("it needs a method and a path")
	}
	if (&url.URL{Path: r.Path}).EscapedPath() != r.Path {
		return errors.New("its path has no plain spelling")
	}
	if r.Handler == nil {
		return errors.New("it has no handler")
	}
	if r.MaxBody < 0 {
		return errors.New("its limit is below zero")
	}
	return nil
}

// checkBrowser has every change in a browser come as something other than a GET, because
// another site can make a browser send one of those.
func (r Route) checkBrowser(o Options) error {
	switch {
	case !r.Rule.inBrowser():
		return nil
	case o.Address == "":
		return errors.New("it is for a browser, and the address of the Cloud is missing")
	case r.Method == http.MethodGet && o.Rights != nil && slices.ContainsFunc(r.Rule.actions, o.Rights.Changes):
		return errors.New("it makes a change with a GET")
	}
	return nil
}

// Rules gives each route that is served with its rule, for the test that compares them
// with a list of its own.
func (g *Guard) Rules() map[string]string {
	all := make(map[string]string, len(g.routes))
	for name, r := range g.routes {
		all[name] = r.Rule.String()
	}
	return all
}

// Rule says who may call a route. The zero Rule lets nobody through and is refused by New.
type Rule struct {
	kind    kind
	actions []string
	why     string
	// about is where an AI tool without a token learns how to get one.
	about string
	// cookie is the one that the handler of a route with a session gets to see.
	cookie string
}

type kind int

const (
	none kind = iota
	open
	signedIn
	usage
	page
	browser
	tool
)

// Open lets everybody through, and says why that is right.
func Open(why string) Rule { return Rule{kind: open, why: why} }

// SignedIn lets a person with an access token of the Cloud through. The actions are those
// that the use case asks the rights for.
func SignedIn(actions ...string) Rule { return Rule{kind: signedIn, actions: slices.Clone(actions)} }

// Usage lets a token of the identity provider through, which only adds that person's own
// usage.
func Usage(action string) Rule { return Rule{kind: usage, actions: []string{action}} }

// Page lets everybody through who comes with a browser, and says why that is right. A
// request that is not a GET has to come from a page of this Cloud. The cookies stay in the
// request: on such a route they are the proof itself.
func Page(why string) Rule { return Rule{kind: page, why: why} }

// Browser lets a person with a session in a browser through. It takes the cookie alone, and
// a change has to come from a page of this Cloud. The actions are as for SignedIn.
func Browser(actions ...string) Rule { return Rule{kind: browser, actions: slices.Clone(actions)} }

// Tool lets an AI tool through with a token that a person gave it for this very address. The
// token is the only thing that counts, and no cookie is one. A request from a page of another
// site is refused, and one that names no site is not from a page. About is the path of the
// document that says where a tool gets a token. A tool only reads.
func Tool(about string, actions ...string) Rule {
	return Rule{kind: tool, about: about, actions: slices.Clone(actions)}
}

// Seeing lets the handler of a Browser route see this one cookie as well. It cannot be the
// one with the session.
func (r Rule) Seeing(cookie string) Rule {
	r.cookie = cookie
	return r
}

// inBrowser says whether a rule is about pages. The others never look at a cookie.
func (r Rule) inBrowser() bool { return r.kind == page || r.kind == browser }

// follows says whether an answer is for the person who asks.
func (r Rule) follows() bool { return r.kind == signedIn || r.kind == browser || r.kind == tool }

func (r Rule) String() string {
	switch r.kind {
	case open:
		return "open: " + r.why
	case signedIn:
		return "signed in: " + strings.Join(r.actions, ", ")
	case tool:
		return "tool: " + strings.Join(r.actions, ", ")
	case usage:
		return "usage: " + strings.Join(r.actions, ", ")
	case page:
		return "page: " + r.why
	case browser:
		text := "browser: " + strings.Join(r.actions, ", ")
		if r.cookie != "" {
			text += ", with the cookie " + r.cookie
		}
		return text
	default:
		return "none"
	}
}

// changes says whether a call only makes a change. One that also reads counts as reading.
func (r Rule) changes(rights Rights) bool {
	return len(r.actions) > 0 && !slices.ContainsFunc(r.actions, func(a string) bool { return !rights.Changes(a) })
}

func (r Rule) check(o Options) error {
	if r.cookie != "" && (r.kind != browser || r.cookie == SessionCookie) {
		return errors.New("its handler may not see this cookie")
	}
	switch r.kind {
	case open, page:
		if r.why == "" {
			return errors.New("it is open and does not say why")
		}
		return nil
	case signedIn, usage, browser:
		return r.checkActions(o)
	case tool:
		if o.Address == "" || !strings.HasPrefix(r.about, "/") {
			return errors.New("it is for tools, and the address of the Cloud or of what they have to know is missing")
		}
		if o.Rights != nil && slices.ContainsFunc(r.actions, o.Rights.Changes) {
			return errors.New("it lets a tool make a change")
		}
		return r.checkActions(o)
	default:
		return errors.New("it names no rule")
	}
}

func (r Rule) checkActions(o Options) error {
	if o.SignIns == nil || o.Rights == nil {
		return errors.New("nobody here can tell who asks or what they may do")
	}
	if len(r.actions) == 0 {
		return errors.New("it names no action")
	}
	for _, action := range r.actions {
		if !o.Rights.Known(action) {
			return fmt.Errorf("the rights do not know the action %q", action)
		}
	}
	return nil
}
