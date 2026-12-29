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
