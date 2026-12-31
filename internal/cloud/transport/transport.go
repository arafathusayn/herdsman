// Package transport is the only way from the Cloud to a task tool. It sends the operations
// of a tool's manifest to the one host of that tool, with the key of one connection. It
// sends each request once: whether another try is safe is for the caller to decide.
package transport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

const (
	timeLimit = 30 * time.Second
	sizeLimit = 8 << 20
)

// Keys opens the key of a place. The vault does.
type Keys interface {
	Open(context.Context, vault.Place) (secret.Text, error)
}

// Every error of this package is an *Error and one of the first two.
var (
	// ErrNothing says that nothing was changed in the tool, so it may be tried again.
	ErrNothing = errors.New("nothing was changed in the tool")
	// ErrUnclear says that a change was sent and that nobody knows whether it was made.
	ErrUnclear = errors.New("nobody knows whether the change was made")
	// ErrLimited is ErrNothing, because the tool takes no more before Error.Until.
	ErrLimited = errors.New("the tool takes no more requests now")
)

// Error says which operation failed, and never with which key, values or answer.
type Error struct {
	Operation string
	// Status is that of the tool's answer, 0 without one.
	Status int
	// Until is when ErrLimited ends.
	Until time.Time

	what   string
	causes []error
}

func (e *Error) Error() string {
	text := e.Operation + ": " + e.what
	if e.Status != 0 {
		text += fmt.Sprintf(" (status %d)", e.Status)
	}
	return text + "; " + e.causes[0].Error()
}

// Unwrap has one of the errors of this package first. After it can come the reason, if it
// is one of context or of the vault.
func (e *Error) Unwrap() []error { return e.causes }

// Answer is a whole answer of a tool, also one that says no.
type Answer struct {
	Status int
	Body   []byte
	// Time is that of the tool's clock, zero when it does not say.
	Time time.Time
}

// Transport sends requests to tools.
type Transport struct {
	keys    Keys
	tools   map[string]Tool
	budgets *budgets
	now     func() time.Time
	// ask is for questions, and change for operations that change something.
	ask, change http.RoundTripper
}

// New copies and checks the manifests, and makes a Transport for them.
func New(keys Keys, tools ...Tool) (*Transport, error) {
	return newTransport(publicNetwork(), keys, tools...)
}

func newTransport(n network, keys Keys, tools ...Tool) (*Transport, error) {
	t := &Transport{keys: keys, tools: map[string]Tool{}, budgets: newBudgets(), now: time.Now, ask: n.client(true), change: n.client(false)}
	for _, tool := range tools {
		tool = tool.clone()
		if err := tool.check(); err != nil {
			return nil, err
		}
		if _, twice := t.tools[tool.Name]; twice {
			return nil, fmt.Errorf("two manifests of %q", tool.Name)
		}
		t.tools[tool.Name] = tool
	}
	return t, nil
}

// Turn is the right to send one request now. It ends with Send or with Drop.
type Turn struct {
	t      *Transport
	place  vault.Place
	tool   Tool
	name   string
	what   Operation
	budget *budget
	used   atomic.Bool
}

// Reserve takes one request out of what a payer may ask of a tool. It waits while too many
// are open, for as long as a request may take. It fails at once with ErrLimited when the
// tool takes no more for now. So a caller waits first, then checks the person's rights, and
// then sends.
//
// payer names whose allowance it is, for the tool of p: the connection, or the person in a
// tool that counts all keys of one person together.
func (t *Transport) Reserve(ctx context.Context, p vault.Place, payer, operation string) (*Turn, error) {
	tool, ok := t.tools[p.Tool]
	o, offered := tool.Operations[operation]
	if !ok || !offered || p.Purpose != vault.API {
		// The name can be anything here, so it is not repeated.
		return nil, &Error{Operation: "an unknown operation", what: "no manifest offers it", causes: []error{ErrNothing}}
	}
	u := &Turn{t: t, place: p, tool: tool, name: operation, what: o}
	if payer == "" {
		return nil, u.fail("nobody was named whose allowance it is", ErrNothing)
	}
	ctx, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()
	var err error
	if u.budget, err = t.budgets.enter(ctx, t.now(), account{p.Tool, payer}, tool.Limits); err != nil {
		return nil, u.fail("no place became free, or the caller went away", ErrNothing, err)
	}
	if until, ok := t.budgets.take(u.budget, t.now(), o); !ok {
		t.budgets.leave(u.budget)
		return nil, u.limited(0, until)
	}
	return u, nil
}

// Drop gives the turn back. After Send it does nothing.
func (u *Turn) Drop() {
	if u.used.CompareAndSwap(false, true) {
		u.end(false)
	}
}

func (u *Turn) end(sent bool) {
	u.t.budgets.finish(u.budget, u.t.now(), u.what, sent)
	u.t.budgets.leave(u.budget)
}

func (u *Turn) fail(what string, causes ...error) *Error {
	return &Error{Operation: u.name, what: what, causes: causes}
}

func (u *Turn) limited(status int, until time.Time) *Error {
	e := u.fail("too many requests", ErrLimited, ErrNothing)
	e.Status, e.Until = status, until
	return e
}

// Send sends the request with values for its variables. An answer is given back whatever
// its status says, except for one that leaves it open whether something was changed.
func (u *Turn) Send(ctx context.Context, vars map[string]string) (Answer, error) {
	if !u.used.CompareAndSwap(false, true) {
		return Answer{}, u.fail("this turn is over", ErrNothing)
	}
	var sent atomic.Bool
	defer func() { u.end(sent.Load()) }()

	ctx, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()
	to, body, err := u.what.render(u.tool.Host, vars)
	if err != nil {
		return Answer{}, u.fail(err.Error(), ErrNothing)
	}
	key, err := u.t.keys.Open(ctx, u.place)
	if err != nil {
		return Answer{}, u.fail("the key of the connection cannot be used", ErrNothing, err)
	}
	// The store of the keys can need the values of ctx. The library must not get them.
	ctx = quiet{ctx}
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent.Store(true) }}
	request, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), u.what.Method, to.String(), bytes.NewReader(body))
	if err != nil {
		return Answer{}, u.fail("the request cannot be made", ErrNothing)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "herdsman-cloud")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set(u.tool.KeyHeader, u.tool.KeyPrefix+string(secret.Reveal(key)))

	client := u.t.ask
	if u.what.Changes {
		client = u.t.change
	}
	if body == nil && !u.what.Changes {
		// The library sends a question again by itself when a kept connection breaks, and we
		// would count one. It does not when it cannot know that this body is empty.
		// A change never has a kept connection. It goes out as one that is known to be empty,
		// because not every tool takes a body in chunks.
		request.Body, request.GetBody = io.NopCloser(bytes.NewReader(nil)), nil
	}
	// The tool may have asked for a pause since Reserve.
	if until, paused := u.t.budgets.paused(u.budget, u.t.now()); paused {
		return Answer{}, u.limited(0, until)
	}
	// RoundTrip follows no redirect and keeps no cookie, unlike http.Client.
	response, err := client.RoundTrip(request)
	if err != nil {
		return Answer{}, u.lost(ctx, sent.Load(), err)
	}
	sent.Store(true)
	defer response.Body.Close()
	until := u.t.budgets.heed(u.budget, u.t.now(), response.StatusCode, response.Header)
	if response.StatusCode == http.StatusTooManyRequests {
		return Answer{}, u.limited(response.StatusCode, until)
	}
	answer, err := io.ReadAll(io.LimitReader(response.Body, sizeLimit+1))
	if err != nil {
		return Answer{}, u.lost(ctx, true, err)
	}
	if what := odd(response, answer, secret.Reveal(key)); what != "" {
		e := u.fail(what, u.after(true))
		e.Status = response.StatusCode
		return Answer{}, e
	}
	return Answer{Status: response.StatusCode, Body: answer, Time: toolTime(time.Time{}, response.Header)}, nil
}

// after is what is known when no good answer came.
func (u *Turn) after(sent bool) error {
	if sent && u.what.Changes {
		return ErrUnclear
	}
	return ErrNothing
}

// lost describes the end of a connection. The error itself can have the address with its
// query, so only a known reason is passed on.
func (u *Turn) lost(ctx context.Context, sent bool, err error) *Error {
	after := u.after(sent)
	switch cause := ctx.Err(); {
	case errors.Is(err, errNotPublic):
		return u.fail(errNotPublic.Error(), after)
	case errors.Is(cause, context.DeadlineExceeded):
		return u.fail("the tool did not answer in time", after, cause)
	case cause != nil:
		return u.fail("the caller went away", after, cause)
	}
	return u.fail("the connection to the tool failed", after)
}

// odd says what is wrong with an answer that nobody should rely on.
func odd(r *http.Response, body, key []byte) string {
	encoding := r.Header.Get("Content-Encoding")
	switch {
	case r.StatusCode < 200 || r.StatusCode >= 300 && r.StatusCode < 400:
		return "the tool sent us elsewhere"
	case r.StatusCode >= 500 || r.StatusCode == http.StatusRequestTimeout:
		return "the tool has trouble"
	case len(body) > sizeLimit:
		return "the answer is too long"
	case encoding != "" && encoding != "identity":
		return "the answer is compressed, which nobody asked for"
	case len(key) > 0 && bytes.Contains(body, key):
		return "the answer repeats the key"
	}
	return ""
}

// quiet hides the values of a context. One of them can be a trace that is told every
// header, the key among them.
type quiet struct{ context.Context }

func (quiet) Value(any) any { return nil }
