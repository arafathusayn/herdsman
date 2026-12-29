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
	const people = cloudv1beta1.PeopleServiceName
	ofPeople := func(s cloudlink.Services) cloudv1beta1.PeopleService { return s.People }
	return []rpc.Procedure{
		passOn(d, people, "ListPeople", ofPeople, cloudv1beta1.PeopleService.ListPeople),
		passOn(d, people, "GrantPlatformAdmin", ofPeople, cloudv1beta1.PeopleService.GrantPlatformAdmin),
		passOn(d, people, "RevokePlatformAdmin", ofPeople, cloudv1beta1.PeopleService.RevokePlatformAdmin),
		passOn(d, people, "EndAccess", ofPeople, cloudv1beta1.PeopleService.EndAccess),
		passOn(d, people, "RemovePerson", ofPeople, cloudv1beta1.PeopleService.RemovePerson),
		passOn(d, people, "PurgePerson", ofPeople, cloudv1beta1.PeopleService.PurgePerson),
		passOn(d, people, "TakeBackPerson", ofPeople, cloudv1beta1.PeopleService.TakeBackPerson),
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
