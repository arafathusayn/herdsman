package rpc

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// Projects answers for projects. *projects.Projects does.
type Projects interface {
	Create(ctx context.Context, who people.Subject, operation, name string) (projects.Listed, error)
	Rename(ctx context.Context, who people.Subject, operation, project, name string) (projects.Listed, error)
	List(ctx context.Context, who people.Subject, size int, mark string) ([]projects.Listed, string, error)
	Members(ctx context.Context, who people.Subject, project string, size int, mark string) ([]projects.Person, string, error)
	AddMember(ctx context.Context, who people.Subject, operation, project, person string) error
	RemoveMember(ctx context.Context, who people.Subject, operation, project, person string) error
	Appoint(ctx context.Context, who people.Subject, operation, project, person string) error
	Dismiss(ctx context.Context, who people.Subject, operation, project, person string) error
	Repositories(ctx context.Context, who people.Subject, project string, size int, mark string) ([]projects.Repository, string, error)
	AddRepository(ctx context.Context, who people.Subject, operation, project, address string) (projects.Repository, error)
	RemoveRepository(ctx context.Context, who people.Subject, operation, project, repository string) error
	Mine(ctx context.Context, who people.Subject, size int, mark string) ([]projects.Own, string, projects.Sample, error)
}

// Nothing outside the server has the changes yet, so none of them is safe.
func notSafe() *cloudv1beta1.Change { return &cloudv1beta1.Change{Safe: false} }

// IsAddress says whether a text is the address of a repository in the one spelling that the
// contract has for it.
func IsAddress(text string) bool {
	address, err := cloud.CanonicalRepository("https://" + text)
	return err == nil && address == text
}

func projectCalls(o Options) []guard.Route {
	const service = cloudv1beta1.ProjectServiceName
	return []guard.Route{
		serve(o, service, "CreateProject", func(ctx context.Context, who people.Subject, req *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
			p, err := o.Projects.Create(ctx, who, req.GetOperationId(), req.GetName())
			return &cloudv1beta1.CreateProjectResponse{Project: projectOf(p), Change: notSafe()}, err
		}),
		serve(o, service, "RenameProject", func(ctx context.Context, who people.Subject, req *cloudv1beta1.RenameProjectRequest) (*cloudv1beta1.RenameProjectResponse, error) {
			p, err := o.Projects.Rename(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetName())
			return &cloudv1beta1.RenameProjectResponse{Project: projectOf(p)}, err
		}),
		serve(o, service, "ListProjects", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListProjectsRequest) (*cloudv1beta1.ListProjectsResponse, error) {
			found, next, err := o.Projects.List(ctx, who, int(req.GetPageSize()), req.GetPageToken())
			return &cloudv1beta1.ListProjectsResponse{Projects: each(found, projectOf), NextPageToken: next}, err
		}),
		serve(o, service, "ListMembers", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListMembersRequest) (*cloudv1beta1.ListMembersResponse, error) {
			found, next, err := o.Projects.Members(ctx, who, req.GetProjectId(), int(req.GetPageSize()), req.GetPageToken())
			return &cloudv1beta1.ListMembersResponse{Members: each(found, memberOf), NextPageToken: next}, err
		}),
		serve(o, service, "AddMember", func(ctx context.Context, who people.Subject, req *cloudv1beta1.AddMemberRequest) (*cloudv1beta1.AddMemberResponse, error) {
			return &cloudv1beta1.AddMemberResponse{Change: notSafe()}, o.Projects.AddMember(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetPersonId())
		}),
		serve(o, service, "RemoveMember", func(ctx context.Context, who people.Subject, req *cloudv1beta1.RemoveMemberRequest) (*cloudv1beta1.RemoveMemberResponse, error) {
			return &cloudv1beta1.RemoveMemberResponse{Change: notSafe()}, o.Projects.RemoveMember(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetPersonId())
		}),
		serve(o, service, "AppointProjectAdmin", func(ctx context.Context, who people.Subject, req *cloudv1beta1.AppointProjectAdminRequest) (*cloudv1beta1.AppointProjectAdminResponse, error) {
			return &cloudv1beta1.AppointProjectAdminResponse{Change: notSafe()}, o.Projects.Appoint(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetPersonId())
		}),
		serve(o, service, "DismissProjectAdmin", func(ctx context.Context, who people.Subject, req *cloudv1beta1.DismissProjectAdminRequest) (*cloudv1beta1.DismissProjectAdminResponse, error) {
			return &cloudv1beta1.DismissProjectAdminResponse{Change: notSafe()}, o.Projects.Dismiss(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetPersonId())
		}),
		serve(o, service, "ListRepositories", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListRepositoriesRequest) (*cloudv1beta1.ListRepositoriesResponse, error) {
			found, next, err := o.Projects.Repositories(ctx, who, req.GetProjectId(), int(req.GetPageSize()), req.GetPageToken())
			return &cloudv1beta1.ListRepositoriesResponse{Repositories: each(found, repositoryOf), NextPageToken: next}, err
		}),
		serve(o, service, "AddRepository", func(ctx context.Context, who people.Subject, req *cloudv1beta1.AddRepositoryRequest) (*cloudv1beta1.AddRepositoryResponse, error) {
			r, err := o.Projects.AddRepository(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetAddress())
			return &cloudv1beta1.AddRepositoryResponse{Repository: repositoryOf(r), Change: notSafe()}, err
		}),
		serve(o, service, "RemoveRepository", func(ctx context.Context, who people.Subject, req *cloudv1beta1.RemoveRepositoryRequest) (*cloudv1beta1.RemoveRepositoryResponse, error) {
			return &cloudv1beta1.RemoveRepositoryResponse{Change: notSafe()}, o.Projects.RemoveRepository(ctx, who, req.GetOperationId(), req.GetProjectId(), req.GetRepositoryId())
		}),
		serve(o, service, "ListMyRepositories", o.myRepositories),
	}
}

func (o Options) myRepositories(ctx context.Context, who people.Subject, req *cloudv1beta1.ListMyRepositoriesRequest) (*cloudv1beta1.ListMyRepositoriesResponse, error) {
	found, next, now, err := o.Projects.Mine(ctx, who, int(req.GetPageSize()), req.GetPageToken())
	res := &cloudv1beta1.ListMyRepositoriesResponse{NextPageToken: next, ClockRunId: now.Run}
	if now.Run != "" {
		res.ServerTimeMs = now.At.UnixMilli()
	}
	res.Repositories = each(found, func(one projects.Own) *cloudv1beta1.ProjectRepository {
		return &cloudv1beta1.ProjectRepository{
			Repository: repositoryOf(one.Repository), ProjectId: one.Project, ProjectName: one.ProjectName,
			MembershipGeneration: one.Membership, LinkGeneration: one.Link,
		}
	})
	return res, err
}

// roleOf is nil for somebody who is not in the project.
func roleOf(r projects.Role) *cloudv1beta1.ProjectRole {
	switch r {
	case projects.RoleMember:
		return cloudv1beta1.ProjectRole_PROJECT_ROLE_MEMBER.Enum()
	case projects.RoleOfAdmin:
		return cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN.Enum()
	}
	return nil
}

func projectOf(p projects.Listed) *cloudv1beta1.Project {
	return &cloudv1beta1.Project{Id: p.ID, Name: p.Name, MyRole: roleOf(p.Role)}
}

func memberOf(p projects.Person) *cloudv1beta1.Member {
	role := projects.RoleMember
	if p.Admin {
		role = projects.RoleOfAdmin
	}
	return &cloudv1beta1.Member{PersonId: p.Person, Email: p.Email, Role: *roleOf(role)}
}

func repositoryOf(r projects.Repository) *cloudv1beta1.Repository {
	return &cloudv1beta1.Repository{Id: r.ID, Address: r.Address}
}
