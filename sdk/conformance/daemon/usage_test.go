package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// The state and the reports that wait can be read by every client. The switch is
// only tried without a service, so that it changes nothing for anybody.
func TestUsageServiceConformance(t *testing.T) {
	socket := startDaemon(t)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	hc := &http.Client{Transport: transport}
	at := "http://herdsman/rpc/" + daemonv1.UsageServiceName + "/"
	for name, options := range map[string][]connect.ClientOption{"proto": nil, "json": {connect.WithProtoJSON()}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			status, err := connect.NewClient[daemonv1.UsageServiceStatusRequest, daemonv1.UsageServiceStatusResponse](hc, at+"Status", options...).
				CallUnary(ctx, connect.NewRequest(&daemonv1.UsageServiceStatusRequest{}))
			if err != nil {
				t.Fatal(err)
			}
			if status.Msg.GetSettingsDigest() == "" {
				t.Error("the status does not name its settings")
			}
			for _, o := range status.Msg.GetOrgs() {
				for _, a := range o.GetAddresses() {
					if a.GetProblem() != "" && a.GetAdvice() == "" {
						t.Errorf("%s: a problem without advice: %s", o.GetOrg(), a.GetProblem())
					}
				}
			}
			show, err := connect.NewClient[daemonv1.UsageServiceShowRequest, daemonv1.UsageServiceShowResponse](hc, at+"Show", options...).
				CallUnary(ctx, connect.NewRequest(&daemonv1.UsageServiceShowRequest{}))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range show.Msg.GetReports() {
				if !json.Valid([]byte(r.GetAttributesJson())) {
					t.Errorf("attributes: %s", r.GetAttributesJson())
				}
			}
			_, err = connect.NewClient[daemonv1.UsageServiceSetPersonalRequest, daemonv1.UsageServiceSetPersonalResponse](hc, at+"SetPersonal", options...).
				CallUnary(ctx, connect.NewRequest(&daemonv1.UsageServiceSetPersonalRequest{}))
			if code := connect.CodeOf(err); code != connect.CodeInvalidArgument && code != connect.CodePermissionDenied {
				t.Errorf("no service: %v", err)
			}
		})
	}
}
