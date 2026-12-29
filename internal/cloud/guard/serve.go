package guard

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// RetryAfter is how long a caller should wait after a trouble that can pass. A sender of
// usage has to get this number: see docs/adr/0050.
const RetryAfter = 30 * time.Second

// errNoCredential says that a request brings none, or more than one.
var errNoCredential = errors.New("no single bearer token")

// ServeHTTP implements http.Handler. Each request gets one line in the log, with names
// that are ours: the path, the address and the token of the caller are not in it.
func (g *Guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	begun := time.Now()
	route, found := g.find(r)
	line := []any{"request", rand.Text(), "route", "none", "rule", "none"}
	if found {
		line = []any{"request", line[1], "route", route.name(), "rule", route.Rule.String()}
	}
	r.Body = http.MaxBytesReader(w, r.Body, route.maxBody()) // Only through w it closes the connection.
	c := &call{who: g.who, ctx: r.Context(), changes: route.Rule.changes(g.rights), inBrowser: route.Rule.inBrowser(), ifHeard: route.Rule.inBrowser()}
	defer c.about(nil)
	out, more := newAnswer(route.Rule), []any(nil)
	if found {
		out, more = g.answer(c, route, r)
	} else if g.missing == nil || !g.missing(out, r.Method, r.URL.EscapedPath()) {
		http.Error(out, "not found, or not yours", http.StatusNotFound)
	}
	whole := false
	defer func() {
		if !whole {
			more = append(more, "cut", true)
		}
		g.log.Info("request", append(append(line, more...), "status", out.status, "ms", time.Since(begun).Milliseconds())...)
		if !whole {
			panic(http.ErrAbortHandler) // Only a cut of the connection shows that it is not whole.
		}
	}()
	whole = c.send(w, out)
}

// aborted stands for the answer of a handler that wants the connection to be cut.
var aborted = &answer{}

// answer asks the route, and looks at the sign-in before and after it. more is for the log.
func (g *Guard) answer(c *call, route Route, r *http.Request) (out *answer, more []any) {
	say := func(err error) *answer {
		no := newAnswer(route.Rule)
		refuse(no, route.Refuse, c.refusal(err))
		if c.inBrowser {
			no.header.Del("WWW-Authenticate") // A page takes no bearer token.
		}
		g.challenge(no, route, r)
		c.changes = false // Nothing that this answer says was done.
		c.about(nil)
		return no
	}
	defer func() {
		if p := recover(); p == http.ErrAbortHandler {
			out, more = aborted, []any{"aborted", true}
		} else if p != nil {
			// What it said could hold anything, so the log gets its type and the place.
			out, more = say(people.ErrUnavailable), []any{"panic", fmt.Sprintf("%T", p), slog.String("stack", string(debug.Stack()))}
		}
	}()
	who, err := g.identify(route.Rule, r)
	if err == nil && route.Rule.follows() {
		err = c.follow(who)
	}
	if err != nil {
		return say(err), []any{"refused", reason(err)}
	}
	out = newAnswer(route.Rule)
	route.Handler(out, withoutCredential(route.Rule, r.WithContext(c.context())), who)
	g.challenge(out, route, r)
	out.WriteHeader(http.StatusOK) // For a handler that wrote nothing.
	if out.tooLong {
		return say(errTooLong), []any{"refused", "too long an answer"}
	}
	if err := c.may(out); err != nil {
		return say(err), []any{"refused", reason(err)}
	}
	return out, nil
}

// challenge tells an AI tool that has to have another token where it gets one.
func (g *Guard) challenge(a *answer, route Route, r *http.Request) {
	if route.Rule.kind != tool || a.status != http.StatusUnauthorized {
		return
	}
	text := `Bearer resource_metadata="` + g.home + route.Rule.about + `"`
	if _, err := bearer(r); err == nil {
		text += `, error="invalid_token"`
	}
	a.header.Set("WWW-Authenticate", text)
}

// find takes a path only in its plain spelling. A proxy in front could read another one as
// another path, and let through what it should not.
func (g *Guard) find(r *http.Request) (Route, bool) {
	if r.URL.EscapedPath() != r.URL.Path {
		return Route{}, false
	}
	route, found := g.routes[r.Method+" "+r.URL.Path]
	return route, found
}

func (g *Guard) identify(rule Rule, r *http.Request) (people.Subject, error) {
	switch rule.kind {
	case open:
		return people.Subject{}, nil
	case page:
		return people.Subject{}, g.fromHere(r)
	case browser:
		return g.identifyBrowser(r)
	case tool:
		if _, named := r.Header["Origin"]; named && g.fromHere(r) != nil {
			return people.Subject{}, errElsewhere
		}
	}
	token, err := bearer(r)
	if err != nil {
		return people.Subject{}, err
	}
	switch rule.kind {
	case signedIn:
		return g.who.Authenticate(r.Context(), token)
	case tool:
		return g.who.AuthenticateMCP(r.Context(), token, g.home+r.URL.Path)
	case usage:
		return g.who.AuthenticateUsage(r.Context(), token)
	default:
		return people.Subject{}, people.ErrNotSignedIn // New refuses such a route.
	}
}

// bearer takes the token from the one header where it may be.
func bearer(r *http.Request) (string, error) {
	all := r.Header.Values("Authorization")
	if len(all) != 1 {
		return "", errNoCredential
	}
	scheme, token, _ := strings.Cut(all[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " ,\t") {
		return "", errNoCredential
	}
	return token, nil
}

// withoutCredential keeps the token from the handler, which could write it down.
func withoutCredential(rule Rule, r *http.Request) *http.Request {
	r = r.WithContext(r.Context())
	r.Header = r.Header.Clone()
	r.Header.Del("Authorization")
	if rule.kind == page {
		return r
	}
	seen := r.CookiesNamed(rule.cookie)
	r.Header.Del("Cookie")
	for _, one := range seen {
		r.AddCookie(one) // Each of them, so that two of one name are noticed.
	}
	return r
}

// Deny says no to somebody whose sign-in does not count any more, for a use case that
// notices it behind the guard. It writes a line of text.
func Deny(w http.ResponseWriter, err error) { refuse(w, nil, err) }

// refuse says no. Only a certain refusal is one: every other trouble can pass, and a
// sender that gets a 500 drops what it has.
func refuse(w http.ResponseWriter, as Refuse, err error) {
	if as == nil && people.ReasonOf(err) == people.PersonRemoved { // Another token would not help.
		http.Error(w, "no access any more", http.StatusForbidden)
		return
	}
	status := http.StatusServiceUnavailable
	if errors.Is(err, errElsewhere) {
		status = http.StatusForbidden
	} else if errors.Is(err, people.ErrNotSignedIn) || errors.Is(err, people.ErrProofRefused) || errors.Is(err, errNoCredential) {
		status = http.StatusUnauthorized
		w.Header().Set("WWW-Authenticate", "Bearer")
	} else {
		w.Header().Set("Retry-After", strconv.Itoa(int(RetryAfter.Seconds())))
	}
	switch {
	case as != nil:
		as(w, status)
	case status == http.StatusForbidden:
		http.Error(w, "not from here", status)
	case status == http.StatusUnauthorized:
		http.Error(w, "sign in again", status)
	default:
		http.Error(w, "not available now, try again later", status)
	}
}

// reason is a word for the log. The text of an unknown error could hold anything.
func reason(err error) string {
	switch {
	case errors.Is(err, errNoCredential):
		return "no credential"
	case errors.Is(err, errElsewhere):
		return "from another site"
	case people.ReasonOf(err) != "":
		return string(people.ReasonOf(err))
	case errors.Is(err, people.ErrClock):
		return "clock"
	case errors.Is(err, people.ErrRightsLost):
		return "rights lost"
	case errors.Is(err, people.ErrUnavailable):
		return "unavailable"
	default:
		return fmt.Sprintf("error %T", err)
	}
}
