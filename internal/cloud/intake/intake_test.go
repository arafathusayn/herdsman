package intake_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/otlplogs"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/intake"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	peoplememory "github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/server"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
	local "github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
)

var week = usage.Period{From: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)}

type rights struct{}

func (rights) Known(action string) bool   { return action == string(access.UsageSend) }
func (rights) Changes(action string) bool { return action == string(access.UsageSend) }

// cloud is a whole server with one route, sign-ins and usage in memory.
type cloud struct {
	*peopletest.World
	usage *memory.Store
	url   string

	mu    sync.Mutex
	log   bytes.Buffer
	fail  func() error // called in each write, before it is kept
	names int
}

func (c *cloud) Write(b []byte) (int, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.log.Write(b) }
func (c *cloud) lines() string               { c.mu.Lock(); defer c.mu.Unlock(); return c.log.String() }
func (c *cloud) trouble(fail func() error)   { c.mu.Lock(); defer c.mu.Unlock(); c.fail = fail }

// asking is the store of one request. It asks for the person in the state that the write
// is made in.
type asking struct {
	*memory.Store
	c   *cloud
	who people.Subject
}

func (s asking) WriteReports(ctx context.Context, do func(usage.ReportTx) error) error {
	s.c.mu.Lock()
	fail := s.c.fail
	s.c.mu.Unlock()
	if fail != nil {
		if err := fail(); err != nil {
			return err
		}
	}
	return s.c.Fixture.Store.Read(ctx, func(ctx context.Context, v people.View) error {
		if err := s.c.Service.Confirm(v, s.who); err != nil {
			return err
		}
		return s.Store.WriteReports(ctx, do)
	})
}

func newCloud(t *testing.T) *cloud {
	t.Helper()
	return newCloudOn(t, func(c *cloud, who people.Subject) usage.ReportStore { return asking{c.usage, c, who} })
}

func newCloudOn(t *testing.T, store func(*cloud, people.Subject) usage.ReportStore) *cloud {
	t.Helper()
	c := &cloud{World: peopletest.NewWorld(t, peopletest.OnMemory(peoplememory.New())), usage: &memory.Store{}}
	log := slog.New(slog.NewJSONHandler(c, nil))
	health := server.NewHealth(func(context.Context) error { return nil }, log)
	route := intake.Route(func(who people.Subject) usage.ReportStore { return store(c, who) }, log)
	g, err := guard.New(guard.Options{SignIns: c.Service, Rights: rights{}, Log: log}, append(health.Routes(), route)...)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := server.Listen("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	c.url = "http://" + ln.Addr().String()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- server.Run(ctx, ln, g, health, log) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("the server ends with %v", err)
		}
	})
	return c
}

// token is a new one of the provider, as rc.1 sends it.
func (c *cloud) token(subject string) string {
	c.mu.Lock()
	c.names++
	n := c.names
	c.mu.Unlock()
	now := c.Clock.Now()
	return c.Google.Token(people.Proof{
		Identity: people.Identity{Issuer: peopletest.Issuer, Subject: subject}, Email: subject + "@example.org", Client: peopletest.Client,
		Nonce: fmt.Sprint(n), Issued: now, Expires: now.Add(time.Hour),
	})
}

func (c *cloud) person(t *testing.T, subject string) people.Subject {
	t.Helper()
	who, err := c.Service.AuthenticateUsage(t.Context(), c.token(subject))
	if err != nil {
		t.Fatal(err)
	}
	return who
}

type answer struct {
	status      int
	body, retry string
}

func (c *cloud) post(t *testing.T, token string, body []byte) answer {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "POST", c.url+"/v1/logs", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{resp.StatusCode, strings.TrimSpace(string(out)), resp.Header.Get("Retry-After")}
}

func (c *cloud) ask(t *testing.T) usagetest.Everybody {
	t.Helper()
	got, err := usagetest.AskPeople(t.Context(), usage.NewReports(c.usage), usage.Question{May: usage.Filter{All: true}, In: week})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func recorded(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adapter", "otlplogs", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

const kept = `{"partialSuccess":{}}`

// What rc.1 sent is kept for the person of the credential, also when the body names
// somebody else, and nothing of the body gets into the log.
func TestTheRecordingIsKeptForThePersonOfTheCredential(t *testing.T) {
	c := newCloud(t)
	token, found := c.token("ann"), false
	for range 2 {
		for _, name := range []string{"active", "limits", "tokens"} {
			body := recorded(t, name)
			lying := bytes.ReplaceAll(body, []byte(`"attributes":[`), []byte(`"attributes":[{"key":"person","value":{"stringValue":"eve"}},{"key":"verified.email","value":{"stringValue":"eve@example.org"}},`))
			found = found || !bytes.Equal(body, lying)
			for _, b := range [][]byte{body, lying} {
				if got := c.post(t, token, b); got != (answer{200, kept, ""}) {
					t.Errorf("%s: %+v", name, got)
				}
			}
		}
	}
	if !found {
		t.Fatal("the recording has no attributes to add a lie to")
	}
	got, ann := c.ask(t), c.person(t, "ann").Person()
	if len(got.People) != 1 || got.People[0].Person != ann || got.People[0].Days != 1 || len(got.People[0].Limits) != 4 || got.People[0].SetAside != 0 ||
		len(got.Tokens) != 1 || got.Tokens[0].Counts[usage.Total] != 11595 {
		t.Errorf("for %s: %+v", ann, got)
	}
	if got := c.post(t, c.token("bob"), recorded(t, "tokens")); got.status != 200 {
		t.Errorf("%+v", got)
	}
	if got := c.ask(t); len(got.People) != 2 || got.Tokens[0].Counts[usage.Total] != 2*11595 {
		t.Errorf("the same report of another person: %+v", got)
	}
	c.clean(t, token)
}

// clean looks for anything of a request in the log.
func (c *cloud) clean(t *testing.T, more ...string) {
	t.Helper()
	log := c.lines()
	if !strings.Contains(log, `"route":"POST /v1/logs"`) {
		t.Fatalf("the log has no request:\n%s", log)
	}
	for _, name := range []string{"active", "limits", "tokens"} {
		for _, found := range regexp.MustCompile(`"(?:stringValue|timeUnixNano|intValue)":"([^"]{5,})"`).FindAllSubmatch(recorded(t, name), -1) {
			if text := string(found[1]); text != "herdsman" {
				more = append(more, text)
			}
		}
	}
	for _, not := range []string{"@example.org", "private"} {
		if strings.Contains(log, not) {
			t.Errorf("the log has %q:\n%s", not, log)
		}
	}
	for _, not := range append(more, "eve") { // A short one can be a part of an id.
		if strings.Contains(log, `"`+not) || len(not) > 12 && strings.Contains(log, not) {
			t.Errorf("the log has %q:\n%s", not, log)
		}
	}
}

func logs(records string) []byte {
	return []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[` + records + `]}]}]}`)
}

func TestEachRowOfTheTable(t *testing.T) {
	c := newCloud(t)
	good, ann := recorded(t, "tokens"), c.token("ann")
	later := answer{503, "", "30"}
	padded := func(size int) []byte { return append(slices.Clone(good), bytes.Repeat([]byte(" "), size-len(good))...) }
	fail := func(err error) func() { return func() { c.trouble(func() error { return err }) } }
	for _, x := range []struct {
		name   string
		before func()
		token  string
		body   []byte
		want   answer
	}{
		{"kept", nil, ann, good, answer{200, kept, ""}},
		{"kept before", nil, ann, good, answer{200, kept, ""}},
		{"nothing in it", nil, ann, []byte(`{"resourceLogs":[]}`), answer{200, kept, ""}},
		{"one can never be right", nil, ann, logs(`{"eventName":"private"}`), answer{200, `{"partialSuccess":{"rejectedLogRecords":"1","errorMessage":"some reports cannot be read"}}`, ""}},
		{"the store is full or locked", fail(errors.New("database is locked: private")), ann, good, later},
		{"the person has no room", fail(usage.ErrNoRoom), ann, good, later},
		{"a panic", func() { c.trouble(func() error { panic("private") }) }, ann, good, later},
		{"a stop", fail(context.Canceled), ann, good, later},
		{"the sign-ins cannot be read", func() { c.Google.Down(true) }, ann, good, answer{503, "not available now, try again later", "30"}},
		{"no token", nil, "", good, answer{401, "sign in again", ""}},
		{"a token that is none", nil, "x", good, answer{401, "sign in again", ""}},
		{"no right to send", fail(access.ErrDenied), ann, good, answer{403, "no access any more", ""}},
		{"no logs request", nil, ann, []byte(`private`), answer{400, "", ""}},
		{"exactly 8 MiB", nil, ann, padded(8 << 20), answer{200, kept, ""}},
		{"a byte more", nil, ann, padded(8<<20 + 1), answer{413, "", ""}},
		{"1,000 records", nil, ann, logs(`{}` + strings.Repeat(`,{}`, 999)), answer{200, `{"partialSuccess":{"rejectedLogRecords":"1000","errorMessage":"some reports cannot be read"}}`, ""}},
		{"1,001 records", nil, ann, logs(`{}` + strings.Repeat(`,{}`, 1000)), answer{413, "", ""}},
	} {
		if x.before != nil {
			x.before()
		}
		if got := c.post(t, x.token, x.body); got != x.want {
			t.Errorf("%s: %+v, want %+v", x.name, got, x.want)
		}
		c.trouble(nil)
		c.Google.Down(false)
	}
	if got := c.breaksOff(t, ann, good); got != 503 {
		t.Errorf("a body that breaks off: %d", got)
	}
	// The room of a person is the one trouble that names them, by the id of the Cloud.
	if log, id := c.lines(), c.person(t, "ann").Person(); strings.Count(log, id) != 1 || !strings.Contains(log, `"person":"`+id+`"`) {
		t.Errorf("the log does not say once whose room is full:\n%s", log)
	}
	c.clean(t, ann)
}

// breaksOff promises the whole body, sends a part and ends its side of the connection.
func (c *cloud) breaksOff(t *testing.T, token string, body []byte) int {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(c.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /v1/logs HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s", token, len(body), body[:len(body)/2])
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// Somebody can be removed after the guard has let them in.
func TestAnEndWhileTheRequestRuns(t *testing.T) {
	for name, x := range map[string]struct {
		end  func(c *cloud, person string) error
		want int
	}{
		"removed": {func(c *cloud, p string) error { return c.Remove(context.Background(), p) }, 403},
		"ended":   {func(c *cloud, p string) error { return c.EndAccess(context.Background(), p) }, 401},
	} {
		c := newCloud(t)
		person := c.person(t, "ann").Person()
		c.trouble(func() error { return x.end(c, person) })
		if got := c.post(t, c.token("ann"), recorded(t, "tokens")); got.status != x.want {
			t.Errorf("%s: %+v", name, got)
		}
		if got := c.ask(t); len(got.People) != 0 {
			t.Errorf("%s, and something is kept: %+v", name, got)
		}
	}
}

// queue is a send.Queue in memory.
type queue struct {
	mu               sync.Mutex
	waiting, refused []string
	events           map[string]local.Event
}

var ann = local.Person{Issuer: peopletest.Issuer, Subject: "ann"}

func (q *queue) Next(limit int) (send.Batch, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	batch := send.Batch{Person: ann}
	for _, id := range q.waiting[:min(limit, len(q.waiting))] {
		batch.Items = append(batch.Items, send.Item{Event: q.events[id]})
	}
	return batch, nil
}

func (q *queue) Mark(items []send.Item, refused bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range items {
		q.waiting = slices.DeleteFunc(q.waiting, func(id string) bool { return id == item.Event.ID })
		if refused {
			q.refused = append(q.refused, item.Event.ID)
		}
	}
	return nil
}

func (q *queue) Waiting() (int, error) { q.mu.Lock(); defer q.mu.Unlock(); return len(q.waiting), nil }

func (q *queue) look() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return fmt.Sprintf("waiting %v, refused %v", q.waiting, q.refused)
}

// rests has each time that the sender goes to rest. A test ends the rest.
type rests chan rest

type rest struct {
	long time.Duration
	end  chan time.Time
}

func (rests) Now() time.Time { return time.Now() }

func (r rests) After(d time.Duration) <-chan time.Time {
	one := rest{d, make(chan time.Time, 1)}
	r <- one
	return one.end
}

func (r rests) next(t *testing.T) rest {
	t.Helper()
	select {
	case one := <-r:
		return one
	case <-time.After(30 * time.Second):
		t.Fatal("the sender does not come to rest")
		return rest{}
	}
}

// signIn gives a new token when one was refused, as the daemon does.
type signIn struct {
	c     *cloud
	valid func() bool
}

func (s signIn) Token(context.Context, string) (send.Token, error) {
	if !s.valid() {
		return send.Token{Value: "old", Person: ann}, nil
	}
	return send.Token{Value: s.c.token("ann"), Person: ann}, nil
}

// Google's clock can be a minute apart from ours, so a token of the first minute could be
// from before the installation, or from before its restore.
func TestTheFirstMinuteOfAnInstallation(t *testing.T) {
	c := newCloud(t)
	c.Fixture.Restore(c.Clock.Now().Truncate(time.Second))
	c.Clock.Add(people.Tolerance - c.Clock.Now().Sub(c.Clock.Now().Truncate(time.Second)))
	first := c.token("ann")
	c.Clock.Add(time.Second) // Google's times are whole seconds.
	second := c.token("ann")
	if got := c.post(t, first, recorded(t, "tokens")); got.status != http.StatusUnauthorized {
		t.Errorf("a token of the last moment of the minute: %+v", got)
	}
	if got := c.post(t, second, recorded(t, "tokens")); got.status != http.StatusOK {
		t.Errorf("one from after the minute: %+v", got)
	}
}

// The sender of this repository against the route: nothing that is good is lost in any
// trouble, and when the trouble has passed each report is there once.
func TestTheSenderLosesNothingInAnyRow(t *testing.T) {
	const (
		all   = "waiting [a b c d], refused []"
		none  = "waiting [], refused []"
		onlyB = "waiting [], refused [b]"
	)
	for _, x := range []struct {
		name  string
		bad   string // what is wrong with report b: its total or its size
		begin func(c *cloud, front *front)
		after string // the queue in the trouble
		rest  time.Duration
		final string
		stays bool // the trouble does not pass
	}{
		{name: "all is well", after: none, rest: time.Minute, final: none},
		{name: "one can never be right", bad: "total", after: onlyB, rest: time.Minute, final: onlyB},
		{name: "one is over 8 MiB", bad: "size", after: onlyB, rest: time.Minute, final: onlyB},
		{name: "the store is locked", begin: func(c *cloud, _ *front) { c.trouble(func() error { return errors.New("locked") }) }, after: all, rest: 30 * time.Second, final: none},
		{name: "the person has no room", begin: func(c *cloud, _ *front) { c.trouble(func() error { return usage.ErrNoRoom }) }, after: all, rest: 30 * time.Second, final: none},
		{name: "a panic", begin: func(c *cloud, _ *front) { c.trouble(func() error { panic("private") }) }, after: all, rest: 30 * time.Second, final: none},
		{name: "a stop", begin: func(c *cloud, _ *front) { c.trouble(func() error { return context.Canceled }) }, after: all, rest: 30 * time.Second, final: none},
		{name: "the provider's keys cannot be read", begin: func(c *cloud, _ *front) { c.Google.Down(true) }, after: all, rest: 30 * time.Second, final: none},
		{name: "a connection that is cut", begin: func(_ *cloud, f *front) { f.set("cut") }, after: all, rest: time.Second, final: none},
		{name: "a proxy without a Cloud behind it", begin: func(_ *cloud, f *front) { f.set("502") }, after: all, rest: time.Second, final: none},
		{name: "a body that breaks off", begin: func(_ *cloud, f *front) { f.set("half") }, after: all, rest: time.Second, final: none},
		{name: "no valid token", begin: func(_ *cloud, f *front) { f.set("token") }, after: all, rest: time.Hour, final: none},
		{name: "the first minute of an installation", begin: func(c *cloud, _ *front) { c.Fixture.Restore(c.Clock.Now()) }, after: all, rest: time.Hour, final: none},
		{name: "a person who was removed", begin: func(c *cloud, _ *front) { c.removeAnn() }, after: all, rest: time.Hour, final: all, stays: true},
	} {
		t.Run(x.name, func(t *testing.T) {
			c := newCloud(t)
			f := newFront(t, c)
			if x.begin != nil {
				x.begin(c, f)
			}
			q := &queue{events: map[string]local.Event{}}
			for i, id := range []string{"a", "b", "c", "d"} {
				attributes := map[string]any{"service": "claude", "account.kind": "personal", "tokens.total": int64(10 + i), "tokens.complete": true}
				if id == "b" && x.bad == "total" {
					attributes["tokens.total"] = int64(-1)
				} else if id == "b" && x.bad == "size" {
					attributes["plan"] = strings.Repeat("x", otlplogs.MaxBody)
				}
				q.waiting = append(q.waiting, id)
				q.events[id] = local.Event{ID: id, Name: local.EventTokens, Time: week.From, Attributes: attributes}
			}
			clock := make(rests)
			senders := send.New(context.Background(), clock, func(string, ...any) {})
			defer senders.Close()
			senders.Keep(map[send.Name]local.Person{{Org: "org", Endpoint: f.url}: ann}, func(send.Name) (send.Ports, error) {
				exporter, err := otlphttp.New(f.url, time.Now)
				return send.Ports{Queue: q, Tokens: signIn{c, func() bool { return f.get() != "token" }}, Exporter: exporter}, err
			})
			first := clock.next(t)
			if got := q.look(); got != x.after || first.long < x.rest {
				t.Errorf("then %s for %v, want %s for %v", got, first.long, x.after, x.rest)
			}
			if !x.stays {
				c.trouble(nil)
				c.Google.Down(false)
				c.Clock.Add(people.Tolerance + time.Second)
				f.set("")
			}
			first.end <- time.Now()
			if clock.next(t); q.look() != x.final {
				t.Errorf("at the end %s, want %s", q.look(), x.final)
			}
			sum := int64(0)
			for _, u := range c.ask(t).Tokens {
				sum += u.Counts[usage.Total]
			}
			if want := map[string]int64{none: 46, onlyB: 35}[x.final]; sum != want {
				t.Errorf("the sum is %d, want %d", sum, want)
			}
			for _, status := range f.seen() {
				if !slices.Contains([]int{200, 400, 401, 403, 413, 503}, status) {
					t.Errorf("the Cloud answers %d", status)
				}
			}
			c.clean(t)
		})
	}
}

func (c *cloud) removeAnn() {
	who, err := c.Service.AuthenticateUsage(context.Background(), c.token("ann"))
	if err = errors.Join(err, c.Remove(context.Background(), who.Person())); err != nil {
		c.T.Fatal(err)
	}
}

// front stands where a host has its proxy.
type front struct {
	url      string
	mu       sync.Mutex
	mode     string
	statuses []int
}

func (f *front) set(mode string) { f.mu.Lock(); defer f.mu.Unlock(); f.mode = mode }
func (f *front) get() string     { f.mu.Lock(); defer f.mu.Unlock(); return f.mode }
func (f *front) seen() []int     { f.mu.Lock(); defer f.mu.Unlock(); return slices.Clone(f.statuses) }

func newFront(t *testing.T, c *cloud) *front {
	t.Helper()
	to, err := url.Parse(c.url)
	if err != nil {
		t.Fatal(err)
	}
	f := &front{}
	proxy := &httputil.ReverseProxy{
		Rewrite:  func(r *httputil.ProxyRequest) { r.SetURL(to) },
		ErrorLog: slog.NewLogLogger(slog.DiscardHandler, 0),
		ModifyResponse: func(r *http.Response) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.statuses = append(f.statuses, r.StatusCode)
			return nil
		},
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch f.get() {
		case "cut":
			panic(http.ErrAbortHandler)
		case "502":
			w.WriteHeader(http.StatusBadGateway)
			return
		case "half": // The proxy ends in the middle of the request.
			body, _ := io.ReadAll(r.Body)
			c.breaksOff(t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), body)
			panic(http.ErrAbortHandler)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	f.url = s.URL
	return f
}

// rc.1 sends what the AI tool calls a limit as it is, and drops for good what is refused
// by itself.
func TestANameWithAnotherSpaceIsKeptWordForWord(t *testing.T) {
	c := newCloud(t)
	const name = "Extra\u00a0capacity\u3000"
	exporter, err := otlphttp.New(c.url, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := exporter.Export(t.Context(), c.token("ann"), []local.Event{{ID: "x", Name: local.EventLimit, Time: week.From, Attributes: map[string]any{
		"service": "claude", "account.kind": "company", "plan": "Pro\u00a0Max", "limit.name": name, "limit.state": "reported", "limit.used_percent": 5.0,
	}}})
	if err != nil || got != (send.Answer{Status: 200}) {
		t.Errorf("%+v, %v", got, err)
	}
	if people := c.ask(t).People; len(people) != 1 || len(people[0].Limits) != 1 || people[0].Limits[0].Name != name {
		t.Errorf("%+v", people)
	}
}

// The longest names that an AI tool gave go through the server too, not only through the
// reader: its limit is not that of the other routes.
func TestALargeRequestOfTheSenderFits(t *testing.T) {
	c := newCloud(t)
	var events []local.Event
	for i := range 100 {
		id := fmt.Sprintf("%064d", i)
		events = append(events, local.Event{ID: id, Name: local.EventLimit, Time: week.From, Attributes: map[string]any{
			"service": "claude", "account.kind": "personal", "limit.name": strings.Repeat("<", 13000), "limit.state": "reported",
		}})
	}
	exporter, err := otlphttp.New(c.url, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := exporter.Export(t.Context(), c.token("ann"), events); err != nil || got.Status != 200 {
		t.Errorf("%+v, %v", got, err)
	}
	if status, err := exporter.Probe(t.Context()); status != 401 || err != nil {
		t.Errorf("the doctor's question: %d, %v", status, err)
	}
	rooms, err := usage.NewReports(c.usage).Rooms(t.Context(), usage.Filter{All: true})
	if err != nil || len(rooms) != 1 || rooms[0].Used < 100*13000 {
		out, _ := json.Marshal(rooms)
		t.Errorf("%s, %v", out, err)
	}
}
