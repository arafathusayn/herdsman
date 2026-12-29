package rpc

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// Clients answers for the AI tools that are registered. *clients.Clients does.
type Clients interface {
	List(ctx context.Context, who people.Subject, size int, mark string) ([]clients.Client, string, error)
	Add(ctx context.Context, who people.Subject, operation, name string, redirects []string) (clients.Client, error)
	Remove(ctx context.Context, who people.Subject, operation, client string) error
}

func clientCalls(o Options) []guard.Route {
	const service = cloudv1beta1.McpClientServiceName
	return []guard.Route{
		serve(o, service, "ListMcpClients", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListMcpClientsRequest) (*cloudv1beta1.ListMcpClientsResponse, error) {
			found, next, err := o.Clients.List(ctx, who, int(req.GetPageSize()), req.GetPageToken())
			return &cloudv1beta1.ListMcpClientsResponse{Clients: each(found, clientOf), NextPageToken: next}, err
		}),
		serve(o, service, "AddMcpClient", func(ctx context.Context, who people.Subject, req *cloudv1beta1.AddMcpClientRequest) (*cloudv1beta1.AddMcpClientResponse, error) {
			one, err := o.Clients.Add(ctx, who, req.GetOperationId(), req.GetName(), req.GetRedirectUris())
			return &cloudv1beta1.AddMcpClientResponse{Client: clientOf(one), Change: notSafe()}, err
		}),
		serve(o, service, "RemoveMcpClient", func(ctx context.Context, who people.Subject, req *cloudv1beta1.RemoveMcpClientRequest) (*cloudv1beta1.RemoveMcpClientResponse, error) {
			return &cloudv1beta1.RemoveMcpClientResponse{Change: notSafe()}, o.Clients.Remove(ctx, who, req.GetOperationId(), req.GetClientId())
		}),
	}
}

func clientOf(c clients.Client) *cloudv1beta1.McpClient {
	return &cloudv1beta1.McpClient{Id: c.ID, Name: c.Name, RedirectUris: c.Redirects}
}
