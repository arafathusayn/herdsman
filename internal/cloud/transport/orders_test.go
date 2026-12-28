package transport

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
)

// orders gives every order of the numbers below n.
func orders(n int) [][]int {
	if n == 0 {
		return [][]int{nil}
	}
	var all [][]int
	for _, short := range orders(n - 1) {
		for at := range n {
			order := append(append(append([]int{}, short[:at]...), n-1), short[at:]...)
			all = append(all, order)
		}
	}
	return all
}

// held is a tool that has handled its requests, and whose answers are still on their way.
type held struct {
	*limited
	answers []chan http.Header
	// away counts those without an answer, which hold a place.
	away int
}

func (h *held) reserve() (*Turn, error) {
	return h.Reserve(h.t.Context(), place(), "1", "task.read")
}

// leave sends one request, whose answer comes when the test says so.
func (h *held) leave() {
	h.t.Helper()
	turn, err := h.reserve()
	if err != nil {
		h.t.Fatal(err)
	}
	answer := make(chan http.Header)
	h.answers = append(h.answers, answer)
	h.away++
	vars := map[string]string{"id": fmt.Sprint(len(h.answers) - 1)}
	go func() {
		if _, err := turn.Send(h.t.Context(), vars); err != nil {
			h.t.Error(err)
		}
	}()
	synctest.Wait()
}

func startHeld(t *testing.T, limit Limit) *held {
	h := &held{limited: startLimited(t, limit)}
	h.ask = roundTrip(func(r *http.Request) (*http.Response, error) {
		var n int
		if _, err := fmt.Sscanf(r.URL.Path, "/api/task/%d", &n); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: 200, Header: <-h.answers[n], Body: http.NoBody}, nil
	})
	return h
}

func (h *held) arrive(n int, header http.Header) {
	h.answers[n] <- header
	h.away--
	synctest.Wait()
}

// free counts how many requests could leave now, and gives them back.
func (h *held) free() int {
	h.t.Helper()
	var turns []*Turn
	// Above that number, the next one would wait for a place.
	for len(turns) < openPerPayer-h.away {
		turn, err := h.reserve()
		if errors.Is(err, ErrLimited) {
			break
		}
		if err != nil {
			h.t.Fatal(err)
		}
		turns = append(turns, turn)
	}
	for _, turn := range turns {
		turn.Drop()
	}
	return len(turns)
}

func says(left int, reset time.Time) http.Header {
	return http.Header{"X-Left": {fmt.Sprint(left)}, "X-Reset": {fmt.Sprint(reset.Unix())}, "Date": {time.Now().UTC().Format(http.TimeFormat)}}
}

var told = Limit{Most: 4, Per: time.Hour, Left: "X-Left", Reset: "X-Reset"}

// The tool handles three requests one after the other, and somebody else has used some of
// the allowance. In whatever order the answers come, no more may leave than are left.
func TestAnswersInAnyOrderGiveNothingBack(t *testing.T) {
	for _, spent := range []int{0, 1} {
		for _, reset := range []bool{true, false} {
			for _, order := range orders(3) {
				synctest.Test(t, func(t *testing.T) {
					h := startHeld(t, told)
					end := time.Now().Add(time.Hour)
					for range 3 {
						h.leave()
					}
					for _, n := range order {
						answer := says(4-spent-1-n, end)
						if !reset {
							answer.Del("X-Reset")
						}
						h.arrive(n, answer)
						if free := h.free(); free > 1-spent && n == 2 {
							t.Errorf("spent %d, reset %v, order %v: %d are free after answer %d", spent, reset, order, free, n)
						}
					}
					if free := h.free(); free != 1-spent {
						t.Errorf("spent %d, reset %v, order %v: %d are free, want %d", spent, reset, order, free, 1-spent)
					}
				})
			}
		}
	}
}

// Two requests were handled before the tool began a new stretch, and two after that.
func TestAnswersAcrossAReset(t *testing.T) {
	for _, order := range orders(4) {
		synctest.Test(t, func(t *testing.T) {
			h := startHeld(t, told)
			first := time.Now().Add(time.Hour)
			h.leave()
			h.leave()
			// Others have used the rest of the first stretch.
			answers := []http.Header{says(1, first), says(0, first)}
			time.Sleep(time.Hour)
			second := time.Now().Add(time.Hour)
			h.leave()
			h.leave()
			answers = append(answers, says(3, second), says(2, second))
			for _, n := range order {
				h.arrive(n, answers[n])
			}
			if free := h.free(); free != 2 {
				t.Errorf("order %v: %d are free, want 2", order, free)
			}
			time.Sleep(time.Hour)
			if free := h.free(); free != 4 {
				t.Errorf("order %v: %d are free in the next stretch, want 4", order, free)
			}
		})
	}
}

// The answer comes when our clock has already begun a new stretch. It says nothing about
// that one, and only its own request is counted, to be safe.
func TestAnAnswerFromBeforeTheNewStretch(t *testing.T) {
	for _, named := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h := startHeld(t, told)
			end := time.Now().Add(time.Hour)
			h.leave()
			h.leave()
			answers := []http.Header{says(1, end), says(0, end)}
			if !named {
				answers[0].Del("X-Reset")
				answers[1].Del("X-Reset")
			}
			h.arrive(0, answers[0])
			time.Sleep(time.Hour)
			if free := h.free(); free != 3 {
				t.Errorf("reset %v: %d are free in the new stretch, want 3", named, free)
			}
			h.arrive(1, answers[1])
			if free := h.free(); free != 3 {
				t.Errorf("reset %v: %d are free after the late answer, want 3", named, free)
			}
		})
	}
}

// An end that has passed by the tool's own clock is no reason to begin again.
func TestAnEndThatIsBehindUs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := startHeld(t, told)
		h.leave()
		h.arrive(0, says(0, time.Now().Add(-time.Minute)))
		if free := h.free(); free != 0 {
			t.Errorf("%d are free, want 0", free)
		}
	})
}

// In each stretch, the first word of the tool replaces our own count, also upwards.
func TestTheToolKnowsBetterInEachStretch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 4, Per: time.Hour, Left: "X-Left"})
		answer := l.ask
		for range 2 {
			l.ask = roundTrip(func(r *http.Request) (*http.Response, error) {
				sentNow(r)
				return nil, errors.New("lost")
			})
			for range 2 {
				turn, err := l.Reserve(t.Context(), place(), "1", "task.read")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := turn.Send(t.Context(), id); err == nil {
					t.Fatal("it was not lost")
				}
			}
			// The tool never saw those two.
			l.ask, l.header = answer, map[string]string{"X-Left": "3"}
			l.want("the first answer", 1, "task.read", 0)
			if free := (&held{limited: l}).free(); free != 3 {
				t.Errorf("%d are free, want 3", free)
			}
			time.Sleep(time.Hour)
		}
	})
}

// A request whose answer never came may have been counted.
func TestALostRequestStaysCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 2, Per: time.Hour})
		answer := l.ask
		l.ask = roundTrip(func(r *http.Request) (*http.Response, error) {
			sentNow(r)
			return nil, errors.New("lost")
		})
		turn, err := l.Reserve(t.Context(), place(), "1", "task.read")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := turn.Send(t.Context(), id); !errors.Is(err, ErrNothing) || errors.Is(err, ErrLimited) {
			t.Error(err)
		}
		l.ask = answer
		l.want("the second", 1, "task.read", 0)
		l.want("the third", 1, "task.read", time.Hour)
	})
}

// A reserved turn waits while its caller checks the rights. The pause that the tool wants
// meanwhile counts for it as well.
func TestAPauseStopsATurnThatWasReserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 3, Per: time.Hour})
		var turns []*Turn
		for range 2 {
			turn, err := l.Reserve(t.Context(), place(), "1", "task.update")
			if err != nil {
				t.Fatal(err)
			}
			turns = append(turns, turn)
		}
		l.status, l.header = 429, map[string]string{"Retry-After": "60"}
		if _, err := turns[0].Send(t.Context(), id); !errors.Is(err, ErrLimited) {
			t.Fatal(err)
		}
		l.status, l.header = 200, nil
		time.Sleep(10 * time.Second)
		if _, err := l.Reserve(t.Context(), place(), "1", "task.update"); !errors.Is(err, ErrLimited) {
			t.Error("a new turn in the pause:", err)
		}
		_, err := turns[1].Send(t.Context(), id)
		e, _ := errors.AsType[*Error](err)
		if !errors.Is(err, ErrLimited) || !errors.Is(err, ErrNothing) || time.Until(e.Until) != 50*time.Second || e.Status != 0 {
			t.Errorf("the second turn: %v", err)
		}
		if n := l.sent.Load(); n != 1 {
			t.Errorf("%d were sent, want 1", n)
		}
		time.Sleep(50 * time.Second)
		// One of three was used.
		l.want("after the pause", 1, "task.read", 0)
		l.want("after the pause", 1, "task.read", 0)
		l.want("after the pause", 1, "task.read", time.Hour-time.Minute)
	})
}

func TestConnectionsCanShareOneAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLimited(t, Limit{Most: 2, Per: time.Hour})
		send := func(connection int, payer string) error {
			turn, err := l.Reserve(t.Context(), vaulttest.Place(connection, vault.API), payer, "task.read")
			if err == nil {
				_, err = turn.Send(t.Context(), id)
			}
			return err
		}
		for n := range 2 {
			if err := send(n, "person"); err != nil {
				t.Error(err)
			}
		}
		if err := send(3, "person"); !errors.Is(err, ErrLimited) {
			t.Error("a third connection of the same person:", err)
		}
		if err := send(3, "another"); err != nil {
			t.Error("another person:", err)
		}
		if err := send(3, ""); !errors.Is(err, ErrNothing) || errors.Is(err, ErrLimited) || l.sent.Load() != 3 {
			t.Error("nobody to pay:", err)
		}
	})
}

func TestToolsDoNotShareAnAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		one, two := example(), example()
		one.Name, two.Name = "a", "a b"
		one.Limits, two.Limits = []Limit{{Most: 1, Per: time.Hour}}, []Limit{{Most: 1, Per: time.Hour}}
		transport, err := newTransport(network{}, &world{t: t}, one, two)
		if err != nil {
			t.Fatal(err)
		}
		// With a space between them, both pairs are the same words.
		for _, a := range []account{{"a", "b c"}, {"a b", "c"}, {"a", "c"}} {
			p := place()
			p.Tool = a.tool
			if _, err := transport.Reserve(t.Context(), p, a.payer, "task.read"); err != nil {
				t.Errorf("%v: %v", a, err)
			}
		}
	})
}

// The one who built a manifest still has its maps. A change of them would not be checked.
func TestAManifestIsCopied(t *testing.T) {
	build := func() (Tool, map[string]any) {
		tool := example()
		body := map[string]any{"list": []any{map[string]any{"name": Var("name")}}}
		tool.Operations["task.update"] = Operation{Method: "PUT", Changes: true, Path: "/api/task/{id}", Query: map[string]any{"a": "b"}, Body: body,
			Vars: map[string]Spec{"id": {Most: 20}, "name": {Most: 20}}, Points: 1}
		tool.Limits = []Limit{{Most: 5, Per: time.Hour}}
		return tool, body
	}
	for name, change := range map[string]func(Tool, map[string]any){
		"an operation": func(m Tool, _ map[string]any) { m.Operations["task.update"] = Operation{Method: "GET", Path: "/other"} },
		"no operation": func(m Tool, _ map[string]any) { delete(m.Operations, "task.update") },
		"a list":       func(_ Tool, body map[string]any) { body["list"].([]any)[0] = "other" },
		"an object":    func(_ Tool, body map[string]any) { body["list"].([]any)[0].(map[string]any)["name"] = "other" },
		"the query":    func(m Tool, _ map[string]any) { m.Operations["task.update"].Query["a"] = "other" },
		"a variable":   func(m Tool, _ map[string]any) { m.Operations["task.update"].Vars["id"] = Spec{Kind: Wholes, Most: 1} },
		"a limit":      func(m Tool, _ map[string]any) { m.Limits[0].Most = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			tool, body := build()
			var got string
			w := start(t, tool, func(_ http.ResponseWriter, r *http.Request) { got = r.Method + " " + r.RequestURI + " " + read(r) })
			change(tool, body)
			if limit := w.transport.tools["tool"].Limits[0].Most; limit != 5 {
				t.Error("the limit is", limit)
			}
			if _, err := w.send("task.update", map[string]string{"id": "T1", "name": "n"}); err != nil || got != `PUT /api/task/T1?a=b {"list":[{"name":"n"}]}` {
				t.Errorf("sent %q, %v", got, err)
			}
		})
	}
}

type slowKeys struct{ values []any }

func (s *slowKeys) Open(ctx context.Context, _ vault.Place) (secret.Text, error) {
	s.values = append(s.values, ctx.Value(slowKeys{}.name()))
	<-ctx.Done()
	return secret.Text{}, ctx.Err()
}

type contextName struct{}

func (slowKeys) name() any { return contextName{} }

// A caller without a limit of its own cannot hold a place for ever, neither with a key that
// does not come nor by waiting for a place.
func TestWaitingHasAnEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := new(slowKeys)
		transport, err := newTransport(network{}, keys, example())
		if err != nil {
			t.Fatal(err)
		}
		// The store finds the transaction of the caller in the context.
		ctx := context.WithValue(context.Background(), contextName{}, "transaction")
		var turns []*Turn
		for range openPerPayer {
			turn, err := transport.Reserve(ctx, place(), "1", "task.update")
			if err != nil {
				t.Fatal(err)
			}
			turns = append(turns, turn)
		}
		// Its end must not free a place for the one that waits.
		other, err := transport.Reserve(ctx, place(), "2", "task.update")
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		done := make(chan error, 4)
		go func() {
			_, err := transport.Reserve(ctx, place(), "1", "task.update")
			done <- err
		}()
		go func() {
			_, err := other.Send(ctx, id)
			done <- err
		}()
		go func() {
			// Without the limits, both would wait for ever, and this ends the test.
			time.Sleep(time.Hour)
			done <- errors.New("no end")
			done <- errors.New("no end")
		}()
		for range 2 {
			if err := <-done; time.Since(begin) != timeLimit || !errors.Is(err, ErrNothing) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("after %v: %v", time.Since(begin), err)
			}
		}
		if len(keys.values) != 1 || keys.values[0] != "transaction" {
			t.Error("the vault did not get the context of the caller:", keys.values)
		}
		for _, turn := range turns {
			turn.Drop()
		}
		time.Sleep(time.Hour)
	})
}

func TestTheNetworkKnowsOnePortOnly(t *testing.T) {
	n := network{lookup: publicNetwork().lookup, connect: publicNetwork().connect}
	for _, address := range []string{"example.com:80", "example.com:8443", "example.com:https", "example.com:"} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // Nothing leaves, also when the port is not checked.
		if _, err := n.dial(ctx, "tcp", address); !errors.Is(err, errNotPublic) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

func TestLongNumbersAreRead(t *testing.T) {
	h := http.Header{"N": {fmt.Sprint(int64(math.MaxInt64))}}
	// An int is too short for milliseconds on some computers.
	var n int64
	var ok bool
	if n, ok = number(h, "N"); !ok || n != math.MaxInt64 {
		t.Error(n, ok)
	}
}
