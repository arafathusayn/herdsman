package send_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/send"
)

// tested is an address that is asked with an empty request.
type tested struct {
	*httptest.Server
	asked atomic.Int64
	token atomic.Pointer[string]
	body  atomic.Pointer[string]
}

func startTested(t *testing.T, start func(http.Handler) *httptest.Server, answer http.HandlerFunc) *tested {
	t.Helper()
	at := &tested{}
	at.Server = start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, token := string(raw), r.Header.Get("Authorization")
		at.asked.Add(1)
		at.body.Store(&body)
		at.token.Store(&token)
		answer(w, r)
	}))
	t.Cleanup(at.Close)
	return at
}

// one has a world with one address of acme, whose person is ada.
func one(t *testing.T, endpoint string) (*world, send.Name) {
	w, name := newWorld(t), send.Name{Org: "acme", Endpoint: endpoint}
	w.signIn("acme", "ada")
	w.keep(name)
	w.clock.next(t) // The queue is empty.
	return w, name
}

func ada() (usage.Person, error) { return person("ada"), nil }

func TestATestSendsNoReport(t *testing.T) {
	at := startTested(t, httptest.NewServer, func(http.ResponseWriter, *http.Request) {})
	w, name := one(t, at.URL)
	w.put(name, "1")
	if err := w.senders.Test(t.Context(), name, ada); err != nil {
		t.Fatal(err)
	}
	var body map[string][]any
	if err := json.Unmarshal([]byte(*at.body.Load()), &body); err != nil || len(body) != 1 || body["resourceLogs"] == nil || len(body["resourceLogs"]) != 0 {
		t.Errorf("the request is not empty: %s", *at.body.Load())
	}
	if *at.token.Load() != "Bearer ada-0" {
		t.Errorf("token %q", *at.token.Load())
	}
	w.wantRows(name, "1:queued")
	if s := w.state(name); s.Problem != "" || !s.LastSuccess.IsZero() || s.Waiting != 1 {
		t.Errorf("the test left something: %+v", s)
	}
}

func TestEachFailureOfAnAddressHasItsOwnFix(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	plain := httptest.NewServer
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for name, c := range map[string]struct {
		endpoint string
		fix      send.Fix
	}{
		"nobody is there":     {down.URL, send.FixConnection},
		"another certificate": {startTested(t, httptest.NewTLSServer, status(200)).URL, send.FixCertificate},
		"401":                 {startTested(t, plain, status(401)).URL, send.FixAccess},
		"403":                 {startTested(t, plain, status(403)).URL, send.FixAccess},
		"404":                 {startTested(t, plain, status(404)).URL, send.FixAddress},
		"a redirect":          {startTested(t, plain, status(302)).URL, send.FixAddress},
		"400":                 {startTested(t, plain, status(400)).URL, send.FixAddress},
		"a web page": {startTested(t, plain, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<html>")
		}).URL, send.FixAddress},
		"503":                    {startTested(t, plain, status(503)).URL, send.FixLater},
		"500":                    {startTested(t, plain, status(500)).URL, send.FixLater},
		"no address that can be": {"http://collector.example.org", send.FixAddress},
	} {
		w, at := newWorld(t), send.Name{Org: "acme", Endpoint: c.endpoint}
		w.signIn("acme", "ada")
		w.keep(at)
		err := w.senders.Test(t.Context(), at, ada)
		if err == nil || send.FixOf(err) != c.fix {
			t.Errorf("%s: %v, %q", name, err, send.FixOf(err))
			continue
		}
		if text := err.Error(); strings.Contains(text, "ada-0") || strings.Contains(text, "127.0.0.1") || strings.Contains(text, "example.org") {
			t.Errorf("%s: the error names the token or the address: %s", name, text)
		}
	}
}

// Nobody gets a token who gets no reports, or whom the person did not agree to.
func TestNoTokenGoesWhereNoneMayGo(t *testing.T) {
	at := startTested(t, httptest.NewServer, func(http.ResponseWriter, *http.Request) {})
	w, name := one(t, at.URL)
	refused := errors.New("not agreed")
	if err := w.senders.Test(t.Context(), name, func() (usage.Person, error) { return usage.Person{}, refused }); !errors.Is(err, refused) || send.FixOf(err) != "" {
		t.Errorf("%v", err)
	}
	if n := len(w.signIns["acme"].refused()); n != 0 {
		t.Errorf("a token was fetched %d times", n)
	}
	if err := w.senders.Test(t.Context(), send.Name{Org: "other", Endpoint: at.URL}, ada); !errors.Is(err, send.ErrOff) {
		t.Errorf("an address without reports: %v", err)
	}
	// Somebody else signs in, and the settings change, while the token is fetched.
	if err := w.senders.Test(t.Context(), name, func() (usage.Person, error) { return person("eve"), nil }); !errors.Is(err, send.ErrChanged) {
		t.Errorf("another person: %v", err)
	}
	calls := 0
	if err := w.senders.Test(t.Context(), name, func() (usage.Person, error) {
		if calls++; calls > 1 {
			return usage.Person{}, refused
		}
		return ada()
	}); !errors.Is(err, refused) {
		t.Errorf("changed meanwhile: %v", err)
	}
	w.signIns["acme"].set(func(s *signIn) { s.ended = true })
	if err := w.senders.Test(t.Context(), name, ada); send.FixOf(err) != send.FixSignIn {
		t.Errorf("ended: %v", err)
	}
	if n := at.asked.Load(); n != 0 {
		t.Errorf("the address was asked %d times", n)
	}
}

func TestATestEndsAsARequestDoes(t *testing.T) {
	asked := make(chan struct{}, 9)
	at := startTested(t, httptest.NewServer, func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-r.Context().Done()
	})
	w, name := one(t, at.URL)
	for what, end := range map[string]func(){
		"a sign-out":       func() { w.senders.Interrupt("acme") },
		"a sign-in":        func() { w.senders.Resume("acme") },
		"no reports to it": func() { w.keep(); w.keep(name) },
	} {
		done := make(chan error, 1)
		go func() { done <- w.senders.Test(t.Context(), name, ada) }()
		<-asked
		end()
		select {
		case err := <-done:
			if !errors.Is(err, send.ErrChanged) {
				t.Errorf("%s: %v", what, err)
			}
		case <-time.After(patience):
			t.Fatalf("%s: the test goes on", what)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := w.senders.Test(ctx, name, ada); send.FixOf(err) != send.FixConnection || !strings.Contains(err.Error(), "in time") {
		t.Errorf("no answer in time: %v", err)
	}
	<-asked
	done := make(chan error, 1)
	go func() { done <- w.senders.Test(t.Context(), name, ada) }()
	<-asked
	w.senders.Close()
	if err := <-done; !errors.Is(err, send.ErrChanged) {
		t.Errorf("the daemon's stop: %v", err)
	}
}
