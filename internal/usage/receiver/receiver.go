// Package receiver is the address on this machine that the agents' tools send
// their numbers to. It checks each request and hands its body to a Sink.
package receiver

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// Sink takes what the tools send. It gets no secret, only the name of the session.
type Sink interface {
	Known(session usage.SessionKey) bool
	Line(session usage.SessionKey, raw []byte) error
	Metrics(session usage.SessionKey, raw []byte) error
}

const (
	// MaxBody is the most bytes of a request, after it is unpacked too.
	MaxBody = 4 << 20
	// parallelBodies bounds the memory that requests take together.
	parallelBodies = 4
	bodyTimeout    = 15 * time.Second
)

// Host is the only address that the receiver listens on.
const Host = "127.0.0.1"

// The paths are the same for all sessions. The header has the secret of one. It
// is not in the address, because tools show and log addresses.
const (
	LinePath      = "/line"
	MetricsPath   = "/v1/metrics"
	SessionHeader = "X-Herdsman-Session"
)

// Server is a receiver that listens.
type Server struct {
	ln      net.Listener
	srv     *http.Server
	port    int
	cancel  context.CancelFunc
	working sync.WaitGroup // the requests that are being answered

	mu     sync.Mutex
	closed bool // no request is answered any more
}

// enter counts a request in, unless the receiver is closing.
func (s *Server) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.working.Add(1)
	}
	return !s.closed
}

// Listen opens the receiver on a port of this machine and serves until Close.
// logf gets a line when a request fails inside; it never has the secret of a
// session in it.
func Listen(port int, sink Sink, logf func(format string, args ...any)) (*Server, error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort(Host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ln: ln, port: ln.Addr().(*net.TCPAddr).Port, cancel: cancel}
	answer := Handler(sink, logf)
	s.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.enter() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			defer s.working.Done()
			answer.ServeHTTP(w, r)
		}),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       bodyTimeout,
		WriteTimeout:      2 * bodyTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		// What net/http itself writes can quote a request.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Port is the port that it listens on.
func (s *Server) Port() int { return s.port }

// Close stops the receiver and ends its requests. None is being answered when it
// returns.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := s.srv.Shutdown(ctx)
	_ = s.ln.Close() // Shutdown leaves it open when Serve has not begun yet.
	s.cancel()
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	if err != nil {
		err = s.srv.Close() // The requests that are left lose their connections.
	}
	s.working.Wait()
	return err
}

// Handler answers LinePath and MetricsPath.
func Handler(sink Sink, logf func(format string, args ...any)) http.Handler {
	bodies := make(chan struct{}, parallelBodies)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				logf("usage receiver: a request failed inside")
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		status := answer(sink, bodies, logf, w, r)
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
			return
		}
		if status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", http.MethodPost)
		}
		w.WriteHeader(status)
	})
}

func answer(sink Sink, bodies chan struct{}, logf func(format string, args ...any), w http.ResponseWriter, r *http.Request) int {
	// Only a web page has an origin, and no page has business here.
	if len(r.Header.Values("Origin")) > 0 {
		return http.StatusForbidden
	}
	secrets := r.Header.Values(SessionHeader)
	if len(secrets) != 1 {
		return http.StatusNotFound
	}
	session := usage.KeyOf(secrets[0])
	if !sink.Known(session) {
		return http.StatusNotFound
	}
	var take func(usage.SessionKey, []byte) error
	switch r.URL.Path {
	case LinePath:
		take = sink.Line
	case MetricsPath:
		take = sink.Metrics
		if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
			return http.StatusUnsupportedMediaType
		}
	default:
		return http.StatusNotFound
	}
	if r.Method != http.MethodPost {
		return http.StatusMethodNotAllowed
	}
	select {
	case bodies <- struct{}{}:
		defer func() { <-bodies }()
	case <-r.Context().Done():
		return http.StatusServiceUnavailable
	case <-time.After(bodyTimeout):
		return http.StatusServiceUnavailable
	}
	raw, status := body(w, r)
	if status != http.StatusOK {
		return status
	}
	err := take(session, raw)
	if _, bad := errors.AsType[*usage.BadMessageError](err); bad {
		return http.StatusBadRequest
	}
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, usage.ErrUnknown):
		return http.StatusNotFound // it ended meanwhile
	case errors.Is(err, usage.ErrWaiting):
		return http.StatusServiceUnavailable // Each tool would write a line of the log every few seconds.
	}
	logf("usage receiver: %v", err)
	return http.StatusServiceUnavailable
}

func body(w http.ResponseWriter, r *http.Request) ([]byte, int) {
	var in io.Reader = http.MaxBytesReader(w, r.Body, MaxBody)
	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		unpacked, err := gzip.NewReader(in)
		if err != nil {
			return nil, readStatus(err)
		}
		in = unpacked
	default:
		return nil, http.StatusUnsupportedMediaType
	}
	raw, err := io.ReadAll(io.LimitReader(in, MaxBody+1))
	switch {
	case err != nil:
		return nil, readStatus(err)
	case len(raw) > MaxBody:
		return nil, http.StatusRequestEntityTooLarge
	}
	return raw, http.StatusOK
}

func readStatus(err error) int {
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}
