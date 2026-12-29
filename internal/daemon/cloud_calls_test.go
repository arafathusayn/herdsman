package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// everyCall makes every call that is passed on, by its name in the contract.
func everyCall(ctx context.Context, at client.Cloud, person string) map[string]error {
	out, s, p := map[string]error{}, at.People, at.Projects
	_, out["ListPeople"] = s.ListPeople(ctx, &cloudv1beta1.ListPeopleRequest{})
	_, out["GrantPlatformAdmin"] = s.GrantPlatformAdmin(ctx, &cloudv1beta1.GrantPlatformAdminRequest{OperationId: "op_1", PersonId: person})
	_, out["RevokePlatformAdmin"] = s.RevokePlatformAdmin(ctx, &cloudv1beta1.RevokePlatformAdminRequest{OperationId: "op_2", PersonId: person})
	_, out["EndAccess"] = s.EndAccess(ctx, &cloudv1beta1.EndAccessRequest{OperationId: "op_3", PersonId: person})
	_, out["RemovePerson"] = s.RemovePerson(ctx, &cloudv1beta1.RemovePersonRequest{OperationId: "op_4", PersonId: person})
	_, out["PurgePerson"] = s.PurgePerson(ctx, &cloudv1beta1.PurgePersonRequest{OperationId: "op_5", PersonId: person})
	_, out["TakeBackPerson"] = s.TakeBackPerson(ctx, &cloudv1beta1.TakeBackPersonRequest{OperationId: "op_6", PersonId: person})
	_, out["CreateProject"] = p.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: "op_7", Name: "new"})
	_, out["RenameProject"] = p.RenameProject(ctx, &cloudv1beta1.RenameProjectRequest{OperationId: "op_8", ProjectId: "project-x", Name: "other"})
	_, out["ListProjects"] = p.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{})
	_, out["AddMember"] = p.AddMember(ctx, &cloudv1beta1.AddMemberRequest{OperationId: "op_9", ProjectId: "project-x", PersonId: person})
	_, out["ListMembers"] = p.ListMembers(ctx, &cloudv1beta1.ListMembersRequest{ProjectId: "project-x"})
	_, out["AppointProjectAdmin"] = p.AppointProjectAdmin(ctx, &cloudv1beta1.AppointProjectAdminRequest{OperationId: "op_10", ProjectId: "project-x", PersonId: person})
	_, out["DismissProjectAdmin"] = p.DismissProjectAdmin(ctx, &cloudv1beta1.DismissProjectAdminRequest{OperationId: "op_11", ProjectId: "project-x", PersonId: person})
	_, out["RemoveMember"] = p.RemoveMember(ctx, &cloudv1beta1.RemoveMemberRequest{OperationId: "op_12", ProjectId: "project-x", PersonId: person})
	added, err := p.AddRepository(ctx, &cloudv1beta1.AddRepositoryRequest{OperationId: "op_13", ProjectId: "project-x", Address: "h.example/r"})
	out["AddRepository"] = err
	_, out["ListRepositories"] = p.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: "project-x"})
	_, out["RemoveRepository"] = p.RemoveRepository(ctx, &cloudv1beta1.RemoveRepositoryRequest{OperationId: "op_14", ProjectId: "project-x", RepositoryId: added.GetRepository().GetId()})
	_, out["ListMyRepositories"] = p.ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{})
	tool, err := at.McpClients.AddMcpClient(ctx, &cloudv1beta1.AddMcpClientRequest{OperationId: "op_15", Name: "tool", RedirectUris: []string{"https://tool.example/"}})
	out["AddMcpClient"] = err
	_, out["ListMcpClients"] = at.McpClients.ListMcpClients(ctx, &cloudv1beta1.ListMcpClientsRequest{})
	_, out["RemoveMcpClient"] = at.McpClients.RemoveMcpClient(ctx, &cloudv1beta1.RemoveMcpClientRequest{OperationId: "op_16", ClientId: tool.GetClient().GetId()})
	return out
}

func dialCloud(t *testing.T, h *cloudHarness, header http.Header) client.Cloud {
	t.Helper()
	at, done, err := client.DialCloud(client.Options{Socket: SocketPath(h.ph), Header: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	return at
}

// signIn signs somebody in at the test Cloud.
func (h *cloudHarness) signIn(t *testing.T, who string) *daemonv1beta1.CloudLink {
	t.Helper()
	h.google.Be(who, "example.org")
	began, err := h.link.BeginLogin(t.Context(), &daemonv1beta1.BeginLoginRequest{Address: h.cloud.Address})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.google.Agree(began.GetSignInAddress()); err != nil {
		t.Fatal(err)
	}
	done, err := h.link.FinishLogin(t.Context(), &daemonv1beta1.FinishLoginRequest{Attempt: began.GetAttempt()})
	if err != nil {
		t.Fatal(err)
	}
	return done.GetLink()
}

// To ask who is signed in is a first call as any other: a change can follow it, and the same
// caller hears nothing of whoever signs in later.
func TestWhoAmIBelongsToTheSignInToo(t *testing.T) {
	h := newCloudHarness(t)
	people := &cloudlinktest.People{Cloud: h.cloud, Everybody: []*cloudv1beta1.Person{{Id: "person-x"}}}
	server := httptest.NewServer(people)
	t.Cleanup(server.Close)
	h.cloud.Address = server.URL
	order := &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "person-x"}

	nobodys := dialCloud(t, h, nil)
	if res, err := nobodys.Link.WhoAmI(t.Context(), &daemonv1beta1.WhoAmIRequest{}); err != nil || res.GetLink().GetPersonId() != "" || res.GetLink().GetOrdersOf() != "" {
		t.Errorf("nobody is %v, %v", res, err)
	}
	link := h.signIn(t, "ann@example.org")
	at := dialCloud(t, h, nil)
	if _, err := at.People.EndAccess(t.Context(), order); codeOf(err) != rpc.FailedPrecondition {
		t.Errorf("a change before anything was read: %v", err)
	}
	if _, err := at.People.EndAccess(t.Context(), order); codeOf(err) != rpc.FailedPrecondition {
		t.Errorf("the refusal named the sign-in: %v", err)
	}
	res, err := at.Link.WhoAmI(t.Context(), &daemonv1beta1.WhoAmIRequest{})
	if err != nil || res.GetLink().GetPersonId() != cloudlinktest.PersonID("ann@example.org") || res.GetLink().GetOrdersOf() == "" || res.GetLink().GetOrdersOf() != link.GetOrdersOf() || res.GetLink().GetPersonId() != link.GetPersonId() {
		t.Fatalf("%v, %v", res, err)
	}
	if _, err := at.People.EndAccess(t.Context(), order); err != nil {
		t.Error(err)
	}
	if _, err := h.link.Logout(t.Context(), &daemonv1beta1.LogoutRequest{}); err != nil {
		t.Fatal(err)
	}
	for _, then := range []string{"", "bob@example.org"} {
		if then != "" {
			h.signIn(t, then)
		}
		if res, err := at.Link.WhoAmI(t.Context(), &daemonv1beta1.WhoAmIRequest{}); codeOf(err) != rpc.FailedPrecondition || res != nil {
			t.Errorf("then %q: %v, %v", then, res, err)
		}
	}
	if len(people.Heard) != 1 {
		t.Errorf("the Cloud heard %q", people.Heard)
	}
}

func TestTheDaemonPassesTheCallsForACloudOn(t *testing.T) {
	h := newCloudHarness(t)
	people := &cloudlinktest.People{Cloud: h.cloud, Everybody: []*cloudv1beta1.Person{{Id: "person-x"}}}
	projects := &cloudlinktest.Projects{
		People: people, All: []*cloudv1beta1.Project{{Id: "project-x"}},
		Members: map[string][]*cloudv1beta1.Member{}, Repositories: map[string][]*cloudv1beta1.Repository{},
	}
	tools := &cloudlinktest.McpClients{People: people}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, cloudv1beta1.McpClientServiceName) {
			tools.ServeHTTP(w, req)
			return
		}
		projects.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	h.cloud.Address = server.URL
	at := dialCloud(t, h, nil)

	methods := cloudv1beta1.File_herdsman_cloud_v1beta1_people_proto.Services().ByName("PeopleService").Methods().Len() +
		cloudv1beta1.File_herdsman_cloud_v1beta1_projects_proto.Services().ByName("ProjectService").Methods().Len() +
		cloudv1beta1.File_herdsman_cloud_v1beta1_mcp_proto.Services().ByName("McpClientService").Methods().Len()
	calls := everyCall(t.Context(), at, "person-x")
	if len(calls) != methods || len(h.d.cloudCalls()) != methods {
		t.Errorf("%d calls are tested, and the contract has %d", len(calls), methods)
	}
	for name, err := range calls {
		if codeOf(err) != rpc.Unauthenticated {
			t.Errorf("%s without a sign-in: %v", name, err)
		}
	}
	if heard, asked := h.cloud.Calls(), h.keychain.heard(); len(heard)+len(asked)+len(people.Heard) != 0 {
		t.Errorf("without a sign-in the Cloud heard %q and the keychain %q", heard, asked)
	}

	began, err := h.link.BeginLogin(t.Context(), &daemonv1beta1.BeginLoginRequest{Address: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.google.Agree(began.GetSignInAddress()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.link.FinishLogin(t.Context(), &daemonv1beta1.FinishLoginRequest{Attempt: began.GetAttempt()}); err != nil {
		t.Fatal(err)
	}
	for name, err := range everyCall(t.Context(), at, "person-x") {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	want := []string{"GrantPlatformAdmin person-x", "RevokePlatformAdmin person-x", "EndAccess person-x", "RemovePerson person-x", "PurgePerson person-x", "TakeBackPerson person-x",
		"CreateProject new", "RenameProject project-x other", "AddMember project-x person-x", "AppointProjectAdmin project-x person-x", "DismissProjectAdmin project-x person-x", "RemoveMember project-x person-x",
		"AddRepository project-x h.example/r", "RemoveRepository project-x repository-h.example-r", "AddMcpClient tool https://tool.example/", "RemoveMcpClient mcp_client_0"}
	if !slices.Equal(people.Done, want) || !slices.Equal(people.Heard, []string{"op_1", "op_2", "op_3", "op_4", "op_5", "op_6", "op_7", "op_8", "op_9", "op_10", "op_11", "op_12", "op_13", "op_14", "op_15", "op_16"}) {
		t.Errorf("the Cloud did %q for %q", people.Done, people.Heard)
	}
	h.private()

	// Nobody but a program of this person gets through, and an inspecting daemon only reads.
	people.Heard = nil
	refused := func(what string, at client.Cloud, code rpc.Code) {
		t.Helper()
		for name, err := range everyCall(t.Context(), at, "person-x") {
			if codeOf(err) != code {
				t.Errorf("%s: %s: %v", what, name, err)
			}
		}
	}
	refused("a browser", dialCloud(t, h, http.Header{webSessionHeader: {"s-1"}}), rpc.PermissionDenied)
	for _, procedure := range h.d.cloudCalls() {
		req := httptest.NewRequest(http.MethodPost, procedure.Path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		procedure.Handler.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), browserKey{}, true)))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s by itself answers a browser with %d", procedure.Path, w.Code)
		}
	}
	h.stop()
	h.cfg.Inspect = true
	h.start()
	refused("inspect mode", at, rpc.FailedPrecondition)
	if len(people.Heard) != 0 {
		t.Errorf("the Cloud heard %q", people.Heard)
	}
}
