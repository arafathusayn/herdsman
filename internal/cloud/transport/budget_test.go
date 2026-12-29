package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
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

// begin sends a request and does not wait for its answer.
func (l *limited) begin() {
	l.t.Helper()
	turn, err := l.Reserve(l.t.Context(), place(), "1", "task.read")
	if err != nil {
		l.t.Fatal(err)
	}
	go func() {
		if _, err := turn.Send(l.t.Context(), id); err != nil && !errors.Is(err, ErrLimited) {
			l.t.Error(err)
		}
	}()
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

func TestTooManyRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		date := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(http.TimeFormat) }
		// fast is how far the tool's clock is ahead.
		reset := func(left string, in, fast time.Duration) map[string]string {
			return map[string]string{"X-Left": left, "X-Reset": fmt.Sprint(time.Now().Add(fast + in).Unix()), "Date": date(fast)}
		}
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
			"none left":                {429, func() map[string]string { return reset("0", 5*time.Minute, 0) }, 5 * time.Minute},
			"none left, a fast clock":  {429, func() map[string]string { return reset("0", 5*time.Minute, 2*time.Hour) }, 5 * time.Minute},
			"none left, far away":      {429, func() map[string]string { return reset("0", 100*time.Hour, 0) }, 10 * time.Minute},
			"none left, behind us":     {429, func() map[string]string { return reset("0", -time.Hour, 0) }, shortPause},
			"some left":                {429, func() map[string]string { return reset("1", 5*time.Minute, 0) }, shortPause},
			"a wrong number":           {429, func() map[string]string { return reset("-1", 5*time.Minute, 0) }, shortPause},
			"no end":                   {429, func() map[string]string { return map[string]string{"X-Left": "0", "X-Reset": "soon"} }, shortPause},
			"a wrong time":             {429, func() map[string]string { return map[string]string{"Retry-After": "-5"} }, shortPause},
			"two times":                {429, func() map[string]string { h := reset("0", 5*time.Minute, 0); h["Retry-After"] = "17"; return h }, 5 * time.Minute},
			"trouble and none left":    {503, func() map[string]string { return reset("0", 5*time.Minute, 0) }, 5 * time.Minute},
			"a year":                   {429, func() map[string]string { return map[string]string{"Retry-After": "31536000"} }, longestPause},
			"more than any number":     {429, func() map[string]string { return map[string]string{"Retry-After": "9223372036854775807"} }, longestPause},
			"trouble with a time":      {503, func() map[string]string { return map[string]string{"Retry-After": "17"} }, 17 * time.Second},
			"trouble without any time": {503, func() map[string]string { return nil }, 0},
		} {
			l := startLimited(t, Limit{Most: 5, Per: 10 * time.Minute, Left: "X-Left", Reset: "X-Reset"})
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

func TestWeCountWhatWeSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 2, Per: time.Minute}, Limit{Most: 12, Per: time.Hour, Points: true})
		l.want("first", 1, "task.update", 0)
		time.Sleep(20 * time.Second)
		l.want("second", 1, "task.update", 0)
		l.want("no requests left", 1, "task.read", 40*time.Second)
		l.want("another payer", 2, "task.read", 0)
		time.Sleep(40 * time.Second)
		l.want("too few points for this one", 1, "task.update", 59*time.Minute)
		l.want("enough for a smaller one", 1, "task.read", 0)
		l.want("the second still counts", 1, "task.read", 20*time.Second)
		time.Sleep(20 * time.Second)
		l.want("the refused ones cost nothing", 1, "task.read", 0)
		if n := l.sent.Load(); n != 5 {
			t.Errorf("%d were sent, want 5", n)
		}
	})
}

func TestTheWaitIsLongEnough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 6, Per: time.Minute, Points: true})
		for range 3 {
			l.want("a small one", 1, "task.read", 0)
			time.Sleep(10 * time.Second)
		}
		// Five of six: two of the three have to be over.
		l.want("a dear one", 1, "task.update", 40*time.Second)
		time.Sleep(40 * time.Second)
		l.want("a dear one later", 1, "task.update", 0)
	})
}

func TestAResetInMilliseconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 6, Per: time.Hour, Left: "X-Left", Reset: "X-Reset", Milliseconds: true})
		l.header = map[string]string{"X-Left": "0", "X-Reset": fmt.Sprint(time.Now().Add(90 * time.Second).UnixMilli())}
		l.want("first", 1, "task.read", 0)
		l.want("second", 1, "task.read", 90*time.Second)
	})
}

// Whatever a tool says is left, it is our own count that holds.
func TestNoAnswerChangesTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, h := range []map[string]string{
			nil, {"X-Left": "1"}, {"X-Left": "50"}, {"X-Left": "99999999999999999999"}, {"X-Left": "0"}, {"X-Left": "-1", "X-Reset": "-7"},
			{"X-Left": "9", "X-Reset": "99999999999999"}, {"X-Left": "0", "X-Reset": "1"}, {"Retry-After": "-5"}, {"Retry-After": "0"},
		} {
			l := startLimited(t, Limit{Most: 3, Per: time.Hour, Left: "X-Left", Reset: "X-Reset"})
			l.header = h
			for range 2 {
				for range 3 {
					l.want(fmt.Sprint(h), 1, "task.read", 0)
				}
				l.want(fmt.Sprint(h, ", one more"), 1, "task.read", time.Hour)
				time.Sleep(time.Hour)
			}
			// What is over is also forgotten.
			if n := len(l.budgets.each[account{"tool", "1"}].meters[0].spent); n != 3 {
				t.Errorf("%v: %d are remembered, want 3", h, n)
			}
		}
	})
}

// The tool counts a request when it gets it, which we do not see. So it counts for us until
// an hour after its end.
func TestARequestCountsFromItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 1, Per: time.Hour})
		answer := l.ask
		l.ask = roundTrip(func(r *http.Request) (*http.Response, error) {
			time.Sleep(20 * time.Second)
			return answer.RoundTrip(r)
		})
		l.begin()
		synctest.Wait()
		l.want("while it is on its way", 1, "task.read", time.Hour)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		time.Sleep(time.Hour - time.Second)
		l.want("almost an hour later", 1, "task.read", time.Second)
		time.Sleep(time.Second)
		l.want("an hour later", 1, "task.read", 0)
	})
}

// The tool handles A and then B. The answer of B is lost, and the one of A comes last and
// says that one is left.
func TestALateAnswerGivesNothingBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 2, Per: time.Hour, Left: "X-Left", Reset: "X-Reset"})
		a := make(chan http.Header)
		l.ask = roundTrip(func(r *http.Request) (*http.Response, error) {
			sentNow(r)
			return &http.Response{StatusCode: 200, Header: <-a, Body: http.NoBody}, nil
		})
		l.change = roundTrip(func(r *http.Request) (*http.Response, error) {
			sentNow(r)
			return nil, errors.New("lost")
		})
		l.begin()
		synctest.Wait()
		turn, err := l.Reserve(t.Context(), place(), "1", "task.update")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := turn.Send(t.Context(), id); !errors.Is(err, ErrUnclear) {
			t.Fatal(err)
		}
		a <- http.Header{"X-Left": {"1"}, "X-Reset": {fmt.Sprint(time.Now().Add(time.Hour).Unix())}}
		synctest.Wait()
		l.want("a third", 1, "task.read", time.Hour)
	})
}

// A reserved turn waits while its caller checks the rights. The pause that the tool wants
// meanwhile counts for it as well.
func TestAPauseStopsATurnThatWasReserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			status int
			header map[string]string
		}{
			"too many":             {429, map[string]string{"Retry-After": "60"}},
			"an answer, none left": {200, map[string]string{"X-Left": "0"}},
		} {
			l := startLimited(t, Limit{Most: 3, Per: time.Hour, Left: "X-Left", Reset: "X-Reset"})
			if c.status == 200 {
				c.header["X-Reset"] = fmt.Sprint(time.Now().Add(time.Minute).Unix())
			}
			var turns []*Turn
			for range 2 {
				turn, err := l.Reserve(t.Context(), place(), "1", "task.update")
				if err != nil {
					t.Fatal(err)
				}
				turns = append(turns, turn)
			}
			l.status, l.header = c.status, c.header
			if _, err := turns[0].Send(t.Context(), id); errors.Is(err, ErrLimited) != (c.status == 429) {
				t.Fatal(name, err)
			}
			l.status, l.header = 200, nil
			time.Sleep(10 * time.Second)
			_, err := l.Reserve(t.Context(), place(), "1", "task.read")
			if e, _ := errors.AsType[*Error](err); !errors.Is(err, ErrLimited) || time.Until(e.Until) != 50*time.Second {
				t.Errorf("%s, a new turn: %v", name, err)
			}
			_, err = turns[1].Send(t.Context(), id)
			e, _ := errors.AsType[*Error](err)
			if !errors.Is(err, ErrLimited) || !errors.Is(err, ErrNothing) || time.Until(e.Until) != 50*time.Second || e.Status != 0 || l.sent.Load() != 1 {
				t.Errorf("%s, the second turn: %v, %d were sent", name, err, l.sent.Load())
			}
			time.Sleep(50 * time.Second)
			// One of three was used.
			l.want(name+", after the pause", 1, "task.read", 0)
			l.want(name+", after the pause", 1, "task.read", 0)
			l.want(name+", after the pause", 1, "task.read", time.Hour-time.Minute)
		}
	})
}

// The body of the answer takes its time. The pause is in its head.
func TestAPauseBeginsWithTheHeadOfAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 3, Per: time.Hour, Left: "X-Left"})
		body, end := io.Pipe()
		l.ask = roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Retry-After": {"60"}}, Body: body}, nil
		})
		l.begin()
		synctest.Wait()
		l.want("another", 1, "task.read", time.Minute)
		end.Close()
		synctest.Wait()
	})
}

func TestAPauseIsNeverShortened(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		long := map[string]string{"Retry-After": "1800"}
		for _, late := range []map[string]string{{"Retry-After": "5"}, {"Retry-After": "0"}, {"X-Left": "0", "X-Reset": fmt.Sprint(time.Now().Add(time.Minute).Unix())}, {"X-Left": "9"}, nil} {
			for _, status := range []int{200, 429} {
				answers := make(chan map[string]string)
				l := startLimited(t, Limit{Most: 10, Per: time.Hour, Left: "X-Left", Reset: "X-Reset"})
				l.ask = roundTrip(func(*http.Request) (*http.Response, error) {
					h := http.Header{}
					for name, value := range <-answers {
						h.Set(name, value)
					}
					return &http.Response{StatusCode: status, Header: h, Body: http.NoBody}, nil
				})
				for range 2 {
					l.begin()
				}
				synctest.Wait()
				answers <- long
				synctest.Wait()
				answers <- late
				synctest.Wait()
				l.want(fmt.Sprint(status, late), 1, "task.read", 30*time.Minute)
			}
		}
	})
}

// The whole limit can be used, up to the last request and the last point.
func TestTheWholeLimitCanBeUsed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const requests, points = 1, 2 // which are two connections
		l := startLimited(t, Limit{Most: 6, Per: time.Minute}, Limit{Most: 14, Per: 2 * time.Minute, Points: true})
		for n := range 6 {
			l.want(fmt.Sprint("request ", n+1), requests, "task.read", 0)
			time.Sleep(time.Second)
		}
		// The first one was 6 seconds ago.
		l.want("one more request", requests, "task.read", 54*time.Second)
		time.Sleep(54*time.Second - time.Nanosecond)
		l.want("a moment too early", requests, "task.read", time.Nanosecond)
		time.Sleep(time.Nanosecond)
		l.want("in time", requests, "task.read", 0)

		for n, operation := range []string{"task.update", "task.update", "task.read", "task.read", "task.read", "task.read"} {
			l.want(fmt.Sprint("points ", n+1), points, operation, 0)
		}
		time.Sleep(time.Minute) // Now only the points are used up.
		l.want("one more point", points, "task.read", time.Minute)
		time.Sleep(time.Minute)
		l.want("points in time", points, "task.update", 0)
	})
}

// The judge knows only when the tool got a request and what it costs. Whatever happens to
// the requests, no stretch may hold more than the limit. Chance decides whether one is ever
// full, so the test above shows that it can be.
func TestNoStretchHoldsMoreThanTheLimit(t *testing.T) {
	const most, points = 6, 14
	type arrival struct {
		at   time.Time
		cost int
	}
	arrived := 0
	for seed := range uint64(60) {
		synctest.Test(t, func(t *testing.T) {
			chance := rand.New(rand.NewPCG(seed, 1))
			var mu sync.Mutex
			random := func(n int) int {
				mu.Lock()
				defer mu.Unlock()
				return chance.IntN(n)
			}
			nap := func(ctx context.Context, most time.Duration) error {
				select {
				case <-time.After(time.Duration(random(int(most)))):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			l := startLimited(t, Limit{Most: most, Per: time.Minute, Left: "X-Left", Reset: "X-Reset"}, Limit{Most: points, Per: 2 * time.Minute, Points: true})
			var got []arrival
			tool := func(cost int) roundTrip {
				return func(r *http.Request) (*http.Response, error) {
					if random(6) == 0 {
						return nil, errors.New("no connection")
					}
					sentNow(r)
					if err := nap(r.Context(), 40*time.Second); err != nil {
						return nil, err
					}
					mu.Lock()
					got = append(got, arrival{time.Now(), cost})
					mu.Unlock()
					if err := nap(r.Context(), 10*time.Second); err != nil {
						return nil, err
					}
					h := http.Header{}
					switch random(6) {
					case 0:
						return nil, errors.New("lost")
					case 1:
						h = says(random(3), time.Now().Add(time.Duration(random(90)-30)*time.Second))
					case 2:
						h = says(1000, time.Now().Add(time.Second))
					case 3:
						h.Set("Retry-After", fmt.Sprint(random(20)))
					}
					return &http.Response{StatusCode: []int{200, 200, 200, 429, 500}[random(5)], Header: h, Body: http.NoBody}, nil
				}
			}
			l.ask, l.change = tool(1), tool(5)
			var all sync.WaitGroup
			for range 8 {
				all.Go(func() {
					for range 60 {
						turn, err := l.Reserve(t.Context(), place(), "1", []string{"task.read", "task.read", "task.update"}[random(3)])
						if err != nil {
							_ = nap(t.Context(), 5*time.Second)
							continue
						}
						_ = nap(t.Context(), 3*time.Second)
						if random(5) == 0 {
							turn.Drop()
							continue
						}
						ctx, stop := context.WithTimeout(t.Context(), time.Duration(1+random(60))*time.Second)
						_, _ = turn.Send(ctx, id)
						stop()
					}
				})
			}
			all.Wait()
			arrived += len(got)
			for i, first := range got {
				requests, sum := 0, 0
				for _, a := range got[i:] {
					if a.at.Sub(first.at) < time.Minute {
						requests++
					}
					if a.at.Sub(first.at) < 2*time.Minute {
						sum += a.cost
					}
				}
				if requests > most || sum > points {
					t.Fatalf("seed %d: %d requests in a minute and %d points in two", seed, requests, sum)
				}
			}
		})
	}
	if arrived < 100 { // It is about 500.
		t.Errorf("only %d requests arrived, so this shows nothing", arrived)
	}
}

func says(left int, reset time.Time) http.Header {
	return http.Header{"X-Left": {fmt.Sprint(left)}, "X-Reset": {fmt.Sprint(reset.Unix())}, "Date": {time.Now().UTC().Format(http.TimeFormat)}}
}
