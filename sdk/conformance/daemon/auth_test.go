package daemon

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// Without a sign-in set up, a daemon says that nobody is signed in and starts
// nothing. Logout is not called: against a daemon of somebody it would sign them
// out.
func TestAuthServiceConformance(t *testing.T) {
	socket := startDaemon(t)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	hc := &http.Client{Transport: transport}
	at := "http://herdsman/rpc/" + daemonv1.AuthServiceName + "/"
	for name, options := range map[string][]connect.ClientOption{"proto": nil, "json": {connect.WithProtoJSON()}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			status, err := connect.NewClient[daemonv1.AuthServiceStatusRequest, daemonv1.AuthServiceStatusResponse](hc, at+"Status", options...).
				CallUnary(ctx, connect.NewRequest(&daemonv1.AuthServiceStatusRequest{}))
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range status.Msg.GetSignIns() {
				switch s.GetState() {
				case "signed_in", "ended", "not_set_up":
				case "signed_out":
					if s.GetEmail() != "" {
						t.Error("nobody has an email")
					}
				default:
					t.Errorf("state %q", s.GetState())
				}
			}
			_, err = connect.NewClient[daemonv1.AuthServiceFinishLoginRequest, daemonv1.AuthServiceFinishLoginResponse](hc, at+"FinishLogin", options...).
				CallUnary(ctx, connect.NewRequest(&daemonv1.AuthServiceFinishLoginRequest{Attempt: "unknown"}))
			// Through herdsman web nobody signs in at all.
			if code := connect.CodeOf(err); code != connect.CodeAborted && code != connect.CodePermissionDenied {
				t.Errorf("an unknown sign-in: %v", err)
			}
		})
	}
}
