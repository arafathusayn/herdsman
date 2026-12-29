package guard

import (
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// retryAfter is how many seconds a caller should wait after a trouble that can pass. A
// sender of usage has to get this number: see docs/adr/0050.
const retryAfter = "30"

// errNoCredential says that a request brings none, or more than one.
var errNoCredential = errors.New("no single bearer token")

// ServeHTTP implements http.Handler. Each request gets one line in the log, with names
// that are ours: the path, the address and the token of the caller are not in it.
func (g *Guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	begun, out := time.Now(), &answer{ResponseWriter: w}
	route, found := g.find(r)
	line := []any{"request", rand.Text(), "route", "none", "rule", "none"}
	if found {
		line = []any{"request", line[1], "route", route.name(), "rule", route.Rule.String()}
	}
	defer func() {
		if p := recover(); p != nil {
			line = append(line, g.panicked(out, p)...)
		}
		g.log.Info("request", append(line, "status", out.status, "ms", time.Since(begun).Milliseconds())...)
		if out.broken {
			panic(http.ErrAbortHandler)
		}
	}()
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("X-Content-Type-Options", "nosniff")
	r.Body = http.MaxBytesReader(w, r.Body, route.maxBody()) // Only through w it closes the connection.
	if !found {
		http.Error(out, "not found, or not yours", http.StatusNotFound)
	} else if who, err := g.identify(route.Rule, r); err != nil {
		line = append(line, "refused", reason(err))
		Refuse(out, err)
	} else {
		route.Handler(out, withoutCredential(r), who)
		out.finish()
	}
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

// panicked answers for a handler that failed. What it said could hold anything, so the log
// gets its type and the place.
func (g *Guard) panicked(out *answer, p any) []any {
	// When the answer has begun, only a cut of the connection shows that it is not whole.
	out.broken = out.status != 0 || p == http.ErrAbortHandler
	if p == http.ErrAbortHandler {
		return []any{"aborted", true}
	}
	if !out.broken {
		Refuse(out, people.ErrUnavailable)
	}
	return []any{"panic", fmt.Sprintf("%T", p), slog.String("stack", string(debug.Stack()))}
}

func (g *Guard) identify(rule Rule, r *http.Request) (people.Subject, error) {
	if rule.kind == open {
		return people.Subject{}, nil
	}
	token, err := bearer(r)
	if err != nil {
		return people.Subject{}, err
	}
	switch rule.kind {
	case signedIn:
		return g.who.Authenticate(r.Context(), token)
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
func withoutCredential(r *http.Request) *http.Request {
	r = r.WithContext(r.Context())
	r.Header = r.Header.Clone()
	r.Header.Del("Authorization")
	return r
}

// Refuse says no to somebody whose sign-in does not count, also when a use case notices
// that later. Only a certain refusal is one: every other trouble can pass, and a sender
// that gets a 500 drops what it has.
func Refuse(w http.ResponseWriter, err error) {
	if people.ReasonOf(err) == people.PersonRemoved { // Another token would not help.
		http.Error(w, "no access any more", http.StatusForbidden)
		return
	}
	if errors.Is(err, people.ErrNotSignedIn) || errors.Is(err, people.ErrProofRefused) || errors.Is(err, errNoCredential) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "sign in again", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Retry-After", retryAfter)
	http.Error(w, "not available now, try again later", http.StatusServiceUnavailable)
}

// reason is a word for the log. The text of an unknown error could hold anything.
func reason(err error) string {
	switch {
	case errors.Is(err, errNoCredential):
		return "no credential"
	case people.ReasonOf(err) != "":
		return string(people.ReasonOf(err))
	case errors.Is(err, people.ErrClock):
		return "clock"
	case errors.Is(err, people.ErrUnavailable):
		return "unavailable"
	default:
		return fmt.Sprintf("error %T", err)
	}
}

// answer remembers what was sent.
type answer struct {
	http.ResponseWriter
	status int
	broken bool
}

func (a *answer) WriteHeader(status int) {
	if a.status == 0 && status >= 200 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

// finish is for a handler that wrote nothing, which net/http sends as a 200.
func (a *answer) finish() {
	if a.status == 0 {
		a.status = http.StatusOK
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.finish()
	return a.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }
