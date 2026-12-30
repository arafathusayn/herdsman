package send_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
	"github.com/arafathusayn/herdsman/internal/usage/send/storequeue"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

const patience = 20 * time.Second

// clock moves only when a test says so.
type clock struct {
	mu    sync.Mutex
	at    time.Time
	waits chan wait
}

type wait struct {
	long time.Duration
	over chan time.Time
}

func newClock() *clock {
	return &clock{at: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC), waits: make(chan wait, 100)}
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }

func (c *clock) After(d time.Duration) <-chan time.Time {
	w := wait{long: d, over: make(chan time.Time, 1)}
	c.waits <- w
	return w.over
}

// next returns the next wait that a sender begins. What it did before is done.
func (c *clock) next(t *testing.T) wait {
	t.Helper()
	select {
	case w := <-c.waits:
		return w
	case <-time.After(patience):
		t.Fatal("no sender waits")
		return wait{}
	}
}

// pass lets a wait end.
func (c *clock) pass(w wait) {
	c.mu.Lock()
	c.at = c.at.Add(w.long)
	at := c.at
	c.mu.Unlock()
	w.over <- at
}

// conn is one connection for all goroutines, as the daemon has it.
type conn struct {
	mu sync.Mutex
	store.Conn
}

func (c *conn) Query(q string, args []any, fn func(store.Row) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn.Query(q, args, fn)
}

func (c *conn) Exec(q string, args ...any) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn.Exec(q, args...)
}

func (c *conn) Tx(fn func(store.Conn) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn.Tx(fn)
}

// signIn is the sign-in of one organisation. Its tokens are "<subject>-<number>".
type signIn struct {
	mu      sync.Mutex
	subject string
	number  int
	ended   bool
	during  func()   // what happens while a token is fetched
	asked   []string // the refused tokens that came with the calls
}

func (s *signIn) Token(_ context.Context, refused string) (send.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, refused)
	if s.during != nil {
		s.during()
	}
	if s.ended {
		return send.Token{}, fmt.Errorf("the provider: %w", send.ErrNoSignIn)
	}
	if refused == s.value() {
		s.number++
	}
	return send.Token{Value: s.value(), Person: person(s.subject)}, nil
}

func (s *signIn) value() string { return fmt.Sprintf("%s-%d", s.subject, s.number) }

func (s *signIn) set(change func(*signIn)) { s.mu.Lock(); defer s.mu.Unlock(); change(s) }

func (s *signIn) refused() []string { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.asked) }

func person(subject string) usage.Person {
	return usage.Person{Issuer: "https://id.example.org", Subject: subject}
}

// collector is an address. answer decides what a request gets.
type collector struct {
	*httptest.Server
	mu       sync.Mutex
	requests []got
}

type got struct {
	token string
	ids   []string
}

func startCollector(t *testing.T, answer func(w http.ResponseWriter, r got)) *collector {
	t.Helper()
	c := &collector{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			ResourceLogs []struct {
				ScopeLogs []struct {
					LogRecords []struct {
						Attributes []struct {
							Key   string
							Value struct{ StringValue string }
						}
					}
				}
			}
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("a request that is no JSON: %v", err)
		}
		request := got{token: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")}
		for _, record := range body.ResourceLogs[0].ScopeLogs[0].LogRecords {
			for _, a := range record.Attributes {
				if a.Key == "event.id" {
					request.ids = append(request.ids, a.Value.StringValue)
				}
			}
		}
		c.mu.Lock()
		c.requests = append(c.requests, request)
		c.mu.Unlock()
		answer(w, request)
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *collector) seen() []got { c.mu.Lock(); defer c.mu.Unlock(); return slices.Clone(c.requests) }

func accept(http.ResponseWriter, got) {}

func status(code int) func(http.ResponseWriter, got) {
	return func(w http.ResponseWriter, _ got) { w.WriteHeader(code) }
}

func leaveOut(w http.ResponseWriter, n int) {
	_, _ = fmt.Fprintf(w, `{"partialSuccess":{"rejectedLogRecords":"%d","errorMessage":"no"}}`, n)
}

// world is one installation: a database, a clock and a sign-in per organisation.
type world struct {
	t       *testing.T
	db      store.Conn
	clock   *clock
	signIns map[string]*signIn
	log     chan string
	senders *send.Senders
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "a.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, db: &conn{Conn: db}, clock: newClock(), signIns: map[string]*signIn{}, log: make(chan string, 100)}
	w.start()
	t.Cleanup(func() { w.senders.Close(); _ = db.Close() })
	return w
}

// start begins the senders of a daemon that has just started.
func (w *world) start() {
	w.senders = send.New(context.Background(), w.clock, func(format string, args ...any) { w.log <- fmt.Sprintf(format, args...) })
}

func (w *world) signIn(org, subject string) {
	w.t.Helper()
	p := person(subject)
	if err := store.SignInUsage(w.db, org, store.UsagePerson{Issuer: p.Issuer, Subject: p.Subject, SignedIn: w.clock.Now()}); err != nil {
		w.t.Fatal(err)
	}
	w.signIns[org] = &signIn{subject: subject}
}

func (w *world) put(name send.Name, ids ...string) {
	w.t.Helper()
	var events []usage.Event
	for _, id := range ids {
		events = append(events, usage.Event{ID: id, Name: usage.EventActive, Time: w.clock.Now(), Attributes: map[string]any{"event.id": id}})
	}
	if err := usagetest.Queue(outbox.New(w.db, name.Org), usage.Rules{Endpoints: []string{name.Endpoint}}, "claude", events...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) open(name send.Name) (send.Ports, error) {
	exporter, err := otlphttp.New(name.Endpoint, w.clock.Now)
	if err != nil {
		return send.Ports{}, err
	}
	return send.Ports{Queue: storequeue.New(w.db, name), Tokens: w.signIns[name.Org], Exporter: exporter}, nil
}

func (w *world) keep(names ...send.Name) {
	from := map[send.Name]usage.Person{}
	for _, name := range names {
		from[name] = person(w.signIns[name.Org].subject)
	}
	w.senders.Keep(from, w.open)
}

func (w *world) state(name send.Name) send.State {
	w.t.Helper()
	states, err := w.senders.States()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, s := range states {
		if s.Name == name {
			return s
		}
	}
	w.t.Fatalf("no state of %v", name)
	return send.State{}
}

// problem waits until a sender reports one.
func (w *world) problem() string {
	w.t.Helper()
	select {
	case line := <-w.log:
		return line
	case <-time.After(patience):
		w.t.Fatal("no problem is reported")
		return ""
	}
}

// rows is a queue as "id:state".
func (w *world) rows(name send.Name) []string {
	w.t.Helper()
	var out []string
	if err := w.db.Query("SELECT event_id, state FROM usage_outbox WHERE org = ? AND endpoint = ? ORDER BY seq", []any{name.Org, name.Endpoint}, func(r store.Row) error {
		out = append(out, r.Text(0)+":"+r.Text(1))
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) wantRows(name send.Name, want ...string) {
	w.t.Helper()
	if got := w.rows(name); !slices.Equal(got, want) {
		w.t.Errorf("queue %v, want %v", got, want)
	}
}

func wantRequests(t *testing.T, c *collector, want ...string) {
	t.Helper()
	var requests []string
	for _, r := range c.seen() {
		requests = append(requests, r.token+" "+strings.Join(r.ids, ","))
	}
	if !slices.Equal(requests, want) {
		t.Errorf("requests %q, want %q", requests, want)
	}
}

func between(t *testing.T, w wait, low, high time.Duration) {
	t.Helper()
	if w.long < low || w.long > high {
		t.Errorf("a wait of %v, want %v to %v", w.long, low, high)
	}
}

func TestWhatWaitsIsSentAndMarked(t *testing.T) {
	w, c := newWorld(t), startCollector(t, accept)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a", "b")
	w.keep(at)
	first := w.clock.next(t)
	between(t, first, time.Minute, time.Minute)
	wantRequests(t, c, "ada-0 a,b")
	w.wantRows(at, "a:sent", "b:sent")
	if s := w.state(at); !s.LastSuccess.Equal(w.clock.Now()) || s.Problem != "" || s.Waiting != 0 {
		t.Errorf("state %+v", s)
	}

	w.put(at, "c")
	if s := w.state(at); s.Waiting != 1 {
		t.Errorf("state %+v", s)
	}
	w.clock.pass(first)
	w.clock.next(t)
	wantRequests(t, c, "ada-0 a,b", "ada-0 c")
}

func TestAKillBeforeTheMarkSendsTheSameEventAgain(t *testing.T) {
	w := newWorld(t)
	answered, kill := make(chan struct{}, 1), make(chan struct{})
	c := startCollector(t, func(http.ResponseWriter, got) {
		select {
		case <-kill:
		default:
			answered <- struct{}{}
			<-kill
		}
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	<-answered // The address has the event, and nobody notes it.
	w.senders.Close()
	close(kill)
	w.wantRows(at, "a:queued")

	w.start()
	w.keep(at)
	w.clock.next(t)
	wantRequests(t, c, "ada-0 a", "ada-0 a")
	w.wantRows(at, "a:sent")
}

func TestANetworkFailureKeepsTheQueueAndTheWaitsGrow(t *testing.T) {
	w := newWorld(t)
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		hijacked, _, err := rw.(http.Hijacker).Hijack()
		if err == nil {
			_ = hijacked.Close()
		}
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	for _, longest := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 320 * time.Second, 640 * time.Second, 15 * time.Minute, 15 * time.Minute} {
		next := w.clock.next(t)
		between(t, next, longest/2, longest)
		w.wantRows(at, "a:queued")
		w.clock.pass(next)
	}
	w.clock.next(t)
	if s := w.state(at); s.Problem != "the connection to the address failed" || s.Stopped || s.Waiting != 1 || !s.LastSuccess.IsZero() {
		t.Errorf("state %+v", s)
	}
	if line := w.problem(); strings.Contains(line, strings.TrimPrefix(c.URL, "http://")) || strings.Contains(line, "ada-0") {
		t.Errorf("the log says too much: %s", line)
	}
}

func TestAnExpiredTokenIsReplacedOnce(t *testing.T) {
	w := newWorld(t)
	c := startCollector(t, func(rw http.ResponseWriter, r got) {
		if r.token == "ada-0" {
			rw.WriteHeader(http.StatusUnauthorized)
		}
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	between(t, w.clock.next(t), time.Minute, time.Minute)
	wantRequests(t, c, "ada-0 a", "ada-1 a")
	w.wantRows(at, "a:sent")
}

func TestATokenThatIsNeverAcceptedStopsTheSender(t *testing.T) {
	for code, want := range map[int][]string{
		http.StatusUnauthorized: {"ada-0 a", "ada-1 a"},
		http.StatusForbidden:    {"ada-0 a"},
	} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			w := newWorld(t)
			c := startCollector(t, status(code))
			at := send.Name{Org: "acme", Endpoint: c.URL}
			w.signIn("acme", "ada")
			w.put(at, "a")
			w.keep(at)
			w.problem()
			wantRequests(t, c, want...)
			w.wantRows(at, "a:queued")
			if s := w.state(at); !s.Stopped || !strings.Contains(s.Problem, fmt.Sprint(code)) || s.Waiting != 1 {
				t.Errorf("state %+v", s)
			}
		})
	}
}

func TestARevokedSignInSendsNothingUntilTheNextOne(t *testing.T) {
	w, c := newWorld(t), startCollector(t, accept)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.signIns["acme"].set(func(s *signIn) { s.ended = true })
	w.put(at, "a")
	w.keep(at)
	w.problem()
	wantRequests(t, c)
	w.wantRows(at, "a:queued")
	if s := w.state(at); !s.Stopped || s.Problem != send.ErrNoSignIn.Error() {
		t.Errorf("state %+v", s)
	}

	hourly(t, w.clock.next(t))
	w.signIns["acme"].set(func(s *signIn) { s.ended = false })
	w.senders.Resume("other")
	w.senders.Resume("acme")
	w.clock.next(t)
	wantRequests(t, c, "ada-0 a")
	if s := w.state(at); s.Stopped || s.Problem != "" {
		t.Errorf("state %+v", s)
	}
}

func TestARedirectIsNotFollowedAndRefusesNothing(t *testing.T) {
	w, elsewhere := newWorld(t), startCollector(t, accept)
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		rw.Header().Set("Location", elsewhere.URL+"/v1/logs")
		rw.WriteHeader(http.StatusTemporaryRedirect)
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	w.problem()
	wantRequests(t, elsewhere)
	wantRequests(t, c, "ada-0 a")
	w.wantRows(at, "a:queued")
}

func hourly(t *testing.T, next wait) wait {
	t.Helper()
	between(t, next, time.Hour, time.Hour+6*time.Minute)
	return next
}

// A wrong address is no reason to give the events up.
func TestAWrongAddressKeepsTheQueue(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			w := newWorld(t)
			c := startCollector(t, status(code))
			at := send.Name{Org: "acme", Endpoint: c.URL}
			w.signIn("acme", "ada")
			w.put(at, "a", "b")
			w.keep(at)
			hourly(t, w.clock.next(t))
			wantRequests(t, c, "ada-0 a,b")
			w.wantRows(at, "a:queued", "b:queued")
			if s := w.state(at); !s.Stopped || !strings.Contains(s.Problem, fmt.Sprint(code)) || s.Refused != 0 {
				t.Errorf("state %+v", s)
			}
		})
	}
}

// Each hour one request goes out, whatever comes back, until one works.
func TestAStoppedSenderTriesOnceAnHour(t *testing.T) {
	w := newWorld(t)
	codes := make(chan int, 10)
	c := startCollector(t, func(rw http.ResponseWriter, _ got) { rw.WriteHeader(<-codes) })
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	codes <- http.StatusNotFound
	w.keep(at)
	for i, code := range []int{http.StatusForbidden, http.StatusUnauthorized, http.StatusServiceUnavailable} {
		next := hourly(t, w.clock.next(t))
		codes <- code
		w.clock.pass(next)
		next = hourly(t, w.clock.next(t))
		if s := w.state(at); !s.Stopped || !strings.Contains(s.Problem, fmt.Sprint(code)) || s.Waiting != 1 {
			t.Errorf("state %+v", s)
		}
		if got := len(c.seen()); got != i+2 {
			t.Fatalf("%d requests after %d hours", got, i+1)
		}
		w.clock.waits <- next // for the next round
	}
	next := w.clock.next(t)
	codes <- http.StatusOK
	w.clock.pass(next)
	between(t, w.clock.next(t), time.Minute, time.Minute)
	w.wantRows(at, "a:sent")
	if s := w.state(at); s.Stopped || s.Problem != "" {
		t.Errorf("state %+v", s)
	}
}

func TestWithoutASignInOnlyTheTokenIsAskedForEachHour(t *testing.T) {
	w, c := newWorld(t), startCollector(t, accept)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.signIns["acme"].set(func(s *signIn) { s.ended = true })
	w.put(at, "a")
	w.keep(at)
	w.clock.pass(hourly(t, w.clock.next(t)))
	next := hourly(t, w.clock.next(t))
	wantRequests(t, c)
	if asked := w.signIns["acme"].refused(); len(asked) != 2 {
		t.Errorf("the token was asked for %d times, want 2", len(asked))
	}
	w.signIns["acme"].set(func(s *signIn) { s.ended = false })
	w.clock.pass(next)
	between(t, w.clock.next(t), time.Minute, time.Minute)
	w.wantRows(at, "a:sent")
}

func TestRetryAfterIsRespected(t *testing.T) {
	w := newWorld(t)
	answers := make(chan string, 4)
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		if after := <-answers; after != "" {
			rw.Header().Set("Retry-After", after)
			rw.WriteHeader(http.StatusTooManyRequests)
		}
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	answers <- "120"
	answers <- w.clock.Now().Add(2*time.Minute + time.Hour).Format(http.TimeFormat)
	answers <- "99999999999999999999"
	answers <- ""
	w.keep(at)
	for _, want := range []time.Duration{2 * time.Minute, time.Hour, 24 * time.Hour} {
		next := w.clock.next(t)
		between(t, next, want, want)
		w.wantRows(at, "a:queued")
		w.clock.pass(next)
	}
	w.clock.next(t)
	w.wantRows(at, "a:sent")
}

func TestOnlySomeAnswersAreTriedAgain(t *testing.T) {
	for code, want := range map[int]string{408: "queued", 429: "queued", 502: "queued", 503: "queued", 504: "queued", 400: "refused", 413: "refused", 500: "refused", 501: "refused"} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			w := newWorld(t)
			c := startCollector(t, status(code))
			at := send.Name{Org: "acme", Endpoint: c.URL}
			w.signIn("acme", "ada")
			w.put(at, "a")
			w.keep(at)
			w.clock.next(t)
			w.wantRows(at, "a:"+want)
			if s := w.state(at); (s.Refused == 1) != (want == "refused") || (s.Problem == "") != (want == "refused") {
				t.Errorf("state %+v", s)
			}
		})
	}
}

// Two of nine events are bad, whatever the way in which the address says so.
func TestOnlyTheBadEventsOfARequestAreRefused(t *testing.T) {
	bad := []string{"3", "8"}
	for name, answer := range map[string]func(http.ResponseWriter, int){
		"left out of a success": leaveOut,
		"whole request refused": func(w http.ResponseWriter, n int) {
			if n > 0 {
				w.WriteHeader(http.StatusBadRequest)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c := startCollector(t, func(rw http.ResponseWriter, r got) {
				n := 0
				for _, id := range r.ids {
					if slices.Contains(bad, id) {
						n++
					}
				}
				answer(rw, n)
			})
			at := send.Name{Org: "acme", Endpoint: c.URL}
			w.signIn("acme", "ada")
			w.put(at, "1", "2", "3", "4", "5", "6", "7", "8", "9")
			w.keep(at)
			between(t, w.clock.next(t), time.Minute, time.Minute)
			w.wantRows(at, "1:sent", "2:sent", "3:refused", "4:sent", "5:sent", "6:sent", "7:sent", "8:refused", "9:sent")
			if s := w.state(at); s.Refused != 2 || s.LastRefusal == "" || s.LastSuccess.IsZero() {
				t.Errorf("state %+v", s)
			}
		})
	}
}

// An address that always leaves one out, and one whose number cannot be true, still
// come to an end.
func TestAnAddressThatAlwaysLeavesEventsOutComesToAnEnd(t *testing.T) {
	for _, n := range []int{1, 1000} {
		w := newWorld(t)
		c := startCollector(t, func(rw http.ResponseWriter, _ got) { leaveOut(rw, n) })
		at := send.Name{Org: "acme", Endpoint: c.URL}
		w.signIn("acme", "ada")
		w.put(at, "1", "2", "3", "4", "5")
		w.keep(at)
		w.clock.next(t)
		w.wantRows(at, "1:refused", "2:refused", "3:refused", "4:refused", "5:refused")
		if got := len(c.seen()); got > 15 {
			t.Errorf("%d requests for 5 events", got)
		}
	}
}

func TestAnAddressThatIsDownHoldsUpNoOther(t *testing.T) {
	w, up := newWorld(t), startCollector(t, accept)
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	good, bad := send.Name{Org: "acme", Endpoint: up.URL}, send.Name{Org: "acme", Endpoint: down.URL}
	w.signIn("acme", "ada")
	w.put(good, "a")
	w.put(bad, "a")
	w.keep(good, bad)
	w.clock.next(t)
	w.clock.next(t)
	w.wantRows(good, "a:sent")
	w.wantRows(bad, "a:queued")
	if s := w.state(bad); !strings.Contains(s.Problem, "refuses the connection") {
		t.Errorf("state %+v", s)
	}
	if s := w.state(good); s.Problem != "" {
		t.Errorf("state %+v", s)
	}
}

func TestTheTokensOfTwoOrganisationsNeverMix(t *testing.T) {
	w := newWorld(t)
	// Both report to the same address, which is the hardest case, and one of its own.
	refuseFirst := func(rw http.ResponseWriter, r got) {
		if strings.HasSuffix(r.token, "-0") {
			rw.WriteHeader(http.StatusUnauthorized)
		}
	}
	shared, own := startCollector(t, refuseFirst), startCollector(t, refuseFirst)
	w.signIn("acme", "ada")
	w.signIn("globex", "bob")
	names := []send.Name{{Org: "acme", Endpoint: shared.URL}, {Org: "globex", Endpoint: shared.URL}, {Org: "globex", Endpoint: own.URL}}
	for _, name := range names {
		w.put(name, name.Org+"-event")
	}
	w.keep(names...)
	for range names {
		w.clock.next(t)
	}
	for _, r := range append(shared.seen(), own.seen()...) {
		if want := map[string]string{"acme-event": "ada", "globex-event": "bob"}[r.ids[0]]; !strings.HasPrefix(r.token, want+"-") || len(r.ids) != 1 {
			t.Errorf("events %v went out with token %s", r.ids, r.token)
		}
	}
	for _, name := range names {
		w.wantRows(name, name.Org+"-event:sent")
	}
	for org, s := range w.signIns {
		for _, refused := range s.refused() {
			if refused != "" && !strings.HasPrefix(refused, s.subject+"-") {
				t.Errorf("%s was asked to replace %s", org, refused)
			}
		}
	}
}

// Between the reading of the events and the token somebody else signs in.
func TestNoEventGoesOutWithTheTokenOfSomebodyElse(t *testing.T) {
	w, c := newWorld(t), startCollector(t, accept)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.signIns["acme"].set(func(s *signIn) { s.during = sync.OnceFunc(func() { s.subject = "bob" }) })
	w.put(at, "a")
	w.keep(at)
	next := w.clock.next(t)
	wantRequests(t, c)
	w.wantRows(at, "a:queued")

	w.signIns["acme"].set(func(s *signIn) { s.subject = "ada" })
	w.clock.pass(next)
	w.clock.next(t)
	wantRequests(t, c, "ada-0 a")
}

// What waits is read after the token, and a request that is under way ends when
// what it holds may not go out any more.
func TestNothingGoesOutThatIsGoneMeanwhile(t *testing.T) {
	w := newWorld(t)
	asked, end := make(chan struct{}, 9), make(chan struct{})
	c := startCollector(t, func(http.ResponseWriter, got) {
		asked <- struct{}{}
		<-end
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	forget := func(id string) {
		if _, err := w.db.Exec("DELETE FROM usage_outbox WHERE event_id = ?", id); err != nil {
			t.Error(err)
		}
	}
	w.signIns["acme"].during = func() { forget("a") }
	w.put(at, "a", "b", "c")
	w.keep(at)
	<-asked
	wantRequests(t, c, "ada-0 b,c")
	forget("b")
	w.senders.Interrupt("other")
	w.senders.Interrupt("acme")
	<-asked
	close(end)
	w.clock.next(t)
	wantRequests(t, c, "ada-0 b,c", "ada-0 c")
	w.wantRows(at, "c:sent")
	if s := w.state(at); s.Problem != "" {
		t.Errorf("state %+v", s)
	}
}

func TestASenderStopsPromptly(t *testing.T) {
	w := newWorld(t)
	asked, end := make(chan struct{}, 1), make(chan struct{})
	c := startCollector(t, func(http.ResponseWriter, got) { asked <- struct{}{}; <-end })
	defer close(end)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	<-asked // The address never answers.
	w.keep()
	if states, err := w.senders.States(); err != nil || len(states) != 0 {
		t.Errorf("states %v, %v", states, err)
	}
	closed := make(chan struct{})
	go func() { w.senders.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(patience):
		t.Fatal("a sender did not stop")
	}
	w.keep(at)
	if states, _ := w.senders.States(); len(states) != 0 {
		t.Errorf("something started after Close: %v", states)
	}
}

// The new sender of an address waits for the one before it.
func TestTwoSendersNeverShareAQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		senders := send.New(t.Context(), send.SystemClock{}, t.Logf)
		defer senders.Close()
		at := send.Name{Org: "acme", Endpoint: "https://collector.example.org"}
		var reading atomic.Int32
		goOn := make(chan struct{})
		open := func(send.Name) (send.Ports, error) {
			return send.Ports{Queue: &slowQueue{reading: &reading, goOn: goOn}}, nil
		}
		senders.Keep(map[send.Name]usage.Person{at: {}}, open)
		synctest.Wait()
		senders.Keep(nil, open)
		senders.Keep(map[send.Name]usage.Person{at: {}}, open)
		synctest.Wait()
		if n := reading.Load(); n != 1 {
			t.Errorf("%d senders read the queue, want the first alone", n)
		}
		close(goOn)
		synctest.Wait()
		if n := reading.Load(); n != 2 {
			t.Errorf("%d senders have read the queue, want the second too", n)
		}
	})
}

type slowQueue struct {
	reading *atomic.Int32
	goOn    chan struct{}
}

func (q *slowQueue) Next(int) (send.Batch, error) {
	q.reading.Add(1)
	<-q.goOn
	return send.Batch{}, nil
}
func (q *slowQueue) Mark([]send.Item, bool) error { return nil }
func (q *slowQueue) Waiting() (int, error)        { return 0, nil }

// A database that cannot note an answer makes the sender wait, not send for ever.
func TestAnAnswerThatCannotBeNotedIsAProblem(t *testing.T) {
	w, c := newWorld(t), startCollector(t, accept)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.senders.Keep(map[send.Name]usage.Person{at: person("ada")}, func(name send.Name) (send.Ports, error) {
		ports, err := w.open(name)
		ports.Queue = noMarks{ports.Queue}
		return ports, err
	})
	between(t, w.clock.next(t), 2*time.Second, 5*time.Second)
	if s := w.state(at); !strings.Contains(s.Problem, "cannot be noted") {
		t.Errorf("state %+v", s)
	}
	wantRequests(t, c, "ada-0 a")
}

type noMarks struct{ send.Queue }

func (noMarks) Mark([]send.Item, bool) error { return errors.New("disk full") }

func TestAnAddressThatCannotBeUsedIsReportedWithoutIt(t *testing.T) {
	w := newWorld(t)
	at := send.Name{Org: "acme", Endpoint: "http://collector.example.org"}
	w.signIn("acme", "ada")
	w.keep(at)
	if s := w.state(at); !s.Stopped || s.Problem == "" || strings.Contains(s.Problem, "example.org") {
		t.Errorf("state %+v", s)
	}
}

// An answer that says success and cannot be read marks nothing, and is not asked for
// again and again.
func TestASuccessThatCannotBeReadKeepsTheBatch(t *testing.T) {
	w := newWorld(t)
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		_, _ = fmt.Fprintf(rw, `{"partialSuccess":{"rejectedLogRecords":"1","errorMessage":%q}}`, strings.Repeat("x", 1<<20))
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a", "b")
	w.keep(at)
	between(t, w.clock.next(t), time.Hour, 2*time.Hour)
	wantRequests(t, c, "ada-0 a,b")
	w.wantRows(at, "a:queued", "b:queued")
	if s := w.state(at); !s.Stopped || s.Fix != send.FixAddress || !strings.Contains(s.Problem, "cannot be read") || !s.LastSuccess.IsZero() {
		t.Errorf("state %+v", s)
	}
}

// A Resume from before a step is no reason to try again after it.
func TestAnOldResumeIsNotUsedLater(t *testing.T) {
	w, c := newWorld(t), startCollector(t, status(http.StatusUnauthorized))
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.keep(at)
	idle := w.clock.next(t)
	w.senders.Resume("acme")
	w.put(at, "a")
	w.clock.pass(idle)
	between(t, w.clock.next(t), time.Hour, 2*time.Hour)
	wantRequests(t, c, "ada-0 a", "ada-1 a")
	// The stopped one has to be waiting still.
	select {
	case again := <-w.clock.waits:
		t.Errorf("it tried again and waits %v", again.long)
	case <-time.After(200 * time.Millisecond):
	}
	wantRequests(t, c, "ada-0 a", "ada-1 a")
}

// A sign-in while a request is under way wakes the sender that this request stops.
func TestAResumeDuringAStepIsKept(t *testing.T) {
	w := newWorld(t)
	asked, answer := make(chan struct{}), make(chan struct{})
	var good atomic.Bool
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		if !good.Load() {
			asked <- struct{}{}
			<-answer
			rw.WriteHeader(http.StatusForbidden)
		}
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	<-asked
	good.Store(true)
	w.senders.Resume("acme")
	close(answer)
	for w.clock.next(t).long > 2*time.Minute { // The stopped wait can begin before the wake.
	}
	w.wantRows(at, "a:sent")
}

func TestTheHistoryIsOfThePersonAndOutlivesTheSender(t *testing.T) {
	w := newWorld(t)
	c := startCollector(t, func(rw http.ResponseWriter, r got) {
		if r.ids[0] == "bad" {
			rw.WriteHeader(http.StatusGone)
		}
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	first := w.clock.next(t)
	w.put(at, "bad")
	w.clock.pass(first)
	w.clock.next(t)
	known := func(want bool) {
		t.Helper()
		if s := w.state(at); s.LastSuccess.IsZero() == want || (s.Refused == 1) != want || (s.LastRefusal != "") != want {
			t.Errorf("state %+v, want a history: %v", s, want)
		}
	}
	known(true)
	w.keep() // Reporting is switched off and on.
	w.keep(at)
	known(true)
	w.signIn("acme", "bob")
	w.keep(at)
	known(false)
	w.signIn("acme", "ada")
	w.keep(at)
	known(false)
	w.clock.next(t)
	w.put(at, "b")
	w.keep()
	w.keep(at)
	for w.state(at).LastSuccess.IsZero() {
		w.clock.next(t)
	}
	w.senders.Forget("acme")
	w.keep(at)
	if s := w.state(at); !s.LastSuccess.IsZero() {
		t.Errorf("after a sign-out: %+v", s)
	}
}

// slowMark is a queue whose answers are noted when a test says so.
type slowMark struct {
	send.Queue
	marking, goOn chan struct{}
}

func (q slowMark) Mark(items []send.Item, refused bool) error {
	q.marking <- struct{}{}
	<-q.goOn
	return q.Queue.Mark(items, refused)
}

// The sender of before notes its last answer while the one after it is looked at.
func TestTwoSendersShareTheHistorySafely(t *testing.T) {
	w, c := newWorld(t), startCollector(t, status(http.StatusGone))
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	marking, goOn := make(chan struct{}, 9), make(chan struct{})
	open := func(name send.Name) (send.Ports, error) {
		ports, err := w.open(name)
		ports.Queue = slowMark{ports.Queue, marking, goOn}
		return ports, err
	}
	from := map[send.Name]usage.Person{at: person("ada")}
	w.senders.Keep(from, open)
	<-marking
	w.senders.Keep(nil, open)
	w.senders.Keep(from, open)
	seen := make(chan struct{})
	go func() {
		defer close(seen)
		for deadline := time.Now().Add(patience); time.Now().Before(deadline); {
			if w.state(at).Refused == 1 {
				return
			}
		}
		t.Error("the refusal is not in the history")
	}()
	for range 50 { // Let it look before, during and after.
		w.state(at)
	}
	close(goOn)
	<-seen
}

// The step that a sign-in finds under way can use it already. One that fails after
// that is not tried again at once.
func TestASignInGivesOneRoundOfRequests(t *testing.T) {
	w := newWorld(t)
	asked, token, goOn := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		if held.CompareAndSwap(false, true) {
			close(asked)
			<-goOn
		}
		rw.WriteHeader(http.StatusUnauthorized)
	})
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	<-asked
	during := sync.OnceFunc(func() { close(token); <-goOn })
	w.signIns["acme"].set(func(s *signIn) { s.during = during })
	w.senders.Interrupt("acme")
	<-token
	w.senders.Resume("acme")
	close(goOn)
	between(t, w.clock.next(t), time.Hour, 2*time.Hour)
	select {
	case again := <-w.clock.waits:
		t.Errorf("it tried again and waits %v", again.long)
	case <-time.After(200 * time.Millisecond):
	}
	wantRequests(t, c, "ada-0 a", "ada-0 a", "ada-1 a")
}

// A sign-in during the one request of a sender that stopped gives it a full start: an
// address that is only busy then is asked again soon.
func TestASignInDuringAProbeIsAFullStart(t *testing.T) {
	w := newWorld(t)
	asked, goOn := make(chan struct{}), make(chan struct{})
	var requests atomic.Int64
	c := startCollector(t, func(rw http.ResponseWriter, _ got) {
		switch requests.Add(1) {
		case 1:
			rw.WriteHeader(http.StatusForbidden)
		case 2:
			close(asked)
			<-goOn
		default:
			rw.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	defer close(goOn)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	w.keep(at)
	stopped := w.clock.next(t)
	between(t, stopped, time.Hour, 2*time.Hour)
	w.clock.pass(stopped)
	<-asked
	w.senders.Resume("acme")
	between(t, w.clock.next(t), time.Second, time.Minute)
}

// An interrupt while a token is fetched does not hide what the fetch says, as when the
// fetch itself finds that the sign-in has ended. A token that it brings is not used.
func TestAnInterruptDuringTheFetchOfAToken(t *testing.T) {
	w, c := newWorld(t), startCollector(t, accept)
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ada")
	w.put(at, "a")
	acme := w.signIns["acme"]
	acme.set(func(s *signIn) { s.ended, s.during = true, func() { w.senders.Interrupt("acme") } })
	w.keep(at)
	between(t, w.clock.next(t), time.Hour, 2*time.Hour)
	if n := len(acme.refused()); n != 1 {
		t.Errorf("%d tokens were asked for", n)
	}
	acme.set(func(s *signIn) {
		s.ended, s.during = false, func() {
			if s.number++; s.number < 3 {
				w.senders.Interrupt("acme")
			}
		}
	})
	w.senders.Resume("acme")
	between(t, w.clock.next(t), time.Minute, time.Minute)
	wantRequests(t, c, "ada-3 a")
}

// How an address does belongs to the person. Somebody who signs in after another one begins
// anew: without that one's problem, refusals and waits.
func TestAnotherPersonBeginsAnew(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		wait   time.Duration
	}{"asked to wait": {http.StatusServiceUnavailable, time.Hour}, "stopped": {http.StatusForbidden, time.Hour}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			sink := startCollector(t, func(rw http.ResponseWriter, r got) {
				if strings.HasPrefix(r.token, "ann") {
					rw.Header().Set("Retry-After", "3600")
					rw.WriteHeader(c.status)
				}
			})
			at := send.Name{Org: "acme", Endpoint: sink.URL}
			w.signIn("acme", "ann")
			w.put(at, "a")
			w.keep(at)
			between(t, w.clock.next(t), c.wait, 2*time.Hour)
			before := len(sink.seen())
			w.keep(at) // The same person goes on with the same sender, which waits on.
			select {
			case again := <-w.clock.waits:
				t.Errorf("another sender for ann, which waits %v", again.long)
			case <-time.After(200 * time.Millisecond):
			}
			if s := w.state(at); s.Problem == "" || s.Person != person("ann") {
				t.Fatalf("ann: %+v", s)
			}

			w.signIn("acme", "bob")
			w.put(at, "b")
			w.keep(at)
			if s := w.state(at); s.Problem != "" || s.Fix != "" || s.Stopped || s.Person != person("bob") {
				t.Errorf("bob has the state of ann: %+v", s)
			}
			between(t, w.clock.next(t), time.Minute, time.Minute)
			if s := w.state(at); s.Problem != "" || s.LastSuccess.IsZero() || s.Refused != 0 {
				t.Errorf("bob: %+v", s)
			}
			if got := sink.seen()[before:]; len(got) != 1 || got[0].token != "bob-0" {
				t.Errorf("requests for bob: %+v", got)
			}
		})
	}
}

// The one before is gone, also when there can be no sender for the next person.
func TestAnotherPersonAndNoSender(t *testing.T) {
	w, c := newWorld(t), startCollector(t, status(http.StatusForbidden))
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ann")
	w.put(at, "a")
	w.keep(at)
	w.clock.next(t)
	bob := map[send.Name]usage.Person{at: person("bob")}
	w.senders.Keep(bob, func(send.Name) (send.Ports, error) { return send.Ports{}, errors.New("no way there") })
	states, err := w.senders.States()
	if err != nil || len(states) != 1 || states[0].Person != person("bob") || states[0].Problem != "no way there" {
		t.Errorf("%+v, %v", states, err)
	}
	w.senders.Keep(bob, w.open) // And it is gone when there is a way.
	if states, err = w.senders.States(); err != nil || len(states) != 1 || states[0].Problem == "no way there" {
		t.Errorf("%+v, %v", states, err)
	}
}

// The sender of ann leaves alone what bob reports before anybody told it of him. Otherwise
// what the address does with it would be in nobody's history.
func TestReportsWaitForTheSenderOfTheirPerson(t *testing.T) {
	w, c := newWorld(t), startCollector(t, status(http.StatusUnprocessableEntity))
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ann")
	w.keep(at)
	idle := w.clock.next(t)
	w.signIns["acme"].set(func(s *signIn) { s.subject = "bob" })
	p := person("bob")
	if err := store.SignInUsage(w.db, "acme", store.UsagePerson{Issuer: p.Issuer, Subject: p.Subject, SignedIn: w.clock.Now()}); err != nil {
		t.Fatal(err)
	}
	w.put(at, "b")
	w.clock.pass(idle)
	w.clock.next(t)
	w.wantRows(at, "b:queued")
	wantRequests(t, c)
	if s := w.state(at); s.Person != person("ann") || s.Refused != 0 || s.Problem != "" {
		t.Errorf("ann: %+v", s)
	}
	w.keep(at)
	w.clock.next(t)
	w.wantRows(at, "b:refused")
	wantRequests(t, c, "bob-0 b")
	if s := w.state(at); s.Person != p || s.Refused != 1 {
		t.Errorf("bob: %+v", s)
	}
}

// The same when bob signs in while the sender of ann gets its token.
func TestReportsOfTheNextPersonWaitAlsoAfterTheToken(t *testing.T) {
	w, c := newWorld(t), startCollector(t, status(http.StatusUnprocessableEntity))
	at := send.Name{Org: "acme", Endpoint: c.URL}
	w.signIn("acme", "ann")
	w.put(at, "a")
	one, p := w.signIns["acme"], person("bob")
	one.set(func(s *signIn) {
		s.during = sync.OnceFunc(func() {
			if err := store.SignInUsage(w.db, "acme", store.UsagePerson{Issuer: p.Issuer, Subject: p.Subject, SignedIn: time.Unix(1, 0)}); err != nil {
				t.Error(err)
			}
			w.put(at, "b")
			s.subject = "bob"
		})
	})
	w.keep(at)
	w.clock.next(t)
	w.wantRows(at, "b:queued")
	wantRequests(t, c)
}
