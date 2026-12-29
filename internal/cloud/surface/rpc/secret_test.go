package rpc_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/encoding/protowire"
)

// Everybody can ask for the secret of the client for programs on a computer, and it is given
// only to whoever asks for it by the name of that client.
func TestTheClientsSecretIsOnlyForWhoeverAsks(t *testing.T) {
	s := newSite(t)
	open := s.sessions("nobody")
	begin := func(id string) string {
		t.Helper()
		res, err := open.BeginSignIn(t.Context(), &cloudv1beta1.BeginSignInRequest{DesktopClientId: id})
		noError(t, err)
		if res.GetChallenge() == "" {
			t.Error("there is no challenge")
		}
		return res.GetClientSecret()
	}
	if got := begin("desktop"); got != "" {
		t.Errorf("a server without the file gives %q", got)
	}
	s.secret = "PLANTED"
	for id, want := range map[string]string{"desktop": "PLANTED", "": "", "web": ""} {
		if got := begin(id); got != want {
			t.Errorf("%q gets %q", id, got)
		}
	}

	// ask is a caller of another version: it sends these bytes and gets the bytes of the answer.
	ask := func(service, method, kind, body string) []byte {
		t.Helper()
		res, err := http.Post(s.server.URL+binding.Path(service, method), kind, strings.NewReader(body))
		noError(t, err)
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		noError(t, err)
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d, %q", method, res.StatusCode, res.Header.Get("Cache-Control"))
		}
		return raw
	}
	const proto, json = "application/proto", "application/json"
	// herdsman 1.0.0-rc.3 sends an empty request and knows one field of the answer.
	old := ask(cloudv1beta1.SessionServiceName, "BeginSignIn", proto, "")
	number, kind, n := protowire.ConsumeTag(old)
	if n < 0 || number != 1 || kind != protowire.BytesType || protowire.ConsumeFieldValue(number, kind, old[n:]) != len(old)-n {
		t.Errorf("the answer for an older program has more than the challenge: %x", old)
	}
	for _, raw := range [][]byte{
		ask(cloudv1beta1.DiscoveryServiceName, "Describe", proto, ""), ask(cloudv1beta1.DiscoveryServiceName, "Describe", json, `{"desktopClientId":"desktop"}`),
		ask(cloudv1beta1.SessionServiceName, "BeginSignIn", json, "{}"), old,
	} {
		if bytes.Contains(raw, []byte("PLANTED")) {
			t.Errorf("whoever did not ask gets it: %s", raw)
		}
	}
	if raw := ask(cloudv1beta1.SessionServiceName, "BeginSignIn", json, `{"desktopClientId":"desktop"}`); !bytes.Contains(raw, []byte(`"clientSecret":"PLANTED"`)) &&
		!bytes.Contains(raw, []byte(`"clientSecret": "PLANTED"`)) {
		t.Errorf("as JSON it is %s", raw)
	}
	if len(s.troubles) != 0 {
		t.Error(s.troubles)
	}
}
