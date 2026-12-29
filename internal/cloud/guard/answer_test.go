package guard_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// ends are all ways in which a sign-in can stop to count while a call is answered.
var ends = map[string]func(cloud, string) error{
	"end of access": func(c cloud, person string) error { return c.EndAccess(context.Background(), person) },
	"removal":       func(c cloud, person string) error { return c.Remove(context.Background(), person) },
	"a day":         func(c cloud, _ string) error { c.Clock.Add(24 * 60 * people.Tolerance); return nil },
}

// What a handler wrote for somebody whose access ends before it goes out stays here. Whoever
// made a change hears of it all the same, and of a failure only that they are out.
func TestAnAnswerNeedsItsSignInUntilItIsOut(t *testing.T) {
	for name, end := range ends {
		var c cloud
		answers := func(status int) guard.Handler {
			return func(w http.ResponseWriter, r *http.Request, who people.Subject) {
				w.Header().Set("X-Secret", "secret")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "secret")
				if err := end(c, who.Person()); err != nil {
					t.Error(name, err)
				}
			}
		}
		c = newCloud(t, route("/read", guard.SignedIn("project.read"), answers(200)), route("/both", guard.SignedIn("!change", "project.read"), answers(200)),
			route("/refused", guard.SignedIn("!change"), answers(403)), route("/changed", guard.SignedIn("!change"), answers(200)))
		for path, want := range map[string]int{"/read": 401, "/both": 401, "/refused": 401, "/changed": 200} {
			c.Clock.Add(time.Minute)
			access, person := c.signIn(t)
			w := c.get(path, "Bearer "+access)
			if w.Code != want || (want == 200) != strings.Contains(w.Body.String()+w.Header().Get("X-Secret"), "secret") {
				t.Errorf("%s at %s: %d %q %v", name, path, w.Code, w.Body, w.Header())
			}
			if name == "removal" {
				if err := c.TakeBack(t.Context(), person); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// Whoever lost a right gets no answer that was made with it, and stays signed in. The code
// says that the same question can be asked again.
func TestAnAnswerNeedsTheRightsItWasMadeWith(t *testing.T) {
	var c cloud
	var lost people.Loss
	loses := func(status int) guard.Handler {
		return func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "secret")
			c.Lose(lost)
		}
	}
	c = newCloud(t, route("/read", guard.SignedIn("project.read"), loses(200)), route("/refused", guard.SignedIn("!change"), loses(403)), route("/changed", guard.SignedIn("!change"), loses(200)))
	access, person := c.signIn(t)
	for _, l := range []people.Loss{{People: []string{"somebody", person}}, {Everyone: true}, {People: []string{"somebody"}}} {
		lost = l
		for path, want := range map[string]int{"/read": 503, "/refused": 503, "/changed": 200} {
			if len(l.People) == 1 { // It is not about them.
				want = map[string]int{"/read": 200, "/refused": 403, "/changed": 200}[path]
			}
			w := c.get(path, "Bearer "+access)
			if w.Code != want || (want == 503) == strings.Contains(w.Body.String(), "secret") || (want == 503) != (w.Header().Get("Retry-After") != "") {
				t.Errorf("%+v at %s: %d %q %v", l, path, w.Code, w.Body, w.Header())
			}
		}
	}
	if w := c.get("/in", "Bearer "+access); w.Code != 200 {
		t.Errorf("they are out: %d", w.Code)
	}
	if !strings.Contains(c.log.String(), `"refused":"rights lost"`) {
		t.Error("the log does not say it")
	}
}

// deaf is a connection on which something fails, though nobody has ended anything.
type deaf struct {
	*httptest.ResponseRecorder
	write, flush error
}

func (d deaf) Write(b []byte) (int, error) { return len(b), d.write }
func (d deaf) FlushError() error           { return d.flush }

func TestAnAnswerThatDidNotGoOutIsCutInTheLog(t *testing.T) {
	broken := errors.New("broken")
	for _, w := range []deaf{{write: broken}, {flush: broken}} {
		c := newCloud(t)
		w.ResponseRecorder = httptest.NewRecorder()
		func() {
			defer func() {
				if recover() != http.ErrAbortHandler {
					t.Error("the connection goes on")
				}
			}()
			c.ServeHTTP(w, httptest.NewRequest("GET", "/open", nil))
		}()
		if !strings.Contains(c.log.String(), `"cut":true`) {
			t.Errorf("%+v: %s", w, c.log.String())
		}
	}
}

// A handler that reads stops with the sign-in. One that changes something goes on, because
// the store decides whether it may.
// late lets something happen after the guard has looked behind the handler, when the answer
// is on its way to the connection.
type late struct {
	*httptest.ResponseRecorder
	happens func()
}

func (l *late) Header() http.Header {
	if l.happens != nil {
		l.happens()
		l.happens = nil
	}
	return l.ResponseRecorder.Header()
}

func TestTheLastLookIsDirectlyBeforeTheAnswerGoesOut(t *testing.T) {
	for _, path := range []string{"/read", "/enter"} {
		for name, happens := range map[string]func(c cloud, person string, leave func()) error{
			"nothing": func(cloud, string, func()) error { return nil },
			"the end": func(c cloud, person string, _ func()) error { return c.EndAccess(context.Background(), person) },
			"a lost right": func(c cloud, person string, _ func()) error {
				c.Lose(people.Loss{People: []string{person}})
				return nil
			},
			"the caller leaves": func(_ cloud, _ string, leave func()) error { leave(); return nil },
		} {
			var c cloud
			var access string
			undone := 0
			c = newCloud(t, route("/read", guard.SignedIn("project.read"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
				_, _ = io.WriteString(w, "secret")
			}), route("/enter", guard.Open("a test"), func(w http.ResponseWriter, r *http.Request, _ people.Subject) {
				guard.Made(r.Context(), func(ctx context.Context) {
					undone++
					if ctx.Err() != nil {
						t.Error("the clean-up ends with the call")
					}
				})
				who, err := c.Service.Authenticate(r.Context(), access)
				if err := errors.Join(err, guard.AnswerFor(r.Context(), who)); err != nil {
					t.Error(err)
				}
				_, _ = io.WriteString(w, "secret")
			}))
			var person string
			access, person = c.signIn(t)
			ctx, leave := context.WithCancel(t.Context())
			w := &late{httptest.NewRecorder(), func() {
				if err := happens(c, person, leave); err != nil {
					t.Error(err)
				}
			}}
			r := httptest.NewRequest("GET", path, nil).WithContext(ctx)
			if path == "/read" {
				r.Header.Set("Authorization", "Bearer "+access)
			}
			cut := false
			func() {
				defer func() { cut = recover() == http.ErrAbortHandler }()
				c.ServeHTTP(w, r)
			}()
			leave()
			goesOut := name == "nothing"
			if cut == goesOut || (w.Body.String() == "secret") != goesOut {
				t.Errorf("%s and %s: cut %v, %q", path, name, cut, w.Body)
			}
			if want := path == "/enter" && !goesOut; (undone == 1) != want || undone > 1 {
				t.Errorf("%s and %s: undone %d times", path, name, undone)
			}
		}
	}
}

// An end that comes when all is written still counts as a cut, and it has done its work on the
// connection before that takes another answer.
func TestAnEndThatComesWithTheLastByte(t *testing.T) {
	c := newCloud(t, route("/read", guard.SignedIn("project.read"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		_, _ = io.WriteString(w, "secret")
	}))
	access, person := c.signIn(t)
	r := httptest.NewRequest("GET", "/read", nil)
	r.Header.Set("Authorization", "Bearer "+access)
	w := &last{ResponseRecorder: httptest.NewRecorder(), happens: func() { c.Lose(people.Loss{People: []string{person}}) }}
	cut := false
	func() {
		defer func() { cut = recover() == http.ErrAbortHandler }()
		c.ServeHTTP(w, r)
	}()
	if !cut || !w.deadline {
		t.Errorf("cut %v, and the connection has its deadline: %v", cut, w.deadline)
	}
}

// last lets something happen when the last byte is out.
type last struct {
	*httptest.ResponseRecorder
	happens  func()
	deadline bool
}

func (l *last) FlushError() error { l.happens(); return nil }

func (l *last) SetWriteDeadline(time.Time) error {
	time.Sleep(20 * time.Millisecond) // so that a guard that does not wait is seen
	l.deadline = true
	return nil
}

func TestAHandlerHearsOfTheEnd(t *testing.T) {
	var c cloud
	heard := func(w http.ResponseWriter, r *http.Request, who people.Subject) {
		if err := c.EndAccess(context.Background(), who.Person()); err != nil {
			t.Error(err)
		}
		if ended := r.Context().Err() != nil; ended != (r.URL.Path == "/read") {
			t.Errorf("%s: %v", r.URL.Path, ended)
		}
	}
	c = newCloud(t, route("/read", guard.SignedIn("project.read"), heard), route("/change", guard.SignedIn("!change"), heard))
	for _, path := range []string{"/read", "/change"} {
		c.Clock.Add(time.Minute)
		access, _ := c.signIn(t)
		c.get(path, "Bearer "+access)
	}
}

// In an open call the sign-in can be made. Its answer is held from then on, and once the
// proof is used up no refusal says that it can work later.
func TestAnOpenCallCanAnswerForSomebody(t *testing.T) {
	var c cloud
	var access, person string
	undone := 0
	who := func(ctx context.Context) people.Subject {
		out, err := c.Service.Authenticate(ctx, access)
		if err != nil {
			t.Error(err)
		}
		return out
	}
	c = newCloud(t, route("/enter", guard.Open("a test"), func(w http.ResponseWriter, r *http.Request, _ people.Subject) {
		guard.Made(r.Context(), func(context.Context) { undone++ })
		if err := guard.AnswerFor(r.Context(), who(r.Context())); err != nil {
			t.Error(err)
		}
		if guard.AnswerFor(r.Context(), who(r.Context())) == nil {
			t.Error("an answer for two")
		}
		_, _ = io.WriteString(w, "secret")
		switch r.URL.RawQuery {
		case "end":
			if err := c.EndAccess(context.Background(), person); err != nil {
				t.Error(err)
			}
		case "clock":
			c.Clock.Correct(2 * people.Tolerance)
		case "panic":
			panic("x")
		}
	}))
	for query, want := range map[string]int{"": 200, "end": 401, "panic": 401, "clock": 401} {
		c.Clock.Add(time.Minute)
		access, person = c.signIn(t)
		undone = 0
		if w := c.get("/enter?" + query); w.Code != want || (want == 200) != (w.Body.String() == "secret") {
			t.Errorf("%q: %d %q", query, w.Code, w.Body)
		}
		if (undone == 1) != (want != 200) || undone > 1 {
			t.Errorf("%q: undone %d times", query, undone)
		}
		if query == "clock" {
			c.Clock.Correct(-2 * people.Tolerance)
		}
	}
	if err := guard.AnswerFor(t.Context(), people.Subject{}); err == nil {
		t.Error("an answer outside of a call")
	}
}

// A caller who takes the answer slowly gets no more of it after the end.
func TestTheEndCutsWhatIsOnItsWay(t *testing.T) {
	for name, end := range map[string]func(cloud, string) error{
		"an end":  func(c cloud, person string) error { return c.EndAccess(context.Background(), person) },
		"a right": func(c cloud, person string) error { c.Lose(people.Loss{People: []string{person}}); return nil },
	} {
		t.Run(name, func(t *testing.T) { cutsWhatIsOnItsWay(t, end) })
	}
}

func cutsWhatIsOnItsWay(t *testing.T, end func(cloud, string) error) {
	t.Helper()
	const size = 4 << 20
	c := newCloud(t, route("/read", guard.SignedIn("project.read"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		_, _ = w.Write([]byte(strings.Repeat("x", size)))
	}))
	access, person := c.signIn(t)
	over := make(chan struct{}, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { over <- struct{}{} }()
		c.ServeHTTP(w, r)
	}))
	defer s.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(s.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.(*net.TCPConn).SetReadBuffer(16 << 10)
	_, _ = io.WriteString(conn, "GET /read HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer "+access+"\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReaderSize(conn, 4<<10), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := end(c, person); err != nil {
		t.Fatal(err)
	}
	select {
	case <-over:
	case <-time.After(10 * time.Second):
		t.Fatal("the answer still waits for its reader")
	}
	n, err := io.Copy(io.Discard, resp.Body)
	if n >= size || !errors.Is(err, io.ErrUnexpectedEOF) && !strings.Contains(err.Error(), "reset") {
		t.Errorf("%d of %d bytes came: %v", n, size, err)
	}
	if !strings.Contains(c.log.String(), `"cut":true`) {
		t.Error("the log does not say it")
	}
}

// The next answer of a connection is not touched by the end of the one before.
func TestAnAnswerIsNotFollowedAnyMore(t *testing.T) {
	c := newCloud(t)
	s := httptest.NewServer(c)
	defer s.Close()
	for range 3 {
		c.Clock.Add(time.Minute)
		access, person := c.signIn(t)
		r, _ := http.NewRequestWithContext(t.Context(), "GET", s.URL+"/in", nil)
		r.Header.Set("Authorization", "Bearer "+access)
		resp, err := s.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "hello "+person {
			t.Errorf("%q %v", body, err)
		}
		resp.Body.Close()
		if err := c.EndAccess(t.Context(), person); err != nil {
			t.Fatal(err)
		}
		if resp, err = s.Client().Get(s.URL + "/open"); err != nil || resp.StatusCode != 200 {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
}

// A handler cannot send anything by itself: it has no way to the connection.
func TestAHandlerHasNoWayToTheConnection(t *testing.T) {
	newCloud(t, route("/way", guard.Open("a test"), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		_, flusher := w.(http.Flusher)
		_, hijacker := w.(http.Hijacker)
		_, wrapper := w.(interface{ Unwrap() http.ResponseWriter })
		if flusher || hijacker || wrapper {
			t.Error("there is one")
		}
		if http.NewResponseController(w).Flush() == nil {
			t.Error("it can flush")
		}
	})).get("/way")
}
