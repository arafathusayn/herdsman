package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// ErrClockStays says that the clock of the machine has been wrong for so long that only a
// new process can know the time again.
var ErrClockStays = errors.New("the clock of this machine jumped and has not come back; start Herdsman Cloud again when the clock is right")

const (
	checkEvery = 10 * time.Second
	checkTime  = 5 * time.Second
	// clockPatience is how many checks in a row may find a wrong clock: about five minutes.
	clockPatience = 30
)

// Health asks again and again whether the Cloud can work.
type Health struct {
	check func(context.Context) error
	log   *slog.Logger
	every time.Duration
	// good is when the last check that found nothing wrong ended, or nil after a bad one. One
	// that only took too long was neither.
	good     atomic.Pointer[time.Time]
	badClock int
}

// NewHealth makes a Health. The check gives nil when everything that a request needs works.
func NewHealth(check func(context.Context) error, log *slog.Logger) *Health {
	return &Health{check: check, log: log, every: checkEvery}
}

// Check asks once. Run does it from then on, and nobody else may.
func (h *Health) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	err := h.check(ctx)
	if onlyLate(err) {
		// Somebody else had the store for a while. If that goes on, the last good check gets old.
		h.badClock = 0
		return err
	}
	if errors.Is(err, people.ErrClock) {
		h.badClock++
	} else {
		h.badClock = 0
	}
	if err != nil {
		h.good.Store(nil)
		return err
	}
	now := time.Now()
	h.good.Store(&now)
	return nil
}

// onlyLate reports an error in which nothing but the time is wrong.
func onlyLate(err error) bool {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		all := e.Unwrap()
		return len(all) > 0 && !slices.ContainsFunc(all, func(err error) bool { return !onlyLate(err) })
	case interface{ Unwrap() error }:
		return onlyLate(e.Unwrap())
	}
	return err == context.DeadlineExceeded
}

// watch asks until ctx is done, or until the clock has been wrong for too long.
func (h *Health) watch(ctx context.Context) error {
	tick := time.NewTicker(h.every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		err := h.Check(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			what := "not ready"
			if h.ready() {
				what = "a check took too long"
			}
			h.log.Warn(what, "clock", errors.Is(err, people.ErrClock))
		}
		if h.badClock >= clockPatience {
			return ErrClockStays
		}
	}
}

// ready is false too when a check hangs and the last good one is old.
func (h *Health) ready() bool {
	good := h.good.Load()
	return good != nil && time.Since(*good) < 3*h.every
}

// Routes are the two questions of a host. Their answers say yes or no and nothing else.
func (h *Health) Routes() []guard.Route {
	return []guard.Route{
		{Method: http.MethodGet, Path: "/healthz", Rule: guard.Open("a host asks whether the process answers"), Handler: say(func() bool { return true })},
		{Method: http.MethodGet, Path: "/readyz", Rule: guard.Open("a host asks whether to send requests here"), Handler: say(h.ready)},
	}
}

func say(yes func() bool) guard.Handler {
	return func(w http.ResponseWriter, _ *http.Request, _ people.Subject) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if yes() {
			_, _ = io.WriteString(w, "ok\n")
			return
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(checkEvery.Seconds())))
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "no\n")
	}
}
