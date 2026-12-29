package cloudlinktest

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// McpClients is a Cloud with AI tools. As in People, whoever signs in may do everything, and
// All is for the test to set between the calls.
type McpClients struct {
	*People
	All []*cloudv1beta1.McpClient
	// Full has the Cloud give no list, as one does whose disk is full.
	Full bool
}

// ServeHTTP implements http.Handler.
func (c *McpClients) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.Contains(req.URL.Path, cloudv1beta1.McpClientServiceName) {
		c.People.ServeHTTP(w, req)
		return
	}
	c.signedIn(w, req, cloudv1beta1.NewMcpClientServiceHandler(c))
}

// ListMcpClients implements McpClientService.
func (c *McpClients) ListMcpClients(_ context.Context, req *cloudv1beta1.ListMcpClientsRequest) (*cloudv1beta1.ListMcpClientsResponse, error) {
	if c.Full {
		return nil, cloud.Failure(cloud.Full, "there is no room for new content", nil)
	}
	rows, next, err := page(c.People, c.All, req.GetPageSize(), req.GetPageToken())
	return &cloudv1beta1.ListMcpClientsResponse{Clients: rows, NextPageToken: next}, err
}

// AddMcpClient implements McpClientService. It takes only https here.
func (c *McpClients) AddMcpClient(_ context.Context, req *cloudv1beta1.AddMcpClientRequest) (*cloudv1beta1.AddMcpClientResponse, error) {
	for _, address := range req.GetRedirectUris() {
		if !strings.HasPrefix(address, "https://") {
			return nil, cloud.Failure(cloud.Invalid, "", nil)
		}
	}
	named := func(one *cloudv1beta1.McpClient) bool { return one.GetName() == req.GetName() }
	change, err := c.once("AddMcpClient "+req.GetName()+" "+strings.Join(req.GetRedirectUris(), " "), req.GetOperationId(), func() error {
		if slices.ContainsFunc(c.All, named) {
			return exists()
		}
		c.All = append(c.All, &cloudv1beta1.McpClient{Id: "mcp_client_" + strconv.Itoa(len(c.All)), Name: req.GetName(), RedirectUris: req.GetRedirectUris()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &cloudv1beta1.AddMcpClientResponse{Client: c.All[slices.IndexFunc(c.All, named)], Change: change}, nil
}

// RemoveMcpClient implements McpClientService.
func (c *McpClients) RemoveMcpClient(_ context.Context, req *cloudv1beta1.RemoveMcpClientRequest) (*cloudv1beta1.RemoveMcpClientResponse, error) {
	change, err := c.once("RemoveMcpClient "+req.GetClientId(), req.GetOperationId(), func() error {
		at := slices.IndexFunc(c.All, func(one *cloudv1beta1.McpClient) bool { return one.GetId() == req.GetClientId() })
		if at < 0 {
			return denied()
		}
		c.All = slices.Delete(c.All, at, at+1)
		return nil
	})
	return &cloudv1beta1.RemoveMcpClientResponse{Change: change}, err
}
