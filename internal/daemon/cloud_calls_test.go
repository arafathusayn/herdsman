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

// peopleCalls makes every call of the service, by its name in the contract.
func peopleCalls(ctx context.Context, s cloudv1beta1.PeopleService, person string) map[string]error {
	out := map[string]error{}
	_, out["ListPeople"] = s.ListPeople(ctx, &cloudv1beta1.ListPeopleRequest{})
	_, out["GrantPlatformAdmin"] = s.GrantPlatformAdmin(ctx, &cloudv1beta1.GrantPlatformAdminRequest{OperationId: "op_1", PersonId: person})
	_, out["RevokePlatformAdmin"] = s.RevokePlatformAdmin(ctx, &cloudv1beta1.RevokePlatformAdminRequest{OperationId: "op_2", PersonId: person})
	_, out["EndAccess"] = s.EndAccess(ctx, &cloudv1beta1.EndAccessRequest{OperationId: "op_3", PersonId: person})
	_, out["RemovePerson"] = s.RemovePerson(ctx, &cloudv1beta1.RemovePersonRequest{OperationId: "op_4", PersonId: person})
	_, out["PurgePerson"] = s.PurgePerson(ctx, &cloudv1beta1.PurgePersonRequest{OperationId: "op_5", PersonId: person})
	_, out["TakeBackPerson"] = s.TakeBackPerson(ctx, &cloudv1beta1.TakeBackPersonRequest{OperationId: "op_6", PersonId: person})
	return out
}

func dialPeople(t *testing.T, h *cloudHarness, header http.Header) cloudv1beta1.PeopleService {
	t.Helper()
	at, done, err := client.DialCloud(client.Options{Socket: SocketPath(h.ph), Header: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	return at.People
}

func TestTheDaemonPassesTheCallsForPeopleOn(t *testing.T) {
	h := newCloudHarness(t)
	people := &cloudlinktest.People{Cloud: h.cloud, Everybody: []*cloudv1beta1.Person{{Id: "person-x"}}}
	server := httptest.NewServer(people)
	t.Cleanup(server.Close)
	h.cloud.Address = server.URL
	at := dialPeople(t, h, nil)

	methods := cloudv1beta1.File_herdsman_cloud_v1beta1_people_proto.Services().ByName("PeopleService").Methods()
	calls := peopleCalls(t.Context(), at, "person-x")
	if len(calls) != methods.Len() {
		t.Errorf("%d calls are tested, and the contract has %d", len(calls), methods.Len())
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
	for name, err := range peopleCalls(t.Context(), at, "person-x") {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	want := []string{"GrantPlatformAdmin person-x", "RevokePlatformAdmin person-x", "EndAccess person-x", "RemovePerson person-x", "PurgePerson person-x", "TakeBackPerson person-x"}
	if !slices.Equal(people.Done, want) || !slices.Equal(people.Heard, []string{"op_1", "op_2", "op_3", "op_4", "op_5", "op_6"}) {
		t.Errorf("the Cloud did %q for %q", people.Done, people.Heard)
	}
	h.private()

	// Nobody but a program of this person gets through, and an inspecting daemon only reads.
	people.Heard = nil
	refused := func(what string, s cloudv1beta1.PeopleService, code rpc.Code) {
		t.Helper()
		for name, err := range peopleCalls(t.Context(), s, "person-x") {
			if codeOf(err) != code {
				t.Errorf("%s: %s: %v", what, name, err)
			}
		}
	}
	refused("a browser", dialPeople(t, h, http.Header{webSessionHeader: {"s-1"}}), rpc.PermissionDenied)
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
