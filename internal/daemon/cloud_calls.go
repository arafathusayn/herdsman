package daemon

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloudlink"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
)

// cloudCalls are the calls of a Cloud's own contract that this daemon passes on as the
// person who is signed in. Another service of the contract needs its lines here, and a
// field in cloudlink.Services.
func (d *Daemon) cloudCalls() []rpc.Procedure {
	const people, projects = cloudv1beta1.PeopleServiceName, cloudv1beta1.ProjectServiceName
	ofPeople := func(s cloudlink.Services) cloudv1beta1.PeopleService { return s.People }
	ofProjects := func(s cloudlink.Services) cloudv1beta1.ProjectService { return s.Projects }
	return []rpc.Procedure{
		passOn(d, people, "ListPeople", ofPeople, cloudv1beta1.PeopleService.ListPeople),
		passOn(d, people, "GrantPlatformAdmin", ofPeople, cloudv1beta1.PeopleService.GrantPlatformAdmin),
		passOn(d, people, "RevokePlatformAdmin", ofPeople, cloudv1beta1.PeopleService.RevokePlatformAdmin),
		passOn(d, people, "EndAccess", ofPeople, cloudv1beta1.PeopleService.EndAccess),
		passOn(d, people, "RemovePerson", ofPeople, cloudv1beta1.PeopleService.RemovePerson),
		passOn(d, people, "PurgePerson", ofPeople, cloudv1beta1.PeopleService.PurgePerson),
		passOn(d, people, "TakeBackPerson", ofPeople, cloudv1beta1.PeopleService.TakeBackPerson),
		passOn(d, projects, "CreateProject", ofProjects, cloudv1beta1.ProjectService.CreateProject),
		passOn(d, projects, "RenameProject", ofProjects, cloudv1beta1.ProjectService.RenameProject),
		passOn(d, projects, "ListProjects", ofProjects, cloudv1beta1.ProjectService.ListProjects),
		passOn(d, projects, "ListMembers", ofProjects, cloudv1beta1.ProjectService.ListMembers),
		passOn(d, projects, "AddMember", ofProjects, cloudv1beta1.ProjectService.AddMember),
		passOn(d, projects, "RemoveMember", ofProjects, cloudv1beta1.ProjectService.RemoveMember),
		passOn(d, projects, "AppointProjectAdmin", ofProjects, cloudv1beta1.ProjectService.AppointProjectAdmin),
		passOn(d, projects, "DismissProjectAdmin", ofProjects, cloudv1beta1.ProjectService.DismissProjectAdmin),
		passOn(d, projects, "ListRepositories", ofProjects, cloudv1beta1.ProjectService.ListRepositories),
		passOn(d, projects, "AddRepository", ofProjects, cloudv1beta1.ProjectService.AddRepository),
		passOn(d, projects, "RemoveRepository", ofProjects, cloudv1beta1.ProjectService.RemoveRepository),
		passOn(d, projects, "ListMyRepositories", ofProjects, cloudv1beta1.ProjectService.ListMyRepositories),
	}
}

// passOn serves one call. Who may not use the sign-in may not use what it opens either.
func passOn[Service, Req, Res any, PReq interface {
	*Req
	proto.Message
}, PRes interface {
	*Res
	proto.Message
}](d *Daemon, service, method string, of func(cloudlink.Services) Service, call func(Service, context.Context, PReq) (PRes, error)) rpc.Procedure {
	return rpc.Unary(service, method, func(ctx context.Context, req PReq) (PRes, error) {
		if err := (cloudLinkRPC{d}).refused(ctx); err != nil {
			return nil, err
		}
		return cloudlink.Ask(ctx, d.cloud, of, call, req)
	})
}
