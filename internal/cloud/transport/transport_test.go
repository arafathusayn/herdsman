package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
)

const canary = "canary-key-7f3a"

// world is a tool on this computer. Its name leads to a public address, and the last step
// of the connection leads here, so that every check of addresses is in force and nothing
// leaves the computer.
type world struct {
	t         *testing.T
	server    *httptest.Server
	transport *Transport
	// lookups counts the questions for the name, and found answers each one.
	lookups atomic.Int32
	found   func(n int32) []netip.Addr
	mu      sync.Mutex
	dialed  []string
	keyErr  error
}

var publicAddress = netip.MustParseAddr("8.8.8.8")

func (w *world) Open(context.Context, vault.Place) (secret.Text, error) {
	return secret.New([]byte(canary)), w.keyErr
}

func start(t *testing.T, tool Tool, answer http.HandlerFunc) *world {
	t.Helper()
	w := &world{t: t, server: httptest.NewUnstartedServer(answer), found: func(int32) []netip.Addr { return []netip.Addr{publicAddress} }}
	w.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	w.server.StartTLS()
	t.Cleanup(w.server.Close)
	roots := w.server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	var err error
	w.transport, err = newTransport(network{
		lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host != tool.Host {
				t.Errorf("asked for the address of %q", host)
			}
			return w.found(w.lookups.Add(1)), nil
		},
		connect: func(ctx context.Context, network, address string) (net.Conn, error) {
			w.mu.Lock()
			w.dialed = append(w.dialed, address)
			w.mu.Unlock()
			return new(net.Dialer).DialContext(ctx, network, w.server.Listener.Addr().String())
		},
		tls: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}, w, tool)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func example() Tool {
	return Tool{
		Name: "tool", Host: "example.com", KeyHeader: "Authorization", KeyPrefix: "Bearer ",
		Operations: map[string]Operation{
			"task.read": {Method: "GET", Path: "/api/task/{id}", Query: map[string]any{"page": Var("page"), "deep": "true"},
				Vars: map[string]Spec{"id": {Most: 20}, "page": {Kind: Whole, Most: 5, Optional: true}}, Points: 1},
			"task.update": {Method: "PUT", Changes: true, Path: "/api/task/{id}",
				Body: map[string]any{"name": Var("name"), "assignees": map[string]any{"add": Var("add")}},
				Vars: map[string]Spec{"id": {Most: 20}, "name": {Most: 20, Optional: true}, "add": {Kind: Wholes, Most: 50, Optional: true}}, Points: 5},
			"graph.read": {Method: "POST", Path: "/graphql", Body: map[string]any{"query": "query($i:String!){issue(id:$i){id}}", "variables": map[string]any{"i": Var("i")}},
				Vars: map[string]Spec{"i": {Most: 20}}, Points: 1},
		},
	}
}

func read(r *http.Request) string {
	body, _ := io.ReadAll(r.Body)
	return string(body)
}

// sentNow does what the library does when it has a connection.
func sentNow(r *http.Request) {
	httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
}

func place() vault.Place { return vaulttest.Place(1, vault.API) }

func (w *world) send(operation string, vars map[string]string) (Answer, error) {
	w.t.Helper()
	turn, err := w.transport.Reserve(w.t.Context(), place(), "payer", operation)
	if err != nil {
		return Answer{}, err
	}
	defer turn.Drop()
	return turn.Send(w.t.Context(), vars)
}

var id = map[string]string{"id": "T1"}

func TestARequestIsWhatTheManifestSays(t *testing.T) {
	type seen struct{ method, uri, host, body, key, kind string }
	var got seen
	w := start(t, example(), func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = seen{r.Method, r.RequestURI, r.Host, string(body), r.Header.Get("Authorization"), r.Header.Get("Content-Type")}
		rw.Header().Set("Date", "Mon, 02 Mar 2026 10:00:00 GMT")
		rw.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(rw, `{"err":"no"}`)
	})
	const key = "Bearer " + canary
	for _, c := range []struct {
		operation string
		vars      map[string]string
		want      seen
	}{
		{"task.read", id, seen{"GET", "/api/task/T1?deep=true", "example.com", "", key, ""}},
		{"task.read", map[string]string{"id": "T1", "page": "2"}, seen{"GET", "/api/task/T1?deep=true&page=2", "example.com", "", key, ""}},
		{"task.update", map[string]string{"id": "T1", "name": `a"b`, "add": "[1,9007199254740993]"}, seen{"PUT", "/api/task/T1", "example.com", `{"assignees":{"add":[1,9007199254740993]},"name":"a\"b"}`, key, "application/json"}},
		{"task.update", map[string]string{"id": "T1", "name": ""}, seen{"PUT", "/api/task/T1", "example.com", `{"assignees":{},"name":""}`, key, "application/json"}},
		{"graph.read", map[string]string{"i": `"}){x}`}, seen{"POST", "/graphql", "example.com", `{"query":"query($i:String!){issue(id:$i){id}}","variables":{"i":"\"}){x}"}}`, key, "application/json"}},
	} {
		answer, err := w.send(c.operation, c.vars)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("sent %+v\nwant %+v", got, c.want)
		}
		if answer.Status != 404 || string(answer.Body) != `{"err":"no"}` || !answer.Time.Equal(time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)) {
			t.Errorf("answer %+v", answer)
		}
	}
	for _, address := range w.dialed {
		if address != "8.8.8.8:443" {
			t.Error("connected to", address)
		}
	}
}

func TestWhatAManifestDoesNotOfferIsNotSent(t *testing.T) {
	var asked atomic.Int32
	w := start(t, example(), func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	other, hook := place(), place()
	other.Tool, hook.Purpose = "another", vault.Webhook
	for name, c := range map[string]struct {
		p         vault.Place
		operation string
	}{"operation": {place(), "task.delete"}, "tool": {other, "task.read"}, "purpose": {hook, "task.read"}} {
		if _, err := w.transport.Reserve(t.Context(), c.p, "payer", c.operation); !errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), "no manifest offers it") || strings.Contains(err.Error(), c.operation) {
			t.Errorf("another %s: %v", name, err)
		}
	}
	for name, vars := range map[string]map[string]string{
		"no id": {}, "an empty id": {"id": ""}, "a path as id": {"id": "a/../b"}, "dots as id": {"id": ".."}, "an id with a question": {"id": "a?b"}, "a coded id": {"id": "a%2Fb"},
		"a long id": {"id": strings.Repeat("a", 21)}, "an unknown variable": {"id": "T1", "host": "evil.example"}, "a page that is no number": {"id": "T1", "page": "1&x=y"}, "a page with zeros": {"id": "T1", "page": "01"},
	} {
		_, err := w.send("task.read", vars)
		if !errors.Is(err, ErrNothing) || errors.Is(err, ErrUnclear) || !strings.Contains(err.Error(), "value for") {
			t.Errorf("%s: %v", name, err)
		}
		for _, v := range vars {
			if len(v) > 3 && strings.Contains(fmt.Sprint(err), v) {
				t.Errorf("%s: the error repeats the value: %v", name, err)
			}
		}
	}
	for name, vars := range map[string]map[string]string{
		"text for a list": {"add": "1"}, "null for a list": {"add": "null"}, "null in a list": {"add": "[null]"}, "texts for numbers": {"add": `["1"]`}, "two lists": {"add": "[1][2]"}, "no UTF-8": {"name": "\xff"},
	} {
		vars["id"] = "T1"
		if _, err := w.send("task.update", vars); !errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), "wrong value for") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := w.send("graph.read", nil); !errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), "no value for") {
		t.Error("a missing value:", err)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests left", n)
	}
	if _, err := w.send("task.read", id); err != nil || asked.Load() != 1 {
		t.Error("a right request does not arrive, so this test shows nothing:", err)
	}
}

func TestTheOtherKindsOfValues(t *testing.T) {
	for _, c := range []struct {
		kind       Kind
		text, want string
	}{{TextOrNull, "", "null"}, {TextOrNull, "a", `"a"`}, {Texts, `["a","b"]`, `["a","b"]`}, {Texts, "[]", "[]"}, {Whole, "-7", "-7"}, {Text, "null", `"null"`}} {
		o := Operation{Path: "/", Body: []any{Var("v"), Var("none"), true, nil, 3}, Vars: map[string]Spec{"v": {Kind: c.kind, Most: 20}, "none": {Optional: true}}}
		if _, body, err := o.render("h", map[string]string{"v": c.text}); err != nil || string(body) != "["+c.want+",true,null,3]" {
			t.Errorf("%v %q: %s %v", c.kind, c.text, body, err)
		}
	}
}

func TestManifestsAreChecked(t *testing.T) {
	for name, change := range map[string]func(*Tool){
		"no name":                  func(m *Tool) { m.Name = "" },
		"an address as host":       func(m *Tool) { m.Host = "127.0.0.1" },
		"a host with a port":       func(m *Tool) { m.Host = "example.com:80" },
		"a host with a user":       func(m *Tool) { m.Host = "a@example.com" },
		"a short host":             func(m *Tool) { m.Host = "localhost" },
		"a header with a line":     func(m *Tool) { m.KeyHeader = "A\r\nB" },
		"a prefix with a line":     func(m *Tool) { m.KeyPrefix = "A\r\nB" },
		"a limit without a number": func(m *Tool) { m.Limits = []Limit{{Per: time.Second}} },
		"a limit without a time":   func(m *Tool) { m.Limits = []Limit{{Most: 1}} },
		"an operation above it":    func(m *Tool) { m.Limits = []Limit{{Most: 4, Per: time.Second, Points: true}} },
		"an operation for nothing": func(m *Tool) {
			m.Limits = []Limit{{Most: 4, Per: 1, Points: true}}
			m.edit(func(o *Operation) { o.Points = 0 })
		},
		"a GET that changes":        func(m *Tool) { m.edit(func(o *Operation) { o.Changes = true }) },
		"a GET with a body":         func(m *Tool) { m.edit(func(o *Operation) { o.Body = "x" }) },
		"a DELETE that says no":     func(m *Tool) { m.edit(func(o *Operation) { o.Method = "DELETE" }) },
		"an unknown method":         func(m *Tool) { m.edit(func(o *Operation) { o.Method = "CONNECT" }) },
		"a path without a slash":    func(m *Tool) { m.edit(func(o *Operation) { o.Path = "a/{id}" }) },
		"a path to another host":    func(m *Tool) { m.edit(func(o *Operation) { o.Path = "//evil.example/{id}" }) },
		"a path upwards":            func(m *Tool) { m.edit(func(o *Operation) { o.Path = "/../{id}" }) },
		"a path with a question":    func(m *Tool) { m.edit(func(o *Operation) { o.Path = "/{id}?a=b" }) },
		"an optional path":          func(m *Tool) { m.edit(func(o *Operation) { o.Vars["id"] = Spec{Most: 2, Optional: true} }) },
		"a list in the path":        func(m *Tool) { m.edit(func(o *Operation) { o.Vars["id"] = Spec{Most: 2, Kind: Texts} }) },
		"a list in the query":       func(m *Tool) { m.edit(func(o *Operation) { o.Vars["page"] = Spec{Most: 2, Kind: Texts} }) },
		"a number in the query":     func(m *Tool) { m.edit(func(o *Operation) { o.Query["deep"] = 1 }) },
		"a variable for nothing":    func(m *Tool) { m.edit(func(o *Operation) { o.Vars["more"] = Spec{Most: 2} }) },
		"a variable without a size": func(m *Tool) { m.edit(func(o *Operation) { o.Vars["id"] = Spec{} }) },
		"a variable without a form": func(m *Tool) { m.edit(func(o *Operation) { o.Vars["page"] = Spec{Most: 1, Kind: 9} }) },
		"a variable that is not there": func(m *Tool) {
			m.edit(func(o *Operation) { o.Method, o.Changes, o.Body = "PUT", true, []any{Var("none")} })
		},
		"a body of another kind": func(m *Tool) { m.edit(func(o *Operation) { o.Method, o.Changes, o.Body = "PUT", true, 1.5 }) },
	} {
		tool := example()
		change(&tool)
		if _, err := New(nil, tool); err == nil {
			t.Errorf("%s was not refused", name)
		}
	}
	if _, err := New(nil, example(), example()); err == nil {
		t.Error("the same tool twice was not refused")
	}
	if _, err := New(nil, example()); err != nil {
		t.Error(err)
	}
}

// edit changes the operation task.read, and leaves it as the only one.
func (t *Tool) edit(change func(*Operation)) {
	o := t.Operations["task.read"]
	change(&o)
	t.Operations = map[string]Operation{"task.read": o}
}

// Whatever goes wrong after a change has left, nobody knows whether it was made. The same
// trouble with a question changes nothing. Nothing is sent twice.
func TestAnUnclearEndIsNotAFailure(t *testing.T) {
	hang := make(chan struct{})
	defer close(hang)
	what := map[string]string{
		"no answer": "connection to the tool failed", "half an answer": "connection to the tool failed", "500": "status 500", "504": "status 504", "408": "status 408",
		"another place, 302": "status 302", "another place, 308": "status 308", "a compressed answer": "compressed", "an endless answer": "too long", "an answer with a key": "repeats the key",
	}
	for name, answer := range map[string]http.HandlerFunc{
		"no answer": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
		"half an answer": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Length", "9")
			fmt.Fprint(rw, "{")
		},
		"500": func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(500) },
		"504": func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(504) },
		"408": func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(408) },
		"another place, 302": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "https://evil.example/", http.StatusFound)
		},
		"another place, 308": func(rw http.ResponseWriter, r *http.Request) {
			http.Redirect(rw, r, "/api/task/T2", http.StatusPermanentRedirect)
		},
		"a compressed answer": func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Encoding", "gzip")
			fmt.Fprint(rw, "x")
		},
		"an endless answer":    func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write(make([]byte, sizeLimit+1)) },
		"an answer with a key": func(rw http.ResponseWriter, r *http.Request) { fmt.Fprint(rw, r.Header) },
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			w := start(t, example(), func(rw http.ResponseWriter, r *http.Request) { asked.Add(1); answer(rw, r) })
			_, err := w.send("task.update", id)
			if !errors.Is(err, ErrUnclear) || errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), what[name]) {
				t.Errorf("a change: %v", err)
			}
			if n := asked.Load(); n != 1 {
				t.Errorf("the change was sent %d times", n)
			}
			if _, err := w.send("task.read", id); !errors.Is(err, ErrNothing) || errors.Is(err, ErrUnclear) || !strings.Contains(err.Error(), what[name]) {
				t.Errorf("a question: %v", err)
			}
			if asked.Load() < 2 {
				t.Error("the question did not arrive")
			}
			if strings.Contains(fmt.Sprint(err), "evil") {
				t.Error("the error repeats what the tool said:", err)
			}
		})
	}
}

func TestTheLongestAnswerIsWhole(t *testing.T) {
	w := start(t, example(), func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write(make([]byte, sizeLimit)) })
	if answer, err := w.send("task.read", id); err != nil || len(answer.Body) != sizeLimit {
		t.Error(len(answer.Body), err)
	}
}

// A tool closes kept connections when it likes. A change must not run into that, because
// it would be unclear each time.
func TestAChangeNeverUsesAnOldConnection(t *testing.T) {
	var mu sync.Mutex
	from := map[string]int{}
	w := start(t, example(), func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		from[r.Method+r.RemoteAddr]++
		mu.Unlock()
	})
	for range 3 {
		for _, operation := range []string{"task.read", "task.update"} {
			if _, err := w.send(operation, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	// One connection for all questions, and one for each change.
	if len(from) != 4 {
		t.Error("connections:", from)
	}
}

func TestAChangeWithoutABodyIsNotInChunks(t *testing.T) {
	methods := []string{"POST", "PUT", "PATCH", "DELETE"}
	tool := example()
	for _, method := range methods {
		tool.Operations["task."+method] = Operation{Method: method, Changes: true, Path: "/api/task/{id}", Vars: map[string]Spec{"id": {Most: 20}}, Points: 1}
	}
	var arrived []string
	w := start(t, tool, func(_ http.ResponseWriter, r *http.Request) {
		arrived = append(arrived, r.Method)
		length := r.Header.Get("Content-Length")
		if len(r.TransferEncoding) != 0 || r.ContentLength != 0 || read(r) != "" || length != "0" && (length != "" || r.Method != "DELETE") {
			t.Errorf("%s: %v, a length of %d, %q", r.Method, r.TransferEncoding, r.ContentLength, length)
		}
	})
	for _, method := range methods {
		if _, err := w.send("task."+method, id); err != nil {
			t.Error(err)
		}
	}
	if !slices.Equal(arrived, methods) {
		t.Errorf("%v arrived, want %v", arrived, methods)
	}
}

func TestWhatNeverLeftChangedNothing(t *testing.T) {
	var asked atomic.Int32
	w := start(t, example(), func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	// Without this, a dead connection would pass as well.
	if _, err := w.send("task.update", id); err != nil || asked.Swap(0) != 1 {
		t.Fatal(err)
	}
	w.keyErr = vault.ErrNone
	if _, err := w.send("task.update", id); !errors.Is(err, ErrNothing) || !errors.Is(err, vault.ErrNone) {
		t.Error("without a key:", err)
	}
	w.keyErr = nil
	w.found = func(int32) []netip.Addr { return nil }
	if _, err := w.send("task.update", id); !errors.Is(err, ErrNothing) {
		t.Error("without an address:", err)
	}
	w.found = func(int32) []netip.Addr { return []netip.Addr{publicAddress} }
	w.transport.change.(*http.Transport).TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if _, err := w.send("task.update", id); !errors.Is(err, ErrNothing) {
		t.Error("with a certificate that nobody trusts:", err)
	}
	if asked.Load() != 0 || len(w.dialed) != 2 {
		t.Error("something was sent, or not even tried:", w.dialed)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 20 { // A free slot must not win by chance.
		if _, err := w.transport.Reserve(ctx, place(), "payer", "task.update"); !errors.Is(err, ErrNothing) || !errors.Is(err, context.Canceled) {
			t.Fatal("a caller who is gone got a turn:", err)
		}
	}
}

func TestATurnIsForOneRequest(t *testing.T) {
	var asked atomic.Int32
	w := start(t, example(), func(http.ResponseWriter, *http.Request) { asked.Add(1) })
	turn, err := w.transport.Reserve(t.Context(), place(), "payer", "task.update")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turn.Send(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	turn.Drop()
	if _, err := turn.Send(t.Context(), id); !errors.Is(err, ErrNothing) || asked.Load() != 1 {
		t.Errorf("a second request with the same turn: %v, sent %d", err, asked.Load())
	}
}

func TestACallerCanStop(t *testing.T) {
	arrived, end := make(chan struct{}, 2), make(chan struct{})
	w := start(t, example(), func(http.ResponseWriter, *http.Request) { arrived <- struct{}{}; <-end })
	defer close(end)
	for operation, want := range map[string]error{"task.update": ErrUnclear, "task.read": ErrNothing} {
		turn, err := w.transport.Reserve(t.Context(), place(), "payer", operation)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		go func() { <-arrived; cancel() }()
		if _, err := turn.Send(ctx, id); !errors.Is(err, want) || !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", operation, err)
		}
	}
}

// A tool that takes the request and then says nothing, or that sends its answer drop by
// drop, holds nobody up for longer than the limit.
func TestASilentToolEnds(t *testing.T) {
	for name, drops := range map[string]bool{"silent": false, "drop by drop": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport, err := newTransport(network{}, &world{t: t}, example())
				if err != nil {
					t.Fatal(err)
				}
				transport.change = roundTrip(func(r *http.Request) (*http.Response, error) {
					sentNow(r)
					if !drops {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(dripping{r.Context()})}, nil
				})
				turn, err := transport.Reserve(t.Context(), place(), "payer", "task.update")
				if err != nil {
					t.Fatal(err)
				}
				begin := time.Now()
				_, err = turn.Send(t.Context(), id)
				if took := time.Since(begin); took != timeLimit || !errors.Is(err, ErrUnclear) || !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("after %v: %v", took, err)
				}
			})
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type dripping struct{ ctx context.Context }

func (d dripping) Read(p []byte) (int, error) {
	select {
	case <-d.ctx.Done():
		return 0, d.ctx.Err()
	case <-time.After(time.Second):
		return copy(p, "x"), nil
	}
}

func TestAddressesThatAreNotPublic(t *testing.T) {
	for _, text := range []string{
		"127.0.0.1", "127.8.9.1", "::1", "0.0.0.0", "::", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "fd00::1", "fc00::1",
		"169.254.169.254", "fe80::1", "fe80::1%en0", "2606:4700::1%en0", "100.64.0.1", "100.127.255.255", "224.0.0.1", "ff02::1", "255.255.255.255", "240.0.0.1", "0.1.2.3",
		"192.0.0.1", "192.0.2.1", "192.88.99.1", "198.18.0.1", "198.19.255.255", "198.51.100.1", "203.0.113.1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "64:ff9b::7f00:1", "64:ff9b:1::1", "2002:7f00:1::1", "2001::1", "2001:db8::1", "3fff::1", "4000::1", "fec0::1", "::7f00:1",
	} {
		if public(netip.MustParseAddr(text)) {
			t.Errorf("%s counts as public", text)
		}
	}
	for _, text := range []string{"8.8.8.8", "1.1.1.1", "100.63.255.255", "100.128.0.1", "172.32.0.1", "198.20.0.1", "2606:4700::1", "2001:4860:4860::8888", "::ffff:8.8.8.8"} {
		if !public(netip.MustParseAddr(text)) {
			t.Errorf("%s does not count as public", text)
		}
	}
	if public(netip.Addr{}) {
		t.Error("no address counts as public")
	}
}

func TestNoConnectionToAnInsideAddress(t *testing.T) {
	inside := netip.MustParseAddr("169.254.169.254")
	for name, found := range map[string][]netip.Addr{"alone": {inside}, "after a public one": {publicAddress, inside}, "hidden in IPv6": {netip.MustParseAddr("::ffff:169.254.169.254")}} {
		var arrived atomic.Int32
		w := start(t, example(), func(http.ResponseWriter, *http.Request) { arrived.Add(1) })
		// The same way out works for a public address, so the refusal is about the address.
		if _, err := w.send("task.update", id); err != nil || arrived.Load() != 1 || len(w.dialed) != 1 {
			t.Fatalf("%s: a public address: %v, connected to %v", name, err, w.dialed)
		}
		w.found = func(int32) []netip.Addr { return found }
		_, err := w.send("task.update", id)
		if !errors.Is(err, ErrNothing) || !strings.Contains(fmt.Sprint(err), "not public") || len(w.dialed) != 1 || arrived.Load() != 1 {
			t.Errorf("%s: %v, connected to %v", name, err, w.dialed)
		}
	}
}

// The name is asked for once for a connection. When it leads inside a moment later, the
// connection still goes where the check was made, and the next one is refused.
func TestANameThatChangesBetweenCheckAndConnection(t *testing.T) {
	w := start(t, example(), func(http.ResponseWriter, *http.Request) {})
	w.found = func(n int32) []netip.Addr {
		if n == 1 {
			return []netip.Addr{publicAddress}
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	}
	if _, err := w.send("task.update", id); err != nil {
		t.Error(err)
	}
	if n := w.lookups.Load(); n != 1 || len(w.dialed) != 1 || w.dialed[0] != "8.8.8.8:443" {
		t.Errorf("asked %d times, connected to %v", n, w.dialed)
	}
	if _, err := w.send("task.update", id); !errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), "not public") || len(w.dialed) != 1 {
		t.Errorf("the second one: %v, connected to %v", err, w.dialed)
	}
}

func TestTheNextAddressIsTriedWhenOneIsDown(t *testing.T) {
	var tried []string
	n := network{
		lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("2606:4700::1"), publicAddress}, nil
		},
		connect: func(_ context.Context, _, address string) (net.Conn, error) {
			tried = append(tried, address)
			if len(tried) == 1 {
				return nil, errors.New("down")
			}
			c, _ := net.Pipe()
			return c, nil
		},
	}
	if _, err := n.dial(t.Context(), "tcp", "example.com:443"); err != nil || strings.Join(tried, " ") != "[2606:4700::1]:443 8.8.8.8:443" {
		t.Error(tried, err)
	}
}

func TestTheRealNetworkIsChecked(t *testing.T) {
	n := publicNetwork()
	errReached := errors.New("reached")
	n.connect = func(context.Context, string, string) (net.Conn, error) { return nil, errReached }
	n.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.IPv6Loopback()}, nil
	}
	c := n.client(true)
	if c.Proxy != nil {
		t.Error("it uses a proxy")
	}
	if c.TLSClientConfig.InsecureSkipVerify || c.TLSClientConfig.KeyLogWriter != nil || c.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		t.Error("its TLS is weak")
	}
	if c.Protocols.HTTP2() || c.Protocols.UnencryptedHTTP2() {
		t.Error("it speaks HTTP/2")
	}
	if _, err := c.DialContext(t.Context(), "tcp", "example.com:443"); !errors.Is(err, errNotPublic) || errors.Is(err, errReached) {
		t.Error(err)
	}
	n.lookup = func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{publicAddress}, nil }
	if _, err := n.client(true).DialContext(t.Context(), "tcp", "example.com:443"); !errors.Is(err, errReached) {
		t.Error("a public address:", err)
	}
}

func TestAProxyOfTheEnvironmentIsNotUsed(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	w := start(t, example(), func(http.ResponseWriter, *http.Request) {})
	if _, err := w.send("task.read", id); err != nil {
		t.Error(err)
	}
}

// A context of the caller can carry a trace that is told every header.
func TestATraceOfTheCallerSeesNoKey(t *testing.T) {
	w := start(t, example(), func(http.ResponseWriter, *http.Request) {})
	var seen bytes.Buffer
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		WroteHeaderField: func(key string, values []string) { fmt.Fprintln(&seen, key, values) },
		Got1xxResponse:   func(int, textproto.MIMEHeader) error { return nil },
	})
	turn, err := w.transport.Reserve(ctx, place(), "payer", "task.read")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turn.Send(ctx, id); err != nil || seen.Len() != 0 {
		t.Errorf("%v, the trace saw %q", err, seen.String())
	}
}

// The library would send the second question again on a new connection, and nobody would
// have counted that.
func TestAQuestionIsSentOnce(t *testing.T) {
	var arrived atomic.Int32
	w := start(t, example(), func(rw http.ResponseWriter, r *http.Request) {
		if len(r.TransferEncoding) != 0 || r.ContentLength != 0 || r.Header.Get("Content-Length") != "" {
			t.Error("a question has a body:", r.TransferEncoding, r.ContentLength)
		}
		if arrived.Add(1) == 2 {
			panic(http.ErrAbortHandler) // It got the request and closes the connection.
		}
	})
	if _, err := w.send("task.read", id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.send("task.read", id); !errors.Is(err, ErrNothing) || !strings.Contains(err.Error(), "connection to the tool failed") {
		t.Error("the second:", err)
	}
	if n := arrived.Load(); n != 2 || len(w.dialed) != 1 {
		t.Errorf("%d arrived over %d connections, want 2 over 1", n, len(w.dialed))
	}
	if _, err := w.send("task.read", id); err != nil {
		t.Error("the next one:", err)
	}
}
