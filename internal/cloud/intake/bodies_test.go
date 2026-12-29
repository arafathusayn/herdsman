package intake_test

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/intake"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	peoplememory "github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
)

const mib = int64(1) << 20

// counter stands in for the memory: it counts the bytes that each request said it brings,
// from the first look into its body to its answer.
type counter struct {
	mu        sync.Mutex
	now, most int64
	of        map[string]int64
	mostOf    int64
}

func (c *counter) add(person string, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now += size
	c.of[person] += size
	c.most, c.mostOf = max(c.most, c.now), max(c.mostOf, c.of[person])
}

func (c *counter) held() int64 { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

// ending notes when the answer is written.
type ending struct {
	http.ResponseWriter
	end func()
}

func (e ending) WriteHeader(status int) { e.end(); e.ResponseWriter.WriteHeader(status) }

// slow is a body that comes only when it is let go.
type slow struct {
	io.Reader
	begin func()
	let   chan struct{}
}

func (s slow) Read(p []byte) (int, error) {
	s.begin()
	<-s.let
	return s.Reader.Read(p)
}

// desk is the route with its guard, in a bubble with its own time.
type desk struct {
	t *testing.T
	*cloud
	guard   *guard.Guard
	counter *counter
	wait    sync.WaitGroup
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	c := &cloud{World: peopletest.NewWorld(t, peopletest.OnMemory(peoplememory.New())), usage: &memory.Store{}}
	log := slog.New(slog.NewJSONHandler(c, nil))
	g, err := guard.New(guard.Options{SignIns: c.Service, Rights: rights{}, Log: log},
		intake.Route(func(who people.Subject) usage.ReportStore { return asking{c.usage, c, who} }, log))
	if err != nil {
		t.Fatal(err)
	}
	return &desk{t: t, cloud: c, guard: g, counter: &counter{of: map[string]int64{}}}
}

type sent struct {
	let    chan struct{}
	answer *httptest.ResponseRecorder
	took   time.Duration
	done   bool
}

// send begins a request that says it has so many bytes. -1 says nothing about them.
func (d *desk) send(person string, size int64) *sent {
	token := "x"
	if person != "" {
		token = d.token(person)
	}
	s := &sent{let: make(chan struct{}), answer: httptest.NewRecorder()}
	counts := size
	if size < 0 {
		counts = 8 * mib
	}
	looked := false
	begin := sync.OnceFunc(func() { looked = true; d.counter.add(person, counts) })
	r := httptest.NewRequest("POST", "/v1/logs", slow{strings.NewReader(`{"resourceLogs":[]}`), begin, s.let})
	r.ContentLength = size
	r.Header.Set("Authorization", "Bearer "+token)
	d.wait.Go(func() {
		start := time.Now()
		d.guard.ServeHTTP(ending{s.answer, func() {
			if looked {
				d.counter.add(person, -counts)
			}
		}}, r)
		s.took, s.done = time.Since(start), true
	})
	synctest.Wait()
	return s
}

func (s *sent) is(t *testing.T, name string, status int, took time.Duration) {
	t.Helper()
	if !s.done {
		t.Errorf("%s: there is no answer yet", name)
		return
	}
	retry := ""
	if status == 503 {
		retry = "30"
	}
	if s.answer.Code != status || s.answer.Header().Get("Retry-After") != retry || s.took != took {
		t.Errorf("%s: %d, Retry-After %q, after %v; want %d after %v", name, s.answer.Code, s.answer.Header().Get("Retry-After"), s.took, status, took)
	}
}

func TestTheBodiesOfAllRequestsHaveALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDesk(t)
		var all []*sent
		for i := range 60 { // 3 of each of 20 people, together 480 MiB
			all = append(all, d.send(fmt.Sprint("person ", i%20), 8*mib))
		}
		if got := d.counter.held(); got != 64*mib {
			t.Errorf("%d MiB are held", got/mib)
		}
		// One goes at a time, and what is held is counted when all the others stand still. In
		// between, one that has given its part back can still have to write its answer.
		for i, s := range all {
			close(s.let)
			synctest.Wait()
			s.is(t, fmt.Sprint("request ", i), 200, 0)
			if got, want := d.counter.held(), min(64*mib, int64(len(all)-i-1)*8*mib); got != want {
				t.Errorf("after request %d, %d MiB are held; want %d", i, got/mib, want/mib)
			}
		}
		d.wait.Wait()
	})
}

// A slow sender keeps its part and nothing more. Its own next requests wait and get a 503,
// and everybody else goes on.
func TestASlowSenderHoldsUpOnlyItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDesk(t)
		one, unknown := d.send("ann", 8*mib), d.send("ann", -1) // Without a length it counts as the largest.
		third := d.send("ann", 1)
		quick := d.send("bob", 8*mib)
		close(quick.let)
		synctest.Wait()
		quick.is(t, "somebody else", 200, 0)
		if got := d.counter.mostOf; got != 16*mib {
			t.Errorf("ann holds %d MiB", got/mib)
		}
		time.Sleep(4 * time.Second)
		fourth := d.send("ann", 1)
		time.Sleep(time.Second)
		synctest.Wait()
		third.is(t, "one too many", 503, 5*time.Second)
		close(one.let) // Now there is room for the one that still waits.
		close(fourth.let)
		synctest.Wait()
		fourth.is(t, "the one that waited", 200, time.Second)
		close(unknown.let)
		d.wait.Wait()
		last := d.send("ann", 8*mib)
		close(last.let)
		d.wait.Wait()
		last.is(t, "after all", 200, 0)
		if log := d.lines(); !strings.Contains(log, "too many reports at once") {
			t.Errorf("the log does not say why:\n%s", log)
		}
	})
}

// A large request is not kept out by small ones that come later, and those go on when it
// gives up.
func TestTheFirstToComeIsTheFirstToGet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDesk(t)
		var full []*sent
		for i := range 8 {
			size := 8 * mib
			if i == 7 {
				size = 7 * mib
			}
			full = append(full, d.send(fmt.Sprint("person ", i), size))
		}
		large := d.send("large", 8*mib)
		time.Sleep(time.Second)
		small := d.send("small", mib)
		close(small.let)
		close(large.let)
		if synctest.Wait(); d.counter.held() != 63*mib {
			t.Errorf("a small request went before: %d MiB", d.counter.held()/mib)
		}
		time.Sleep(4 * time.Second)
		// The end of the large one lets the small one in.
		synctest.Wait()
		large.is(t, "large", 503, 5*time.Second)
		small.is(t, "small", 200, 4*time.Second)
		for _, s := range full {
			close(s.let)
		}
		d.wait.Wait()
	})
}

// Without a sign-in nobody looks into the body, so it takes no part of the memory.
func TestNobodyTakesMemoryWithoutASignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDesk(t)
		for range 40 {
			d.send("", 8*mib).is(t, "nobody", 401, 0)
		}
		if d.counter.most != 0 {
			t.Errorf("%d MiB were read", d.counter.most/mib)
		}
		s := d.send("ann", 8*mib)
		close(s.let)
		d.wait.Wait()
		s.is(t, "ann", 200, 0)
	})
}

// A request that fails gives its part back too.
func TestATroubleGivesTheMemoryBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDesk(t)
		d.trouble(func() error { panic("private") })
		for i := range 5 {
			r := httptest.NewRequest("POST", "/v1/logs", strings.NewReader(string(recorded(t, "tokens"))))
			r.ContentLength = 64 * mib // More than a body may have counts as the most.
			r.Header.Set("Authorization", "Bearer "+d.token("ann"))
			w, start := httptest.NewRecorder(), time.Now()
			if d.guard.ServeHTTP(w, r); w.Code != 503 || time.Since(start) != 0 {
				t.Errorf("request %d: %d after %v", i, w.Code, time.Since(start))
			}
		}
	})
}
