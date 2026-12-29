package daemon

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// A sign-in that is not under way changes nothing. Logout is not called: against a daemon
// of somebody it would sign them out. Nor is WhoAmI, which would ask their Cloud.
func TestCloudLinkServiceConformance(t *testing.T) {
	socket := startDaemon(t)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	at := "http://herdsman/rpc/" + daemonv1beta1.CloudLinkServiceName + "/"
	for name, options := range map[string][]connect.ClientOption{"proto": nil, "json": {connect.WithProtoJSON()}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			_, err := connect.NewClient[daemonv1beta1.FinishLoginRequest, daemonv1beta1.FinishLoginResponse](&http.Client{Transport: transport}, at+"FinishLogin", options...).
				CallUnary(ctx, connect.NewRequest(&daemonv1beta1.FinishLoginRequest{Attempt: "unknown"}))
			// Through herdsman web nobody signs in at all.
			if code := connect.CodeOf(err); code != connect.CodeAborted && code != connect.CodePermissionDenied {
				t.Errorf("an unknown sign-in: %v", err)
			}
		})
	}
}
