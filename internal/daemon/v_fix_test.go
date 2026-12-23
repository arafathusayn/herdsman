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
		_, errOut, code := runFake(t, &MessageEnv{Ctx: ctx}, partyEnv(ph), 5*time.Second, "wait")
		if code != 0 || errOut != "" {
			t.Fatalf("canceled before run: code=%d stderr=%q", code, errOut)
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
		_, errOut, code := runFake(t, &MessageEnv{Ctx: ctx}, partyEnv(ph), 5*time.Second, "wait", "--deadline", "30")
		if code != 0 || errOut != "" {
			t.Fatalf("canceled during events: code=%d stderr=%q", code, errOut)
		}
	})
	t.Run("in pause", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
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
		_, errOut, code := runFake(t, e, env, 5*time.Second, "wait", "--deadline", "30")
		if code != 0 || errOut != "" {
			t.Fatalf("canceled in pause: code=%d stderr=%q", code, errOut)
		}
	})
}
