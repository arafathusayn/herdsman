package transport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
)

// limited is a tool with a limit for requests and one for points. It answers with the
// status and headers that a test sets. Its time is the one of the test.
type limited struct {
	*Transport
	t      *testing.T
	status int
	header map[string]string
	sent   atomic.Int32
}

func startLimited(t *testing.T, limits ...Limit) *limited {
	tool := example()
	tool.Limits = limits
	l := &limited{t: t, status: 200, header: map[string]string{}}
	var err error
	if l.Transport, err = newTransport(network{}, &world{t: t}, tool); err != nil {
		t.Fatal(err)
	}
	answer := roundTrip(func(*http.Request) (*http.Response, error) {
		l.sent.Add(1)
		h := http.Header{}
		for name, value := range l.header {
			h.Set(name, value)
		}
		return &http.Response{StatusCode: l.status, Header: h, Body: http.NoBody}, nil
	})
	l.ask, l.change = answer, answer
	return l
}

// try sends one request of a connection and gives how long it has to wait, 0 for not.
func (l *limited) try(connection int, operation string) time.Duration {
	l.t.Helper()
	turn, err := l.Reserve(l.t.Context(), vaulttest.Place(connection, vault.API), fmt.Sprint(connection), operation)
	if err == nil {
		_, err = turn.Send(l.t.Context(), id)
	}
	if err == nil {
		return 0
	}
	e, ok := errors.AsType[*Error](err)
	if !ok || !errors.Is(err, ErrLimited) || !errors.Is(err, ErrNothing) || errors.Is(err, ErrUnclear) {
		l.t.Fatal(err)
	}
	return time.Until(e.Until)
}

func (l *limited) want(when string, connection int, operation string, wait time.Duration) {
	l.t.Helper()
	if got := l.try(connection, operation); got != wait {
		l.t.Errorf("%s: wait %v, want %v", when, got, wait)
	}
}

func TestEachConnectionHasItsOwnBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 2, Per: time.Minute}, Limit{Most: 12, Per: time.Hour, Points: true})
		l.want("first", 1, "task.update", 0)
		time.Sleep(20 * time.Second)
		l.want("second", 1, "task.update", 0)
		l.want("no requests left", 1, "task.read", 40*time.Second)
		l.want("another connection", 2, "task.read", 0)
		if n := l.sent.Load(); n != 3 {
			t.Errorf("%d were sent, want 3", n)
		}
		time.Sleep(40 * time.Second)
		l.want("no points left for this one", 1, "task.update", 59*time.Minute)
		l.want("points for a smaller one", 1, "task.read", 0)
		l.want("the refused one cost nothing", 1, "task.read", 0)
		time.Sleep(59 * time.Minute)
		l.want("the next hour", 1, "task.update", 0)
	})
}

func TestWhatWasNotSentIsGivenBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 1, Per: time.Minute})
		for range 3 {
			turn, err := l.Reserve(t.Context(), place(), "1", "task.read")
			if err != nil {
				t.Fatal(err)
			}
			turn.Drop()
			turn.Drop()
			if turn, err = l.Reserve(t.Context(), place(), "1", "task.read"); err != nil {
				t.Fatal(err)
			}
			if _, err := turn.Send(t.Context(), nil); !errors.Is(err, ErrNothing) {
				t.Fatal(err)
			}
		}
	})
}

func TestTheToolSaysWhatIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		names := Limit{Most: 2, Per: time.Hour, Total: "X-Total", Left: "X-Left", Reset: "X-Reset"}
		milli := names
		milli.Milliseconds = true
		for name, c := range map[string]struct {
			limit Limit
			unit  func(time.Time) int64
		}{"seconds": {names, time.Time.Unix}, "milliseconds": {milli, time.Time.UnixMilli}} {
			l := startLimited(t, c.limit)
			// The tool's clock is two hours ahead.
			tool := func() time.Time { return time.Now().Add(2 * time.Hour) }
			l.header = map[string]string{"X-Total": "50", "X-Left": "3", "X-Reset": fmt.Sprint(c.unit(tool().Add(10 * time.Minute))), "Date": tool().UTC().Format(http.TimeFormat)}
			l.want(name+", first", 1, "task.read", 0)
			l.header = nil
			for range 3 {
				l.want(name+", more than we thought", 1, "task.read", 0)
			}
			l.want(name+", none left", 1, "task.read", 10*time.Minute)
			time.Sleep(10 * time.Minute)
			for range 50 {
				l.want(name+", the new total", 1, "task.read", 0)
			}
			l.want(name+", the end of the new total", 1, "task.read", time.Hour)
			// Somebody else used the rest.
			time.Sleep(time.Hour)
			l.header = map[string]string{"X-Left": "0"}
			l.want(name+", used by others", 1, "task.read", 0)
			l.want(name+", used by others", 1, "task.read", time.Hour)
		}
	})
}

func TestWrongNumbersOfAToolDoNoHarm(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, h := range []map[string]string{
			{"X-Total": "-5", "X-Left": "-1", "X-Reset": "-7"}, {"X-Total": "0"}, {"X-Total": "many", "X-Left": "1e9", "X-Reset": "soon"}, {"X-Left": "99999999"}, {"X-Reset": "99999999999999"},
			{"Retry-After": "-5"}, {"Retry-After": "soon"},
		} {
			l := startLimited(t, Limit{Most: 3, Per: time.Hour, Total: "X-Total", Left: "X-Left", Reset: "X-Reset"})
			l.header = h
			l.want(fmt.Sprint(h), 1, "task.read", 0)
			l.header = nil
			for l.try(1, "task.read") == 0 {
				if l.sent.Load() > 4 {
					t.Fatalf("%v: no end", h)
				}
			}
			if _, said := h["X-Left"]; !said && l.sent.Load() != 3 {
				t.Errorf("%v: %d were sent, want 3", h, l.sent.Load())
			}
			if wait := l.try(1, "task.read"); wait > time.Hour {
				t.Errorf("%v: wait %v", h, wait)
			}
			time.Sleep(time.Hour)
			l.want(fmt.Sprint(h, " an hour later"), 1, "task.read", 0)
		}
	})
}

func TestTooManyRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		date := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(http.TimeFormat) }
		// A date is made when it is needed. The clock of the test has no fraction.
		for name, c := range map[string]struct {
			status int
			header func() map[string]string
			wait   time.Duration
		}{
			"seconds": {429, func() map[string]string { return map[string]string{"Retry-After": "17"} }, 17 * time.Second},
			"a date":  {429, func() map[string]string { return map[string]string{"Retry-After": date(90 * time.Second)} }, 90 * time.Second},
			"a date of a fast clock": {429, func() map[string]string {
				return map[string]string{"Retry-After": date(time.Hour), "Date": date(time.Hour - time.Minute)}
			}, time.Minute},
			"nothing":                  {429, func() map[string]string { return nil }, shortPause},
			"nothing, but none left":   {429, func() map[string]string { return map[string]string{"X-Left": "0"} }, 10 * time.Minute},
			"a year":                   {429, func() map[string]string { return map[string]string{"Retry-After": "31536000"} }, longestPause},
			"more than any number":     {429, func() map[string]string { return map[string]string{"Retry-After": "9223372036854775807"} }, longestPause},
			"trouble with a time":      {503, func() map[string]string { return map[string]string{"Retry-After": "17"} }, 17 * time.Second},
			"trouble without any time": {503, func() map[string]string { return nil }, 0},
		} {
			l := startLimited(t, Limit{Most: 5, Per: 10 * time.Minute, Left: "X-Left"})
			l.status, l.header = c.status, c.header()
			turn, err := l.Reserve(t.Context(), place(), "1", "task.update")
			if err != nil {
				t.Fatal(err)
			}
			_, err = turn.Send(t.Context(), id)
			e, _ := errors.AsType[*Error](err)
			if c.status == 429 && (!errors.Is(err, ErrNothing) || !errors.Is(err, ErrLimited) || time.Until(e.Until) != c.wait) {
				t.Errorf("%s: %v until %v", name, err, e.Until)
			}
			if c.status == 503 && !errors.Is(err, ErrUnclear) {
				t.Errorf("%s: %v", name, err)
			}
			l.status, l.header = 200, nil
			l.want(name, 1, "task.read", c.wait)
			l.want(name+", another connection", 2, "task.read", 0)
			time.Sleep(c.wait)
			l.want(name+", afterwards", 1, "task.read", 0)
		}
	})
}

func TestOpenRequestsAreLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t)
		var turns []*Turn
		reserve := func(connection int) *Turn {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			turn, err := l.Reserve(ctx, vaulttest.Place(connection, vault.API), fmt.Sprint(connection), "task.read")
			if err != nil {
				if !errors.Is(err, ErrNothing) || !errors.Is(err, context.DeadlineExceeded) {
					t.Error(err)
				}
				return nil
			}
			turns = append(turns, turn)
			return turn
		}
		for n := range openAtOnce {
			if reserve(n/openPerPayer) == nil {
				t.Fatalf("number %d was refused", n)
			}
		}
		if reserve(0) != nil || reserve(100) != nil {
			t.Error("one more was open than allowed")
		}
		turns[0].Drop()
		if reserve(1) != nil {
			t.Error("a connection had one more open than allowed")
		}
		if reserve(100) == nil || reserve(101) != nil {
			t.Error("a free place was not given once")
		}
		for _, turn := range turns {
			turn.Drop()
		}
		for name, c := range l.budgets.each {
			if c.users != 0 || len(c.slots) != 0 || len(l.budgets.all) != 0 {
				t.Errorf("%q still has %d users", name, c.users)
			}
		}
	})
}

// What was taken and has no answer yet is not in the number that the tool gives with
// another answer.
func TestOpenRequestsCountAgainstWhatIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 10, Per: time.Hour, Left: "X-Left"})
		var open []*Turn
		for range 2 {
			turn, err := l.Reserve(t.Context(), place(), "1", "task.read")
			if err != nil {
				t.Fatal(err)
			}
			open = append(open, turn)
		}
		l.header = map[string]string{"X-Left": "3"}
		l.want("one answer", 1, "task.read", 0)
		l.header = nil
		l.want("the last free one", 1, "task.read", 0)
		l.want("the others are taken", 1, "task.read", time.Hour)
		for _, turn := range open {
			turn.Drop()
		}
	})
}

func TestOldBudgetsAreDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 1, Per: time.Minute})
		held, err := l.Reserve(t.Context(), vaulttest.Place(0, vault.API), "0", "task.read")
		if err != nil {
			t.Fatal(err)
		}
		for n := range manyBudgets + 10 {
			l.want("first", n+1, "task.read", 0)
		}
		l.want("a budget in use is kept", 1, "task.read", time.Minute)
		time.Sleep(time.Minute)
		l.want("later", 5000, "task.read", 0)
		if n := len(l.budgets.each); n != 2 {
			t.Errorf("%d budgets are kept, want the open one and the new one", n)
		}
		held.Drop()
	})
}
