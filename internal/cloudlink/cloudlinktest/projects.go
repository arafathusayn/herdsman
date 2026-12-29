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

// Projects is a Cloud with people and projects in it. As in People, whoever signs in may do
// everything, and the fields are for the test to set between the calls.
type Projects struct {
	*People
	All []*cloudv1beta1.Project
	// Members and Repositories are by the id of the project.
	Members      map[string][]*cloudv1beta1.Member
	Repositories map[string][]*cloudv1beta1.Repository
	// Faster is the name that somebody else gives a project right after each new name, or "".
	Faster string
	// Mine is what ListMyRepositories gives.
	Mine []*cloudv1beta1.ProjectRepository
}

// ServeHTTP implements http.Handler.
func (p *Projects) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !strings.Contains(req.URL.Path, cloudv1beta1.ProjectServiceName) {
		p.People.ServeHTTP(w, req)
		return
	}
	p.signedIn(w, req, cloudv1beta1.NewProjectServiceHandler(p))
}

func denied() error { return cloud.Failure(cloud.Denied, "", nil) }
func exists() error { return cloud.Failure(cloud.Exists, "", nil) }

func (p *Projects) at(project string) int {
	return slices.IndexFunc(p.All, func(q *cloudv1beta1.Project) bool { return q.GetId() == project })
}

func (p *Projects) named(name string) bool {
	return slices.ContainsFunc(p.All, func(q *cloudv1beta1.Project) bool { return q.GetName() == name })
}

// CreateProject implements ProjectService.
func (p *Projects) CreateProject(_ context.Context, req *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
	change, err := p.once("CreateProject "+req.GetName(), req.GetOperationId(), func() error {
		if p.named(req.GetName()) {
			return exists()
		}
		p.All = append(p.All, &cloudv1beta1.Project{Id: "project-new" + strconv.Itoa(len(p.All)), Name: req.GetName()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(p.All, func(q *cloudv1beta1.Project) bool { return q.GetName() == req.GetName() })
	return &cloudv1beta1.CreateProjectResponse{Project: p.All[i], Change: change}, nil
}

// RenameProject implements ProjectService.
func (p *Projects) RenameProject(_ context.Context, req *cloudv1beta1.RenameProjectRequest) (*cloudv1beta1.RenameProjectResponse, error) {
	i := p.at(req.GetProjectId())
	if i < 0 {
		return nil, denied()
	}
	_, err := p.once("RenameProject "+req.GetProjectId()+" "+req.GetName(), req.GetOperationId(), func() error {
		if p.named(req.GetName()) {
			return exists()
		}
		p.All[i].Name = req.GetName()
		if p.Faster != "" {
			p.All[i].Name = p.Faster
		}
		return nil
	})
	return &cloudv1beta1.RenameProjectResponse{Project: p.All[i]}, err
}

// ListProjects implements ProjectService.
func (p *Projects) ListProjects(_ context.Context, req *cloudv1beta1.ListProjectsRequest) (*cloudv1beta1.ListProjectsResponse, error) {
	rows, next, err := page(p.People, p.All, req.GetPageSize(), req.GetPageToken())
	return &cloudv1beta1.ListProjectsResponse{Projects: rows, NextPageToken: next}, err
}

// ListMembers implements ProjectService.
func (p *Projects) ListMembers(_ context.Context, req *cloudv1beta1.ListMembersRequest) (*cloudv1beta1.ListMembersResponse, error) {
	if p.at(req.GetProjectId()) < 0 {
		return nil, denied()
	}
	rows, next, err := page(p.People, p.Members[req.GetProjectId()], req.GetPageSize(), req.GetPageToken())
	return &cloudv1beta1.ListMembersResponse{Members: rows, NextPageToken: next}, err
}

// member does an order about a person in a project. do gets where they are in its list, or
// -1.
func (p *Projects) member(what, operation, project, person string, do func(at int) error) (*cloudv1beta1.Change, error) {
	return p.once(what+" "+project+" "+person, operation, func() error {
		if p.at(project) < 0 {
			return denied()
		}
		return do(slices.IndexFunc(p.Members[project], func(m *cloudv1beta1.Member) bool { return m.GetPersonId() == person }))
	})
}

// AddMember implements ProjectService.
func (p *Projects) AddMember(_ context.Context, req *cloudv1beta1.AddMemberRequest) (*cloudv1beta1.AddMemberResponse, error) {
	change, err := p.member("AddMember", req.GetOperationId(), req.GetProjectId(), req.GetPersonId(), func(at int) error {
		if at >= 0 {
			return exists()
		}
		p.Members[req.GetProjectId()] = append(p.Members[req.GetProjectId()], &cloudv1beta1.Member{PersonId: req.GetPersonId(), Role: cloudv1beta1.ProjectRole_PROJECT_ROLE_MEMBER})
		return nil
	})
	return &cloudv1beta1.AddMemberResponse{Change: change}, err
}

// RemoveMember implements ProjectService.
func (p *Projects) RemoveMember(_ context.Context, req *cloudv1beta1.RemoveMemberRequest) (*cloudv1beta1.RemoveMemberResponse, error) {
	change, err := p.member("RemoveMember", req.GetOperationId(), req.GetProjectId(), req.GetPersonId(), func(at int) error {
		members := p.Members[req.GetProjectId()]
		if at < 0 {
			return denied()
		}
		if members[at].GetRole() == cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN {
			return cloud.Failure(cloud.StillAdmin, "", nil)
		}
		p.Members[req.GetProjectId()] = slices.Delete(members, at, at+1)
		return nil
	})
	return &cloudv1beta1.RemoveMemberResponse{Change: change}, err
}

func (p *Projects) role(what, operation, project, person string, from, to cloudv1beta1.ProjectRole, otherwise func() error) (*cloudv1beta1.Change, error) {
	return p.member(what, operation, project, person, func(at int) error {
		if at < 0 {
			return denied()
		}
		if p.Members[project][at].GetRole() != from {
			return otherwise()
		}
		p.Members[project][at].Role = to
		return nil
	})
}

// AppointProjectAdmin implements ProjectService.
func (p *Projects) AppointProjectAdmin(_ context.Context, req *cloudv1beta1.AppointProjectAdminRequest) (*cloudv1beta1.AppointProjectAdminResponse, error) {
	change, err := p.role("AppointProjectAdmin", req.GetOperationId(), req.GetProjectId(), req.GetPersonId(),
		cloudv1beta1.ProjectRole_PROJECT_ROLE_MEMBER, cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN, exists)
	return &cloudv1beta1.AppointProjectAdminResponse{Change: change}, err
}

// DismissProjectAdmin implements ProjectService.
func (p *Projects) DismissProjectAdmin(_ context.Context, req *cloudv1beta1.DismissProjectAdminRequest) (*cloudv1beta1.DismissProjectAdminResponse, error) {
	change, err := p.role("DismissProjectAdmin", req.GetOperationId(), req.GetProjectId(), req.GetPersonId(),
		cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN, cloudv1beta1.ProjectRole_PROJECT_ROLE_MEMBER, denied)
	return &cloudv1beta1.DismissProjectAdminResponse{Change: change}, err
}

// ListRepositories implements ProjectService.
func (p *Projects) ListRepositories(_ context.Context, req *cloudv1beta1.ListRepositoriesRequest) (*cloudv1beta1.ListRepositoriesResponse, error) {
	if p.at(req.GetProjectId()) < 0 {
		return nil, denied()
	}
	rows, next, err := page(p.People, p.Repositories[req.GetProjectId()], req.GetPageSize(), req.GetPageToken())
	return &cloudv1beta1.ListRepositoriesResponse{Repositories: rows, NextPageToken: next}, err
}

// AddRepository implements ProjectService. The id is made of the address.
func (p *Projects) AddRepository(_ context.Context, req *cloudv1beta1.AddRepositoryRequest) (*cloudv1beta1.AddRepositoryResponse, error) {
	project, address := req.GetProjectId(), req.GetAddress()
	if canonical, err := cloud.CanonicalRepository("https://" + address); err != nil || canonical != address {
		return nil, cloud.Failure(cloud.Invalid, "", nil)
	}
	added := &cloudv1beta1.Repository{Id: "repository-" + strings.ReplaceAll(address, "/", "-"), Address: address}
	change, err := p.once("AddRepository "+project+" "+address, req.GetOperationId(), func() error {
		if p.at(project) < 0 {
			return denied()
		}
		if slices.ContainsFunc(p.Repositories[project], func(r *cloudv1beta1.Repository) bool { return r.GetAddress() == address }) {
			return exists()
		}
		p.Repositories[project] = append(p.Repositories[project], added)
		return nil
	})
	return &cloudv1beta1.AddRepositoryResponse{Repository: added, Change: change}, err
}

// RemoveRepository implements ProjectService.
func (p *Projects) RemoveRepository(_ context.Context, req *cloudv1beta1.RemoveRepositoryRequest) (*cloudv1beta1.RemoveRepositoryResponse, error) {
	project := req.GetProjectId()
	change, err := p.once("RemoveRepository "+project+" "+req.GetRepositoryId(), req.GetOperationId(), func() error {
		at := slices.IndexFunc(p.Repositories[project], func(r *cloudv1beta1.Repository) bool { return r.GetId() == req.GetRepositoryId() })
		if at < 0 {
			return denied()
		}
		p.Repositories[project] = slices.Delete(p.Repositories[project], at, at+1)
		return nil
	})
	return &cloudv1beta1.RemoveRepositoryResponse{Change: change}, err
}

// ListMyRepositories implements ProjectService.
func (p *Projects) ListMyRepositories(_ context.Context, req *cloudv1beta1.ListMyRepositoriesRequest) (*cloudv1beta1.ListMyRepositoriesResponse, error) {
	rows, next, err := page(p.People, p.Mine, req.GetPageSize(), req.GetPageToken())
	return &cloudv1beta1.ListMyRepositoriesResponse{Repositories: rows, NextPageToken: next}, err
}
