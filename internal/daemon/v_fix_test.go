package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func rpcWriteError(w http.ResponseWriter, r *http.Request) {
	rpc.WriteError(w, rpcFailure(r.Context(), Errf("busy", "closed")))
}

func TestV1MessagePauseNormal(t *testing.T) {
	e := &MessageEnv{Ctx: context.Background()}
	if !e.pause(0) {
		t.Fatal("pause with active context did not end normally")
	}
}

func TestV1WaitCanceledBranches(t *testing.T) {
	t.Run("before run", func(t *testing.T) {
		ph := fakeDaemon(t, func(*http.ServeMux) {})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		nowCalls := 0
		e := &MessageEnv{Ctx: ctx, Now: func() time.Time { nowCalls++; return time.Now() }}
		out, errOut, code := runFake(t, e, partyEnv(ph), 5*time.Second, "wait")
		if code != 0 || out != "" || errOut != "" || nowCalls != 1 {
			t.Fatalf("canceled before run: code=%d out=%q stderr=%q now=%d", code, out, errOut, nowCalls)
		}
	})
	t.Run("during events", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		ph := fakeDaemon(t, func(m *http.ServeMux) {
			m.HandleFunc(fakePath("Wait"), func(w http.ResponseWriter, r *http.Request) {
				cancel()
				rpcWriteError(w, r)
			})
		})
		out, errOut, code := runFake(t, &MessageEnv{Ctx: ctx}, partyEnv(ph), 5*time.Second, "wait", "--deadline", "30")
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("canceled during events: code=%d out=%q stderr=%q", code, out, errOut)
		}
	})
	t.Run("in pause", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		attempted := false
		ph := fakeDaemon(t, func(m *http.ServeMux) {
			m.HandleFunc(fakePath("Wait"), func(w http.ResponseWriter, r *http.Request) {
				attempted = true
				rpcWriteError(w, r)
			})
		})
		e := &MessageEnv{Ctx: ctx, Now: func() time.Time {
			if attempted {
				cancel()
			}
			return time.Now()
		}}
		env := partyEnv(ph)
		env["HEALTH_GRACE"] = "1h"
		out, errOut, code := runFake(t, e, env, 5*time.Second, "wait", "--deadline", "30")
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("canceled in pause: code=%d out=%q stderr=%q", code, out, errOut)
		}
	})
}
