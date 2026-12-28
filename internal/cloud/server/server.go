// Package server runs the one HTTP server of Herdsman Cloud: its limits, its two questions
// for a host, and its end. It knows no route but those two; the guard brings the others.
package server

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
)

const (
	maxOpen   = 512
	maxHeader = 32 << 10 // A token of Google has up to 16 KiB.
	headTime  = 10 * time.Second
	readTime  = 30 * time.Second
	writeTime = 60 * time.Second
	idleTime  = 2 * time.Minute
	// grace is for requests that run when the end comes. Hosts wait 10 seconds or more.
	grace = 8 * time.Second
)

// Run serves until ctx is done, and then lets the running requests end. It gives an error
// when the server ends by itself.
func Run(ctx context.Context, ln net.Listener, g *guard.Guard, h *Health, l *slog.Logger) error {
	return serve(ctx, ln, g, h, l, grace)
}

func serve(ctx context.Context, ln net.Listener, g *guard.Guard, h *Health, l *slog.Logger, grace time.Duration) error {
	// Requests have a context of their own, so that the end of ctx does not cut them.
	base, cut := context.WithCancel(context.Background())
	defer cut() // It reaches those that are still there after the grace.
	srv := newServer(base, g, l)
	served, watched := make(chan error, 1), make(chan error, 1)
	watching, stop := context.WithCancel(ctx)
	go func() { defer close(served); served <- srv.Serve(limit(ln, maxOpen)) }()
	go func() { watched <- h.watch(watching) }()
	var err error
	select {
	case err = <-served:
		stop()
		<-watched
	case err = <-watched: // It ends without an error when ctx is done.
		stop()
	}
	ending, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if late := srv.Shutdown(ending); late != nil {
		l.Warn("requests were cut")
		err = errors.Join(err, srv.Close())
	}
	<-served // The listener is closed when it ends.
	return err
}

func newServer(base context.Context, handler http.Handler, l *slog.Logger) *http.Server {
	return &http.Server{
		Handler: handler, BaseContext: func(net.Listener) context.Context { return base },
		ReadHeaderTimeout: headTime, ReadTimeout: readTime, WriteTimeout: writeTime, IdleTimeout: idleTime, MaxHeaderBytes: maxHeader,
		DisableGeneralOptionsHandler: true, // net/http would answer OPTIONS * before the guard.
		ErrorLog:                     log.New(silent{l}, "", 0),
	}
}

// silent takes the lines of net/http, which hold the addresses of callers, and notes only
// that there was one.
type silent struct{ log *slog.Logger }

func (s silent) Write(b []byte) (int, error) {
	s.log.Warn("trouble with a connection")
	return len(b), nil
}
