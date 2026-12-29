package rpc_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

func (s *site) toolsOf(name string) cloudv1beta1.McpClientService {
	return cloudv1beta1.NewMcpClientServiceClient(s.as(name), s.server.URL)
}

// What each kind of person gets is what the cells of the table say.
func TestTheCallsAboutAIToolsGoByTheTable(t *testing.T) {
	rights, s, ctx := readTable(t), full(t), t.Context()
	const back = "http://127.0.0.1/back"
	kept, err := s.toolsOf("admin").AddMcpClient(ctx, &cloudv1beta1.AddMcpClientRequest{OperationId: cloud.NewOperation(), Name: "Kept", RedirectUris: []string{back}})
	noError(t, err)
	if one := kept.GetClient(); !strings.HasPrefix(one.GetId(), "mcp_client_") || one.GetName() != "Kept" || !slices.Equal(one.GetRedirectUris(), []string{back}) || kept.GetChange() == nil || kept.GetChange().GetSafe() {
		t.Errorf("%v", kept)
	}
	for _, who := range callers {
		at, may := s.toolsOf(who), func(action string) cloud.Code {
			switch cells := rights.cells[action]; {
			case who == "nobody":
				return cloud.NotSignedIn
			case who == "admin" && cells["admin"] == "yes" && slices.Contains(strings.Split(cells["channels"], ","), "command"):
				return ""
			}
			return cloud.Denied
		}
		_, err := at.AddMcpClient(ctx, &cloudv1beta1.AddMcpClientRequest{OperationId: cloud.NewOperation(), Name: "By " + who, RedirectUris: []string{back}})
		wantCode(t, "an addition by "+who, err, may("mcp_client.add"))
		listed, err := at.ListMcpClients(ctx, &cloudv1beta1.ListMcpClientsRequest{})
		if code := cloud.CodeOf(err); may("mcp_client.read") == "" && (code != "" || len(listed.GetClients()) != 2) || may("mcp_client.read") != "" && len(listed.GetClients()) != 0 {
			t.Errorf("the list for %s: %v, %v", who, listed, err)
		}
		if who == "admin" {
			continue
		}
		_, err = at.RemoveMcpClient(ctx, &cloudv1beta1.RemoveMcpClientRequest{OperationId: cloud.NewOperation(), ClientId: kept.GetClient().GetId()})
		wantCode(t, "a removal by "+who, err, may("mcp_client.remove"))
	}
	admin := s.toolsOf("admin")
	_, err = admin.AddMcpClient(ctx, &cloudv1beta1.AddMcpClientRequest{OperationId: cloud.NewOperation(), Name: "Kept", RedirectUris: []string{back}})
	wantCode(t, "a name that is taken", err, cloud.Exists)
	for name, x := range map[string]struct {
		req   *cloudv1beta1.AddMcpClientRequest
		field string
	}{
		"no name":      {&cloudv1beta1.AddMcpClientRequest{OperationId: "op_1", RedirectUris: []string{back}}, "name"},
		"no address":   {&cloudv1beta1.AddMcpClientRequest{OperationId: "op_1", Name: "a"}, "redirect_uris"},
		"http":         {&cloudv1beta1.AddMcpClientRequest{OperationId: "op_1", Name: "a", RedirectUris: []string{"http://secret.example/"}}, "redirect_uris"},
		"no operation": {&cloudv1beta1.AddMcpClientRequest{Name: "a", RedirectUris: []string{back}}, "operation_id"},
	} {
		_, err := admin.AddMcpClient(ctx, x.req)
		if wantCode(t, name, err, cloud.Invalid); field(err) != x.field || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s names %q: %v", name, field(err), err)
		}
	}
	order := &cloudv1beta1.RemoveMcpClientRequest{OperationId: cloud.NewOperation(), ClientId: kept.GetClient().GetId()}
	for range 2 {
		_, err = admin.RemoveMcpClient(ctx, order)
		noError(t, err)
	}
	_, err = admin.RemoveMcpClient(ctx, &cloudv1beta1.RemoveMcpClientRequest{OperationId: cloud.NewOperation(), ClientId: kept.GetClient().GetId()})
	wantCode(t, "one that is gone", err, cloud.Denied)
	_, err = admin.RemoveMcpClient(ctx, &cloudv1beta1.RemoveMcpClientRequest{OperationId: cloud.NewOperation(), ClientId: "secret"})
	if wantCode(t, "no id", err, cloud.Invalid); field(err) != "client_id" {
		t.Error(err)
	}
	if len(s.troubles) > 0 {
		t.Error(s.troubles)
	}
}
