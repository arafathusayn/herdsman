package daemon

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func rpcWriteError(w http.ResponseWriter, r *http.Request) {
	rpc.WriteError(w, rpcFailure(r.Context(), Errf("busy", "closed")))
}

func TestMessagePauseNormal(t *testing.T) {
	e := &MessageEnv{Ctx: context.Background()}
	if !e.pause(0) {
		t.Fatal("pause with active context did not end normally")
	}
}

func TestWaitCanceledBranches(t *testing.T) {
	t.Run("before run", func(t *testing.T) {
		ph := fakeDaemon(t, func(*http.ServeMux) {})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		nowCalls := 0
		e := &MessageEnv{Ctx: ctx, Now: func() time.Time { nowCalls++; return time.Now() }}
		out, errOut, code := runFake(t, e, partyEnv(ph), 10*time.Second, "wait")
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
		out, errOut, code := runFake(t, &MessageEnv{Ctx: ctx}, partyEnv(ph), 10*time.Second, "wait", "--deadline", "30")
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("canceled during events: code=%d out=%q stderr=%q", code, out, errOut)
		}
	})
	t.Run("in pause", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var attempted atomic.Bool
		ph := fakeDaemon(t, func(m *http.ServeMux) {
			m.HandleFunc(fakePath("Wait"), func(w http.ResponseWriter, r *http.Request) {
				attempted.Store(true)
				rpcWriteError(w, r)
			})
		})
		e := &MessageEnv{Ctx: ctx, Now: func() time.Time {
			if attempted.Load() {
				cancel()
			}
			return time.Now()
		}}
		env := partyEnv(ph)
		env["HEALTH_GRACE"] = "1h"
		out, errOut, code := runFake(t, e, env, 10*time.Second, "wait", "--deadline", "30")
		if code != 0 || out != "" || errOut != "" {
			t.Fatalf("canceled in pause: code=%d out=%q stderr=%q", code, out, errOut)
		}
	})
}
