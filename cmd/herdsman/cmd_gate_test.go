package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Only the daemon's busy answer is a busy route: another refusal is a plain
// failure, although it can carry the same wire code.
func TestGateInventoryTellsABusyRoute(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state", "owner.json"), []byte(`{"owner":"daemon","epoch":"e"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code := ""
	socket := serveSocket(t, rpc.NewMux(
		rpc.Unary(daemonv1.MessageServiceName, "ListRoutes", func(context.Context, *daemonv1.ListRoutesRequest) (*daemonv1.ListRoutesResponse, error) {
			return &daemonv1.ListRoutesResponse{Routes: []*daemonv1.RouteInfo{{Route: &corev1.RouteId{Value: "alpha"}, Inbox: dir}}}, nil
		}),
		rpc.Unary(daemonv1.MessageServiceName, "GetSetup", func(context.Context, *daemonv1.GetSetupRequest) (*daemonv1.GetSetupResponse, error) {
			failure := rpc.Errorf(rpc.Unavailable, "refused")
			if err := failure.AddDetail(&corev1.Error{Code: code, Message: "refused"}); err != nil {
				return nil, err
			}
			return nil, failure
		})))
	home := filepath.Dir(socket)
	if err := os.Mkdir(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(socket, filepath.Join(home, "run", "daemon.sock")); err != nil {
		t.Fatal(err)
	}
	inv := gateInventory(dir, func(k string) string { return map[string]string{"HERDSMAN_PRIVATE_HOME": home}[k] })
	for _, c := range []struct {
		code string
		busy bool
	}{{"busy", true}, {"route_unowned", false}} {
		code = c.code
		_, err := inv.Unknown(context.Background(), nil)
		var failure *rpc.Error
		if !errors.As(err, &failure) {
			t.Fatalf("%s: %v, want the daemon's refusal", c.code, err)
		}
		if errors.Is(err, inbox.ErrRouteBusy) != c.busy {
			t.Errorf("%s: %v, want busy %v", c.code, err, c.busy)
		}
	}
}
