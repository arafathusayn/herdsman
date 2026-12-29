package cloud

import (
	"context"
	"slices"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// Each method here notes first whose call it is. The next service is no embedded field, so
// that a method which the contract gets is missing here until somebody writes it.

type people struct {
	next cloudv1beta1.PeopleService
	*keeper
}

func (s *people) ListPeople(ctx context.Context, req *cloudv1beta1.ListPeopleRequest) (*cloudv1beta1.ListPeopleResponse, error) {
	return checked(s.enter(ctx), s.next.ListPeople, req)
}

func (s *people) GrantPlatformAdmin(ctx context.Context, req *cloudv1beta1.GrantPlatformAdminRequest) (*cloudv1beta1.GrantPlatformAdminResponse, error) {
	return checked(s.enter(ctx), s.next.GrantPlatformAdmin, req)
}

func (s *people) RevokePlatformAdmin(ctx context.Context, req *cloudv1beta1.RevokePlatformAdminRequest) (*cloudv1beta1.RevokePlatformAdminResponse, error) {
	return checked(s.enter(ctx), s.next.RevokePlatformAdmin, req)
}

func (s *people) EndAccess(ctx context.Context, req *cloudv1beta1.EndAccessRequest) (*cloudv1beta1.EndAccessResponse, error) {
	return checked(s.enter(ctx), s.next.EndAccess, req)
}

func (s *people) RemovePerson(ctx context.Context, req *cloudv1beta1.RemovePersonRequest) (*cloudv1beta1.RemovePersonResponse, error) {
	return checked(s.enter(ctx), s.next.RemovePerson, req)
}

func (s *people) PurgePerson(ctx context.Context, req *cloudv1beta1.PurgePersonRequest) (*cloudv1beta1.PurgePersonResponse, error) {
	return checked(s.enter(ctx), s.next.PurgePerson, req)
}

func (s *people) TakeBackPerson(ctx context.Context, req *cloudv1beta1.TakeBackPersonRequest) (*cloudv1beta1.TakeBackPersonResponse, error) {
	return checked(s.enter(ctx), s.next.TakeBackPerson, req)
}

type projects struct {
	next cloudv1beta1.ProjectService
	*keeper
}

func (s *projects) CreateProject(ctx context.Context, req *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
	return checked(s.enter(ctx), s.next.CreateProject, req)
}

func (s *projects) RenameProject(ctx context.Context, req *cloudv1beta1.RenameProjectRequest) (*cloudv1beta1.RenameProjectResponse, error) {
	return checked(s.enter(ctx), s.next.RenameProject, req)
}

func (s *projects) ListProjects(ctx context.Context, req *cloudv1beta1.ListProjectsRequest) (*cloudv1beta1.ListProjectsResponse, error) {
	return checked(s.enter(ctx), s.next.ListProjects, req)
}

func (s *projects) ListMembers(ctx context.Context, req *cloudv1beta1.ListMembersRequest) (*cloudv1beta1.ListMembersResponse, error) {
	return checked(s.enter(ctx), s.next.ListMembers, req)
}

func (s *projects) AddMember(ctx context.Context, req *cloudv1beta1.AddMemberRequest) (*cloudv1beta1.AddMemberResponse, error) {
	return checked(s.enter(ctx), s.next.AddMember, req)
}

func (s *projects) RemoveMember(ctx context.Context, req *cloudv1beta1.RemoveMemberRequest) (*cloudv1beta1.RemoveMemberResponse, error) {
	return checked(s.enter(ctx), s.next.RemoveMember, req)
}

func (s *projects) AppointProjectAdmin(ctx context.Context, req *cloudv1beta1.AppointProjectAdminRequest) (*cloudv1beta1.AppointProjectAdminResponse, error) {
	return checked(s.enter(ctx), s.next.AppointProjectAdmin, req)
}

func (s *projects) DismissProjectAdmin(ctx context.Context, req *cloudv1beta1.DismissProjectAdminRequest) (*cloudv1beta1.DismissProjectAdminResponse, error) {
	return checked(s.enter(ctx), s.next.DismissProjectAdmin, req)
}

func (s *projects) ListRepositories(ctx context.Context, req *cloudv1beta1.ListRepositoriesRequest) (*cloudv1beta1.ListRepositoriesResponse, error) {
	return checked(s.enter(ctx), s.next.ListRepositories, req)
}

func (s *projects) AddRepository(ctx context.Context, req *cloudv1beta1.AddRepositoryRequest) (*cloudv1beta1.AddRepositoryResponse, error) {
	res, err := checked(s.enter(ctx), s.next.AddRepository, req)
	if err == nil && res.GetRepository().GetAddress() != req.GetAddress() {
		return nil, unsure(true, errAnswer)
	}
	return res, err
}

func (s *projects) RemoveRepository(ctx context.Context, req *cloudv1beta1.RemoveRepositoryRequest) (*cloudv1beta1.RemoveRepositoryResponse, error) {
	return checked(s.enter(ctx), s.next.RemoveRepository, req)
}

func (s *projects) ListMyRepositories(ctx context.Context, req *cloudv1beta1.ListMyRepositoriesRequest) (*cloudv1beta1.ListMyRepositoriesResponse, error) {
	return checked(s.enter(ctx), s.next.ListMyRepositories, req)
}

type mcpClients struct {
	next cloudv1beta1.McpClientService
	*keeper
}

func (s *mcpClients) ListMcpClients(ctx context.Context, req *cloudv1beta1.ListMcpClientsRequest) (*cloudv1beta1.ListMcpClientsResponse, error) {
	return checked(s.enter(ctx), s.next.ListMcpClients, req)
}

func (s *mcpClients) AddMcpClient(ctx context.Context, req *cloudv1beta1.AddMcpClientRequest) (*cloudv1beta1.AddMcpClientResponse, error) {
	res, err := checked(s.enter(ctx), s.next.AddMcpClient, req)
	if err == nil && !slices.Equal(sorted(res.GetClient().GetRedirectUris()), sorted(req.GetRedirectUris())) {
		return nil, unsure(true, errAnswer)
	}
	return res, err
}

func sorted(all []string) []string {
	return slices.Sorted(slices.Values(all))
}

func (s *mcpClients) RemoveMcpClient(ctx context.Context, req *cloudv1beta1.RemoveMcpClientRequest) (*cloudv1beta1.RemoveMcpClientResponse, error) {
	return checked(s.enter(ctx), s.next.RemoveMcpClient, req)
}

type usage struct {
	next cloudv1beta1.UsageService
	*keeper
}

func (s *usage) ListPeopleUsage(ctx context.Context, req *cloudv1beta1.ListPeopleUsageRequest) (*cloudv1beta1.ListPeopleUsageResponse, error) {
	return checked(s.enter(ctx), s.next.ListPeopleUsage, req)
}

func (s *usage) ListProjectUsage(ctx context.Context, req *cloudv1beta1.ListProjectUsageRequest) (*cloudv1beta1.ListProjectUsageResponse, error) {
	return checked(s.enter(ctx), s.next.ListProjectUsage, req)
}

const (
	// maxRequest is the most bytes of a request, and maxRecords the most records in one.
	maxRequest = 1 << 20
	maxRecords = 1000
)

// SendProjectRecords takes any number of records and sends them in as many requests as they
// need. "All or none" is for one request: after an error, the first ones can be with the
// Cloud already, and the answer does not say which. Send the same records again as the same
// person on the same computer. Each still counts once.
func (s *usage) SendProjectRecords(ctx context.Context, req *cloudv1beta1.SendProjectRecordsRequest) (*cloudv1beta1.SendProjectRecordsResponse, error) {
	ctx = s.enter(ctx)
	all := &cloudv1beta1.SendProjectRecordsResponse{}
	for rest := req.GetRecords(); ; {
		n := fitting(rest)
		res, err := s.next.SendProjectRecords(ctx, &cloudv1beta1.SendProjectRecordsRequest{Records: rest[:n]})
		if err != nil {
			return nil, err
		}
		if len(res.GetVerdicts()) != n {
			return nil, errAnswer
		}
		all.Verdicts = append(all.Verdicts, res.GetVerdicts()...)
		if rest = rest[n:]; len(rest) == 0 {
			return all, nil
		}
	}
}

// fitting is how many of the records go into one request. It is one at least: a record that
// is too large by itself is for the Cloud to refuse.
func fitting(records []*cloudv1beta1.ProjectRecord) int {
	size := 0
	for i, record := range records {
		size += protowire.SizeTag(1) + protowire.SizeBytes(proto.Size(record))
		if i == maxRecords || i > 0 && size > maxRequest {
			return i
		}
	}
	return len(records)
}
