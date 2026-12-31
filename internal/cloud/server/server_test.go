package server

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

const soon = 10 * time.Second

func TestListenTakesOnlyALoopbackAddressWithoutAProxy(t *testing.T) {
	for address, want := range map[string]error{
		"127.0.0.1:0": nil, "[::ffff:127.0.0.1]:0": nil,
		"0.0.0.0:0": ErrPlain, "[::]:0": ErrPlain, "192.0.2.1:0": ErrPlain, "[::ffff:192.0.2.1]:0": ErrPlain,
		":0": ErrListen, "localhost:0": ErrListen, "127.0.0.1": ErrListen, "": ErrListen,
	} {
		ln, err := Listen(address, false)
		if !errors.Is(err, want) || (ln == nil) != (want != nil) {
			t.Errorf("%q: %v", address, err)
		}
		if ln != nil {
			ln.Close()
		}
	}
	ln, err := Listen("0.0.0.0:0", true)
	if err != nil {
		t.Fatal("behind a proxy:", err)
	}
	ln.Close()
}

type running struct {
	url    string
	health *Health
	stop   context.CancelFunc
	ended  chan error
	log    *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(b)
}

func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func run(t *testing.T, check func(context.Context) error, every time.Duration, more ...guard.Route) running {
	t.Helper()
	ln, err := Listen("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	r := running{url: "http://" + ln.Addr().String(), ended: make(chan error, 1), log: new(syncBuffer)}
	l := slog.New(slog.NewTextHandler(r.log, nil))
	r.health = NewHealth(check, l)
	r.health.every = every
	_ = r.health.Check(t.Context())
	g, err := guard.New(guard.Options{Log: l}, append(more, r.health.Routes()...)...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	r.stop = stop
	go func() { r.ended <- Run(ctx, ln, g, r.health, l) }()
	t.Cleanup(stop)
	return r
}

func (r running) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.ended:
		return err
	case <-time.After(2 * soon):
		t.Fatal("the server does not end")
		return nil
	}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestReadyFollowsTheCheckAndSaysNoMore(t *testing.T) {
	var bad atomic.Bool
	r := run(t, func(context.Context) error {
		if bad.Load() {
			return errors.New("the disk of ada")
		}
		return nil
	}, 5*time.Millisecond)
	expect := func(status int, body string) {
		t.Helper()
		var code int
		var got string
		for end := time.Now().Add(soon); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if code, got = get(t, r.url+"/readyz"); code == status && got == body {
				return
			}
		}
		t.Fatalf("readyz: %d %q", code, got)
	}
	expect(200, "ok\n")
	bad.Store(true)
	expect(503, "no\n")
	if resp, err := http.Get(r.url + "/readyz"); err != nil || resp.Header.Get("Retry-After") != "10" {
		t.Error("no time to wait", err)
	} else {
		resp.Body.Close()
	}
	if code, body := get(t, r.url+"/healthz"); code != 200 || body != "ok\n" {
		t.Errorf("healthz: %d %q", code, body)
	}
	bad.Store(false)
	expect(200, "ok\n")
	r.stop()
	if err := r.end(t); err != nil || strings.Contains(r.log.String(), "ada") {
		t.Error(err, r.log)
	}
}

func TestAnOldAnswerIsNotReady(t *testing.T) {
	h := NewHealth(func(context.Context) error { return nil }, slog.New(slog.DiscardHandler))
	if h.ready() {
		t.Error("ready before the first check")
	}
	if err := h.Check(t.Context()); err != nil || !h.ready() {
		t.Error("not ready", err)
	}
	h.check = func(context.Context) error { return errors.New("full") }
	if err := h.Check(t.Context()); err == nil || h.ready() {
		t.Error("ready after a bad check", err)
	}
	old := time.Now().Add(-3 * h.every)
	if h.good.Store(&old); h.ready() {
		t.Error("ready while the check hangs")
	}
}

// A check that only waited for too long says nothing about the Cloud. The last good one counts
// for as long as it does while a check hangs. Every other trouble counts at once.
func TestALateCheckLeavesTheLastGoodOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var trouble error
		waits := func(ctx context.Context) error { <-ctx.Done(); return errors.Join(trouble, ctx.Err()) }
		works := func(context.Context) error { return nil }
		h := NewHealth(waits, slog.New(slog.DiscardHandler))
		check := func(what string, by func(context.Context) error, ready bool) {
			t.Helper()
			h.check = by
			if err := h.Check(t.Context()); (err == nil) != (what == "good") || h.ready() != ready {
				t.Errorf("%s: %v, ready: %v", what, err, h.ready())
			}
		}
		check("late at the start", waits, false)
		check("good", works, true)
		for range 5 { // Each takes five seconds.
			check("late", waits, true)
		}
		check("late for thirty seconds", waits, false)
		check("good", works, true)
		check("late and wrapped", func(ctx context.Context) error { return fmt.Errorf("the store: %w", waits(ctx)) }, true)
		for _, trouble = range []error{people.ErrClock, os.ErrClosed, errors.New("the disk")} {
			check("good", works, true)
			check("late with "+trouble.Error(), waits, false)
			trouble = nil
			check("late behind it", waits, false)
		}
		check("good", works, true)
	})
}

// A check that is late is no wrong clock, and the log does not say that the Cloud is not ready.
func TestTheLogTellsALateCheckFromABadOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var asked atomic.Int32
		var log bytes.Buffer
		h := NewHealth(func(ctx context.Context) error {
			switch asked.Add(1) {
			case 1:
				return nil
			case 2:
				<-ctx.Done()
				return ctx.Err()
			}
			return people.ErrClock
		}, slog.New(slog.NewTextHandler(&log, nil)))
		if err := h.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
		defer stop()
		if err := h.watch(ctx); err != nil {
			t.Error(err)
		}
		lines := strings.Split(strings.TrimSpace(log.String()), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], `"a check took too long" clock=false`) || !strings.Contains(lines[1], `"not ready" clock=true`) {
			t.Error(log.String())
		}
	})
}

func TestItEndsWhenTheClockStaysWrong(t *testing.T) {
	var asked atomic.Int32
	// The clock comes back once, so the count has to begin anew.
	r := run(t, func(context.Context) error {
		if asked.Add(1) == clockPatience {
			return nil
		}
		return errors.Join(people.ErrClock, nil)
	}, time.Millisecond)
	if err := r.end(t); !errors.Is(err, ErrClockStays) || asked.Load() != 2*clockPatience {
		t.Errorf("%v after %d checks", err, asked.Load())
	}
}

func TestAnotherTroubleDoesNotEndIt(t *testing.T) {
	var asked atomic.Int32
	r := run(t, func(context.Context) error { asked.Add(1); return errors.New("full") }, time.Millisecond)
	for end := time.Now().Add(soon); asked.Load() < 3*clockPatience && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	r.stop()
	if err := r.end(t); err != nil || asked.Load() < 3*clockPatience {
		t.Error(err, asked.Load())
	}
}

func TestTheEndLetsARequestFinish(t *testing.T) {
	inside, finish := make(chan struct{}), make(chan struct{})
	r := run(t, func(context.Context) error { return nil }, time.Hour, guard.Route{Method: "GET", Path: "/slow", Rule: guard.Open("a test"),
		Handler: func(w http.ResponseWriter, r *http.Request, _ people.Subject) {
			close(inside)
			select {
			case <-finish:
				_, _ = io.WriteString(w, "whole")
			case <-r.Context().Done():
			}
		}})
	got := make(chan string, 1)
	go func() {
		resp, err := http.Get(r.url + "/slow")
		if err != nil {
			got <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- string(b)
	}()
	<-inside
	r.stop()
	for end := time.Now().Add(soon); time.Now().Before(end); time.Sleep(time.Millisecond) {
		c, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
		if err != nil {
			break // It takes nothing new.
		}
		c.Close()
	}
	select {
	case err := <-r.ended:
		t.Fatal("it ended before the request:", err)
	default:
	}
	close(finish)
	if body := <-got; body != "whole" {
		t.Errorf("%q", body)
	}
	if err := r.end(t); err != nil {
		t.Error(err)
	}
}

// A request that does not end by itself is cut, and the server ends.
func TestTheEndCutsARequestThatStays(t *testing.T) {
	for name, stay := range map[string]guard.Handler{
		"waits for its context": func(_ http.ResponseWriter, r *http.Request, _ people.Subject) { <-r.Context().Done() },
		// Nobody reads the answer, so only the end of the connection ends the sending.
		"writes": func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
			_, _ = w.Write(make([]byte, 4<<20))
		},
	} {
		cutAfterGrace(t, name, stay)
	}
}

func cutAfterGrace(t *testing.T, name string, stay guard.Handler) {
	t.Helper()
	log := new(syncBuffer)
	l := slog.New(slog.NewTextHandler(log, nil))
	inside, left, ended := make(chan struct{}), make(chan error, 1), make(chan error, 1)
	g, err := guard.New(guard.Options{Log: l}, guard.Route{Method: "GET", Path: "/stays", Rule: guard.Open("a test"),
		Handler: func(w http.ResponseWriter, r *http.Request, who people.Subject) {
			close(inside)
			stay(w, r, who)
			left <- nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := Listen("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() {
		ended <- serve(ctx, ln, g, NewHealth(func(context.Context) error { return nil }, l), l, 20*time.Millisecond)
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "GET /stays HTTP/1.1\r\nHost: x\r\n\r\n")
	<-inside
	stop()
	for what, end := range map[string]chan error{"the server": ended, "the handler": left} {
		select {
		case err := <-end:
			if err != nil {
				t.Error(name, what, err)
			}
		case <-time.After(soon):
			t.Fatal(name, "-", what, "does not end")
		}
	}
	if !strings.Contains(log.String(), "requests were cut") {
		t.Error(name, "- the log does not say it:", log)
	}
}

// Also when it was stopped before it began, the address is free when it returns.
func TestTheListenerIsClosedAtTheEnd(t *testing.T) {
	l := slog.New(slog.DiscardHandler)
	h := NewHealth(func(context.Context) error { return nil }, l)
	g, err := guard.New(guard.Options{Log: l}, h.Routes()...)
	if err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for range 200 {
		ln, err := Listen("127.0.0.1:0", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := Run(stopped, ln, g, h, l); err != nil {
			t.Fatal(err)
		}
		if err := ln.Close(); !errors.Is(err, net.ErrClosed) {
			t.Fatal("the listener was still open:", err)
		}
	}
}

// net/http has an answer of its own for this one request.
func TestTheGuardAlsoGetsOptionsForAll(t *testing.T) {
	r := run(t, func(context.Context) error { return nil }, time.Hour)
	c, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "OPTIONS * HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	_ = c.SetReadDeadline(time.Now().Add(soon))
	if line, err := bufio.NewReader(c).ReadString('\n'); err != nil || !strings.Contains(line, "404") {
		t.Errorf("%q %v", line, err)
	}
}

func TestTheLimitsAreSet(t *testing.T) {
	s := newServer(t.Context(), http.NotFoundHandler(), slog.New(slog.DiscardHandler))
	if s.ReadHeaderTimeout != headTime || s.ReadTimeout != readTime || s.WriteTimeout != writeTime || s.IdleTimeout != idleTime || s.MaxHeaderBytes != maxHeader || s.ErrorLog == nil {
		t.Errorf("%+v", s)
	}
}

func TestALongHeadIsRefused(t *testing.T) {
	r := run(t, func(context.Context) error { return nil }, time.Hour)
	for size, want := range map[int]int{16 << 10: 200, 64 << 10: 431} {
		q, _ := http.NewRequest("GET", r.url+"/healthz", nil)
		q.Header.Set("Authorization", "Bearer "+strings.Repeat("x", size))
		resp, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%d bytes: %d", size, resp.StatusCode)
		}
	}
}

// The lines of net/http name the address of the caller.
func TestTheServersOwnLogNamesNobody(t *testing.T) {
	log := new(syncBuffer)
	s := newServer(t.Context(), http.NotFoundHandler(), slog.New(slog.NewTextHandler(log, nil)))
	s.ErrorLog.Printf("http: panic serving 192.0.2.1:1234: ada")
	if got := log.String(); got == "" || strings.Contains(got, "192") || strings.Contains(got, "ada") {
		t.Errorf("%q", got)
	}
}

func TestOnlySoManyConnectionsAreOpen(t *testing.T) {
	inner, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := limit(inner, 2)
	took := make(chan net.Conn, 3)
	ended := make(chan error, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				ended <- err
				return
			}
			took <- c
		}
	}()
	for range 3 {
		c, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	first := <-took
	second := <-took
	defer second.Close()
	select {
	case <-took:
		t.Fatal("a third connection is open")
	case <-time.After(50 * time.Millisecond):
	}
	_, _ = first.Close(), first.Close() // Only the first Close gives the place back.
	third := <-took
	defer third.Close()
	// Accept waits for a place now, and the end of the listener has to wake it.
	time.Sleep(10 * time.Millisecond)
	if err := ln.Close(); err != nil {
		t.Error(err)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	case <-time.After(soon):
		t.Fatal("Accept hangs behind Close")
	}
}

func TestTheServerHasThatLimit(t *testing.T) {
	r := run(t, func(context.Context) error { return nil }, time.Hour)
	var held []net.Conn
	for range maxOpen {
		c, err := net.Dial("tcp", strings.TrimPrefix(r.url, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		held = append(held, c)
	}
	answered := make(chan error, 1)
	go func() {
		resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(r.url + "/healthz")
		if err == nil {
			resp.Body.Close()
		}
		answered <- err
	}()
	select {
	case <-answered:
		t.Fatal("one connection too many is served")
	case <-time.After(200 * time.Millisecond):
	}
	held[0].Close()
	select {
	case err := <-answered:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(soon):
		t.Error("a free place is not used")
	}
}

// A caller that sends its head slowly loses the connection. The real time is ten seconds,
// so the test takes a shorter one.
func TestASlowHeadIsCut(t *testing.T) {
	s := newServer(t.Context(), http.NotFoundHandler(), slog.New(slog.DiscardHandler))
	s.ReadHeaderTimeout = 20 * time.Millisecond
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(ln) }()
	defer s.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n")
	_ = c.SetReadDeadline(time.Now().Add(soon))
	if _, err := io.ReadAll(bufio.NewReader(c)); err != nil {
		t.Error("the connection stays open:", err)
	}
}
