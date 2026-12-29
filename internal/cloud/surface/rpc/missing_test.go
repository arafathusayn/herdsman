package rpc_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
)

// A caller has to tell a Cloud without a call from a proxy that says something.
func TestACallThatThisCloudDoesNotHave(t *testing.T) {
	s := full(t)
	const unimplemented, plain = `"code":"unimplemented"`, "not found, or not yours\n"
	const prefix = "/rpc/herdsman.cloud."
	for _, x := range []struct{ method, path, want string }{
		{"POST", prefix + "v1beta1.SessionService/Fly", unimplemented},
		{"POST", prefix + "v1beta1.KiteService/Fly", unimplemented},
		{"POST", prefix + "v1.SessionService/WhoAmI", unimplemented},
		{"POST", prefix + "v27alpha3.SessionService/WhoAmI", unimplemented},
		{"POST", prefix + "v1beta1.SessionService/WhoAmI/", plain},
		{"POST", prefix + "v1beta1.SessionService/", plain},
		{"POST", prefix + "v1beta1.SessionService", plain},
		{"POST", prefix + "v1beta1.SessionService/fly", plain},
		{"POST", prefix + "v1beta1.SessionService/Fly%41", plain},
		{"POST", prefix + "v1beta1.SessionService%2FFly", plain},
		{"POST", prefix + "v1beta1.kites.KiteService/Fly", plain},
		{"POST", prefix + "v1gamma1.SessionService/WhoAmI", plain},
		{"POST", prefix + "SessionService/WhoAmI", plain},
		{"POST", "/rpc/herdsman.cloudy.v1.SessionService/WhoAmI", plain},
		{"POST", "/rpc/herdsmanXcloud.v1.SessionService/WhoAmI", plain},
		{"POST", "/rpc/herdsman.daemon.v1.WorktreeService/List", plain},
		{"POST", "/x" + prefix + "v1beta1.SessionService/Fly", plain},
		{"POST", "/herdsman.cloud.v1beta1.SessionService/Fly", plain},
		{"POST", "/v1/metrics", plain}, // An exporter of OpenTelemetry knows its own answers only.
		{"POST", "/v1/traces", plain},
		{"GET", prefix + "v1beta1.SessionService/Fly", plain},
		{"PUT", prefix + "v1beta1.SessionService/Fly", plain},
		{"OPTIONS", prefix + "v1beta1.SessionService/Fly", plain},
		{"GET", prefix + "v1beta1.SessionService/WhoAmI", plain}, // It is served, with a POST.
	} {
		var first string
		for _, c := range []struct{ kind, body, authorization string }{
			{"application/json", "{}", ""},
			{"application/proto", "", ""},
			{"text/plain", "find-me", "Bearer " + s.tokens["admin"].Access},
			{"application/json", strings.Repeat("x", 2<<20), "Bearer wrong"},
		} {
			req, err := http.NewRequestWithContext(t.Context(), x.method, s.server.URL+x.path, strings.NewReader(c.body))
			noError(t, err)
			req.Header.Set("Content-Type", c.kind)
			req.Header.Set("Authorization", c.authorization)
			res, err := http.DefaultClient.Do(req)
			noError(t, err)
			raw, err := io.ReadAll(res.Body)
			noError(t, err)
			noError(t, res.Body.Close())
			status, kind := http.StatusNotFound, "text/plain; charset=utf-8"
			if x.want == unimplemented {
				status, kind = http.StatusNotImplemented, "application/json"
			}
			text := string(raw)
			if res.StatusCode != status || res.Header.Get("Content-Type") != kind || !strings.Contains(text, x.want) || res.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("%s %s as %s: %d %v %q", x.method, x.path, c.kind, res.StatusCode, res.Header, text)
			}
			if first == "" {
				first = text
			}
			if text != first || strings.Contains(text, "Fly") || strings.Contains(text, "installation") {
				t.Errorf("%s %s as %s says %q", x.method, x.path, c.kind, text)
			}
		}
	}

	// A Cloud that is older than this client has a part of the contract only.
	g, err := guard.New(guard.Options{Log: slog.New(slog.DiscardHandler), Missing: rpc.Missing})
	noError(t, err)
	older := httptest.NewServer(g)
	defer older.Close()
	for _, who := range []string{"nobody", "admin"} {
		_, err := cloudv1beta1.NewProjectServiceClient(s.as(who), older.URL).ListProjects(t.Context(), &cloudv1beta1.ListProjectsRequest{})
		if cloud.CodeOf(err) != cloud.Unimplemented || binding.FromError(err).Code != binding.Unimplemented {
			t.Errorf("%s hears %v", who, err)
		}
	}
}
