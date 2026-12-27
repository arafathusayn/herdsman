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
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// Sink takes what the tools send. A secret names the session.
type Sink interface {
	Known(secret string) bool
	Line(secret string, raw []byte) error
	Metrics(secret string, raw []byte) error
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

// Server is a receiver that listens.
type Server struct {
	srv  *http.Server
	port int
}

// Listen opens the receiver on a port of this machine and serves until Close.
// logf gets a line when a request fails inside; it never has an address of a
// session in it.
func Listen(port int, sink Sink, logf func(format string, args ...any)) (*Server, error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort(Host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	s := &Server{port: ln.Addr().(*net.TCPAddr).Port, srv: &http.Server{
		Handler:           Handler(sink, logf),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       bodyTimeout,
		WriteTimeout:      2 * bodyTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		// What net/http itself writes can quote a request.
		ErrorLog: log.New(io.Discard, "", 0),
	}}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Port is the port that it listens on.
func (s *Server) Port() int { return s.port }

// Close stops the receiver and ends its requests.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.srv.Shutdown(ctx); err == nil {
		return nil
	}
	return s.srv.Close()
}

// Handler answers /u/<secret>/line and /u/<secret>/v1/metrics.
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
	rest, ok := strings.CutPrefix(r.URL.Path, "/u/")
	secret, what, _ := strings.Cut(rest, "/")
	if !ok || !sink.Known(secret) {
		return http.StatusNotFound
	}
	var take func(string, []byte) error
	switch what {
	case "line":
		take = sink.Line
	case "v1/metrics":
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
	err := take(secret, raw)
	if _, bad := errors.AsType[*usage.BadMessageError](err); bad {
		return http.StatusBadRequest
	}
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, usage.ErrUnknown):
		return http.StatusNotFound // it ended meanwhile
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
