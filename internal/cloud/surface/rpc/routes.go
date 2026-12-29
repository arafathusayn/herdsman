package rpc

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
)

// SignIns gives and ends sessions. *people.Service does.
type SignIns interface {
	Challenge() (string, error)
	Exchange(ctx context.Context, challenge, token, computer string) (people.Tokens, error)
	Renew(ctx context.Context, renewal string) (people.Tokens, error)
	Extend(ctx context.Context, renewal, token string) (people.Tokens, error)
	SignOut(ctx context.Context, token string) error
	Authenticate(ctx context.Context, access string) (people.Subject, error)
}

// People answers about people. *directory.Directory does.
type People interface {
	WhoAmI(ctx context.Context, who people.Subject) (directory.Me, error)
	List(ctx context.Context, who people.Subject, size int, after string) (directory.Page, error)
	EndAccess(ctx context.Context, who people.Subject, operation, person string) error
	Remove(ctx context.Context, who people.Subject, operation, person string) error
	TakeBack(ctx context.Context, who people.Subject, operation, person string) error
	Purge(ctx context.Context, who people.Subject, operation, person string) error
	Grant(ctx context.Context, who people.Subject, operation, person string) error
	Revoke(ctx context.Context, who people.Subject, operation, person string) error
}

// About is what the Cloud says to somebody who has not signed in. Nothing in it is about
// people or projects.
type About struct {
	Installation, Address, Version string
	Issuer, ClientID, Domain       string
}

// Options is what the calls need. All of it is needed.
type Options struct {
	About About
	// ClientSecret gives the secret of the client for programs on a computer to whoever names
	// that client, or nothing. EVERYBODY WHO CAN REACH THE CLOUD CAN GET IT. It is no part of
	// About, so that nothing gives it to somebody who did not ask.
	ClientSecret func(clientID string) string

	SignIns  SignIns
	People   People
	Projects Projects
	Figures  Figures
	Clients  Clients
	// Full is the error of a store that has no room for new content.
	Full error
	// Trouble gets an error that no caller can do anything about.
	Trouble func(error)
}

// Routes gives a route for each call that is served, with the rule that Actions has for
// it. Missing answers for the rest of the contract.
func Routes(o Options) []guard.Route {
	return slices.Concat(sessions(o), directoryCalls(o), projectCalls(o), usageCalls(o), clientCalls(o))
}

// call is the form of the path of a call, in this version of the contract or in another one.
var call = regexp.MustCompile(`^` + regexp.QuoteMeta(binding.BasePath) + `herdsman\.cloud\.v[0-9]+((alpha|beta)[0-9]+)?\.[A-Z][A-Za-z0-9]*/[A-Z][A-Za-z0-9]*$`)

// Missing implements guard.Missing. Whether the contract has a call or not, a server without
// it gives the same answer, before it looks at who asks or what came with it. So a caller can
// tell it from what a proxy says.
func Missing(w http.ResponseWriter, method, path string) bool {
	if method != http.MethodPost || !call.MatchString(path) {
		return false
	}
	binding.WriteError(w, cloud.Failure(cloud.Unimplemented, "this Cloud does not have this call", nil))
	return true
}

// open says why a call without an action needs none.
var open = map[string]string{
	"DiscoveryService": "a computer asks which Cloud this is before anybody signs in",
	"SessionService":   "what the call takes is the proof itself",
}

// rule gives the rule of a call. For one that Actions does not have it is the zero rule,
// with which no guard is made.
func rule(service, method string) guard.Rule {
	short := service[strings.LastIndexByte(service, '.')+1:]
	actions, listed := Actions[short+"/"+method]
	switch {
	case !listed:
		return guard.Rule{}
	case len(actions) == 0:
		return guard.Open(open[short])
	}
	return guard.SignedIn(actions...)
}

// serve binds one function to its call. The subject is nobody in a call before a sign-in.
func serve[Req, Res any, PReq interface {
	*Req
	proto.Message
}, PRes interface {
	*Res
	proto.Message
}](o Options, service, method string, fn func(context.Context, people.Subject, PReq) (PRes, error)) guard.Route {
	return guard.Route{
		Method: http.MethodPost, Path: binding.Path(service, method), Rule: rule(service, method), Refuse: refuse,
		Handler: func(w http.ResponseWriter, r *http.Request, who people.Subject) {
			binding.Unary(service, method, func(ctx context.Context, req PReq) (PRes, error) {
				res, err := fn(ctx, who, req)
				if err != nil {
					return nil, o.failure(err)
				}
				return res, nil
			}).Handler.ServeHTTP(w, r)
		},
	}
}

// each writes every row of an answer.
func each[T, M any](rows []T, write func(T) M) []M {
	out := make([]M, len(rows))
	for i, row := range rows {
		out[i] = write(row)
	}
	return out
}

func directoryCalls(o Options) []guard.Route {
	const service = cloudv1beta1.PeopleServiceName
	return []guard.Route{
		serve(o, service, "ListPeople", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListPeopleRequest) (*cloudv1beta1.ListPeopleResponse, error) {
			page, err := o.People.List(ctx, who, int(req.GetPageSize()), req.GetPageToken())
			if err != nil {
				return nil, err
			}
			res := &cloudv1beta1.ListPeopleResponse{NextPageToken: page.Next}
			for _, p := range page.People {
				res.People = append(res.People, personOf(p.Person, p.PlatformAdmin))
			}
			return res, nil
		}),
		serve(o, service, "GrantPlatformAdmin", func(ctx context.Context, who people.Subject, req *cloudv1beta1.GrantPlatformAdminRequest) (*cloudv1beta1.GrantPlatformAdminResponse, error) {
			return &cloudv1beta1.GrantPlatformAdminResponse{Change: notSafe()}, o.People.Grant(ctx, who, req.GetOperationId(), req.GetPersonId())
		}),
		serve(o, service, "RevokePlatformAdmin", func(ctx context.Context, who people.Subject, req *cloudv1beta1.RevokePlatformAdminRequest) (*cloudv1beta1.RevokePlatformAdminResponse, error) {
			return &cloudv1beta1.RevokePlatformAdminResponse{Change: notSafe()}, o.People.Revoke(ctx, who, req.GetOperationId(), req.GetPersonId())
		}),
		serve(o, service, "EndAccess", func(ctx context.Context, who people.Subject, req *cloudv1beta1.EndAccessRequest) (*cloudv1beta1.EndAccessResponse, error) {
			return &cloudv1beta1.EndAccessResponse{Change: notSafe()}, o.People.EndAccess(ctx, who, req.GetOperationId(), req.GetPersonId())
		}),
		serve(o, service, "RemovePerson", func(ctx context.Context, who people.Subject, req *cloudv1beta1.RemovePersonRequest) (*cloudv1beta1.RemovePersonResponse, error) {
			return &cloudv1beta1.RemovePersonResponse{Change: notSafe()}, o.People.Remove(ctx, who, req.GetOperationId(), req.GetPersonId())
		}),
		serve(o, service, "PurgePerson", func(ctx context.Context, who people.Subject, req *cloudv1beta1.PurgePersonRequest) (*cloudv1beta1.PurgePersonResponse, error) {
			return &cloudv1beta1.PurgePersonResponse{Change: notSafe()}, o.People.Purge(ctx, who, req.GetOperationId(), req.GetPersonId())
		}),
		serve(o, service, "TakeBackPerson", func(ctx context.Context, who people.Subject, req *cloudv1beta1.TakeBackPersonRequest) (*cloudv1beta1.TakeBackPersonResponse, error) {
			return &cloudv1beta1.TakeBackPersonResponse{Change: notSafe()}, o.People.TakeBack(ctx, who, req.GetOperationId(), req.GetPersonId())
		}),
	}
}

// personOf writes a person as the contract has it. admin is nil for a caller who may not
// know it.
func personOf(p people.Person, admin *bool) *cloudv1beta1.Person {
	state := cloudv1beta1.PersonState_PERSON_STATE_REMOVED
	if p.State == people.Active {
		state = cloudv1beta1.PersonState_PERSON_STATE_ACTIVE
	}
	return &cloudv1beta1.Person{Id: p.ID, Email: p.Email, State: state, PlatformAdmin: admin}
}
