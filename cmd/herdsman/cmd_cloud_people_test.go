package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const (
	annID = "person-ann@example.org"
	bobID = "person-bob@example.org"
)

// typist is a terminal at which somebody types.
type typist struct {
	io.Reader
	shown *bytes.Buffer
}

func (t typist) Write(p []byte) (int, error) { return t.shown.Write(p) }
func (typist) Close() error                  { return nil }

// peopleDesk is a cloudDesk at which ann is signed in, in a Cloud with a few people.
type peopleDesk struct {
	*cloudDesk
	people *cloudlinktest.People
	asked  bytes.Buffer // what the terminal showed
	types  string       // what the person types there, or "" for no terminal
}

func newPeopleDesk(t *testing.T) *peopleDesk {
	t.Helper()
	k := &peopleDesk{cloudDesk: newCloudDesk(t)}
	active, removed := cloudv1beta1.PersonState_PERSON_STATE_ACTIVE, cloudv1beta1.PersonState_PERSON_STATE_REMOVED
	k.people = &cloudlinktest.People{Cloud: k.cloud, Everybody: []*cloudv1beta1.Person{
		{Id: annID, Email: "ann@example.org", State: active, PlatformAdmin: new(true)},
		{Id: bobID, Email: "Bob@example.org", State: active, PlatformAdmin: new(false)},
		{Id: "person-old", Email: "old@example.org", State: removed},
		{Id: "person-t1", Email: "twin@example.org", State: active},
		{Id: "person-t2", Email: "twin@example.org", State: removed},
	}}
	server := httptest.NewServer(k.people)
	t.Cleanup(server.Close)
	k.cloud.Address = server.URL
	k.want(0, nil, "login", "--address", server.URL)
	return k
}

func (k *peopleDesk) door() cloudDoor {
	return cloudDoor{wait: time.Millisecond,
		dial: func() (client.Cloud, func(), error) { return client.DialCloud(client.Options{Socket: k.socket}) },
		tty: func() (io.ReadWriteCloser, error) {
			if k.types == "" {
				return nil, errors.New("no terminal")
			}
			return typist{strings.NewReader(k.types + "\n"), &k.asked}, nil
		}}
}

// do runs herdsman cloud people and looks for texts in what it prints.
func (k *peopleDesk) do(code int, texts []string, args ...string) string {
	k.t.Helper()
	var out, errs bytes.Buffer
	k.asked.Reset()
	got := runCloudPeople(k.t.Context(), k.door(), args, &out, &errs)
	all := out.String() + errs.String()
	for _, text := range texts {
		if !strings.Contains(all, text) {
			k.t.Errorf("%q lacks %q:\n%s", args, text, all)
		}
	}
	if got != code {
		k.t.Errorf("%q ended with %d, want %d:\n%s", args, got, code, all)
	}
	if code != 2 && !strings.HasPrefix(errs.String(), cloudPeopleBeta) {
		k.t.Errorf("%q does not say that it is a beta: %s", args, errs.String())
	}
	for _, secret := range k.cloud.Secrets() {
		if strings.Contains(all+k.asked.String(), secret) {
			k.t.Errorf("%q shows a token", args)
		}
	}
	return out.String()
}

func (k *peopleDesk) did(want ...string) {
	k.t.Helper()
	if !slices.Equal(k.people.Done, want) {
		k.t.Errorf("the Cloud did %q, want %q", k.people.Done, want)
	}
	k.people.Done = nil
}

func TestCloudPeopleAreListed(t *testing.T) {
	k := newPeopleDesk(t)
	k.people.PageSize, k.people.Changing = 2, 1
	k.people.Everybody[3].Email = "" // Purged.
	k.people.Everybody[4].Email = "a\x1b[2J@example.org"
	lines := strings.Split(k.do(0, nil), "\n")
	for i, want := range []string{"EMAIL ADMIN STATE ID", "ann@example.org yes active " + annID, "Bob@example.org no active " + bobID,
		"old@example.org not told removed person-old", "(purged) not told active person-t1", `"a\x1b[2J@example.org" not told removed person-t2`, ""} {
		if i >= len(lines) || strings.Join(strings.Fields(lines[i]), " ") != want {
			t.Fatalf("line %d is not %q:\n%s", i, want, strings.Join(lines, "\n"))
		}
	}
	var got struct {
		Experimental string
		People       []map[string]any
	}
	if err := json.Unmarshal([]byte(k.do(0, nil, "--json")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Experimental != "cloud-people/0.1.0" || len(got.People) != 5 {
		t.Fatalf("%+v", got)
	}
	if want := map[string]any{"id": annID, "email": "ann@example.org", "state": "active", "platform_admin": true}; !maps.Equal(got.People[0], want) {
		t.Errorf("%v, want %v", got.People[0], want)
	}
	if _, told := got.People[2]["platform_admin"]; told {
		t.Errorf("it tells what the Cloud does not: %v", got.People[2])
	}
	k.people.Changing = 99
	k.do(1, []string{"the list has changed in between"})
	k.people.Changing, k.people.Everybody = 0, nil
	k.do(0, []string{"The Cloud shows you nobody."})
	if out := k.do(0, nil, "--json"); !strings.Contains(out, `"people":[]`) {
		t.Error(out)
	}
}

func TestCloudPeopleOrders(t *testing.T) {
	k := newPeopleDesk(t)
	for _, c := range []struct{ verb, did, says string }{
		{"end-access", "EndAccess", "Every sign-in of Bob@example.org (" + bobID + ") has ended. They can sign in again."},
		{"make-admin", "GrantPlatformAdmin", " is an admin of the Cloud."},
		{"dismiss-admin", "RevokePlatformAdmin", " is not an admin of the Cloud any more."},
		{"remove", "RemovePerson", "they cannot sign in again until take-back."},
		{"take-back", "TakeBackPerson", " can sign in again. What was purged does not come back."},
	} {
		k.do(0, []string{c.says, "it counts from now on"}, c.verb, "bob@EXAMPLE.org")
		k.did(c.did + " " + bobID)
		k.do(0, []string{c.says}, c.verb, bobID)
		k.did(c.did + " " + bobID)
		if len(k.asked.String()) != 0 {
			t.Errorf("%s asked %q", c.verb, k.asked.String())
		}
	}
	if len(k.people.Heard) != 10 || len(slices.Compact(slices.Sorted(slices.Values(k.people.Heard)))) != 10 {
		t.Errorf("two orders have one id: %q", k.people.Heard)
	}

	if out := k.do(0, nil, "end-access", bobID, "--json"); !strings.Contains(out, `"safe":false`) {
		t.Error(out)
	}
	k.did("EndAccess " + bobID)
	k.people.Safe = true
	var got map[string]any
	out := k.do(0, nil, "--json", "end-access", bobID, "--operation", "op_mine")
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	person, _ := got["person"].(map[string]any)
	if got["experimental"] != "cloud-people/0.1.0" || got["order"] != "end-access" || got["operation_id"] != "op_mine" || got["safe"] != true || person["id"] != bobID || person["email"] != "Bob@example.org" || len(got) != 5 {
		t.Error(out)
	}
	k.did("EndAccess " + bobID)
	k.do(0, nil, "end-access", bobID, "--operation", "op_mine")
	k.did()
	k.do(1, []string{"this operation id came before with another request"}, "remove", bobID, "--operation", "op_mine")
	k.did()
}

func TestCloudPeopleAreNamedWithoutADoubt(t *testing.T) {
	k := newPeopleDesk(t)
	k.do(1, []string{"nobody whom you may see", "herdsman cloud people\n"}, "end-access", "eve@example.org")
	k.do(1, []string{"nobody whom you may see"}, "end-access", "Person-Old")
	k.do(1, []string{"2 people have the email", "person-t1 (active), person-t2 (removed)"}, "end-access", "twin@example.org")
	k.did()
	k.do(0, nil, "end-access", "person-t2")
	k.did("EndAccess person-t2")
}

func TestCloudPeopleAsksBeforeWhatCannotBeUndone(t *testing.T) {
	k := newPeopleDesk(t)
	k.do(1, []string{"has not been removed", "herdsman cloud people remove " + bobID}, "purge", bobID)
	k.do(1, []string{"there is no terminal to ask at", "--yes"}, "purge", "person-old")
	for _, no := range []string{"n", "y", "YES"} {
		k.types = no
		k.do(1, []string{"nothing was done"}, "purge", "person-old")
	}
	k.did()
	k.types = "yes"
	k.do(0, []string{"The usage, the keys, the email and the texts of old@example.org (person-old) are deleted."}, "purge", "person-old")
	if text := k.asked.String(); !strings.Contains(text, "old@example.org (person-old) at "+k.cloud.Address) || !strings.Contains(text, "Nobody can bring them back") {
		t.Errorf("asked %q", text)
	}
	k.did("PurgePerson person-old")
	k.types = ""
	k.do(0, nil, "purge", "person-t2", "--yes")
	k.did("PurgePerson person-t2")

	// Nobody can undo these for themselves.
	for _, c := range [][2]string{{"dismiss-admin", "RevokePlatformAdmin"}, {"remove", "RemovePerson"}} {
		k.do(1, []string{"there is no terminal to ask at"}, c[0], "ann@example.org")
		k.did()
		k.types = "yes"
		k.do(0, nil, c[0], "ann@example.org")
		if !strings.Contains(k.asked.String(), "This is you.") {
			t.Errorf("%s asked %q", c[0], k.asked.String())
		}
		k.did(c[1] + " " + annID)
		k.types = ""
	}
}

// A lost answer is asked for again with the same order, and that is done once.
func TestCloudPeopleOrdersAreDoneOnce(t *testing.T) {
	k := newPeopleDesk(t)
	k.people.Lost = 2
	k.do(0, []string{"Every sign-in of Bob@example.org"}, "end-access", bobID)
	k.did("EndAccess " + bobID)
	if ids := slices.Compact(slices.Clone(k.people.Heard)); len(ids) != 1 || len(k.people.Heard) < 3 {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}

	k.people.Lost, k.people.Heard = 1000, nil
	k.do(1, []string{"it is not known whether the Cloud did it", "herdsman cloud people end-access " + bobID + " --operation op_"}, "end-access", bobID)
	if ids := slices.Compact(slices.Clone(k.people.Heard)); len(ids) != 1 {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}
	k.people.Lost = 0
	k.do(0, nil, "end-access", bobID, "--operation", k.people.Heard[0])
	k.did("EndAccess " + bobID)

	// Whoever ends their own access hears no answer to the second try.
	k.people.Lost = 1
	k.do(1, []string{"it is not known whether the Cloud did it"}, "end-access", annID)
	k.did("EndAccess " + annID)
}

// What is not known is said, and what is known to have failed is not called unknown.
func TestTheEndOfAnOrder(t *testing.T) {
	down := &rpc.NotRunningError{Socket: "s", Err: errors.New("down")}
	lost, denied := rpc.Errorf(rpc.Unavailable, "no answer"), refusalOf(t, "denied")
	for _, c := range []struct {
		what    string
		answers []error
		unknown bool
		tries   int
	}{
		{"it never went out", []error{down}, false, 1},
		{"the daemon ended in between", []error{lost, down, down}, true, 3},
		{"the daemon came back", []error{lost, down, nil}, false, 3},
		{"no right to it", []error{denied}, false, 1},
		{"an order that took away the right to it", []error{lost, denied}, true, 2},
	} {
		tries := 0
		_, err := cloudDoor{wait: time.Millisecond}.order(t.Context(), func(context.Context) (*cloudv1beta1.Change, error) {
			tries++
			return nil, c.answers[tries-1]
		})
		if last := c.answers[len(c.answers)-1]; errors.Is(err, errUnknownEnd) != c.unknown || tries != c.tries || (err == nil) != (last == nil) {
			t.Errorf("%s: %v after %d tries", c.what, err, tries)
		}
	}
}

func TestCloudPeopleSaysWhyTheCloudRefuses(t *testing.T) {
	k := newPeopleDesk(t)
	for code, says := range map[string]string{
		"denied":              "or you may not do this",
		"last_platform_admin": "Make somebody else an admin first: herdsman cloud people make-admin",
		"not_removed":         "has not been removed",
		"unavailable":         "nothing was done",
	} {
		k.people.Heard = nil
		k.people.Refusal = refusalOf(t, code)
		out := k.do(1, []string{says}, "end-access", bobID)
		if strings.Contains(out, "PLANTED") {
			t.Errorf("%s: the words of the Cloud are shown: %s", code, out)
		}
		if code != "unavailable" && len(k.people.Heard) != 1 {
			t.Errorf("%s was asked %d times", code, len(k.people.Heard))
		}
	}
	k.did()
	k.want(0, nil, "logout")
	k.do(1, []string{"nobody is signed in to a Cloud", "herdsman cloud login --address"})
	k.do(1, []string{"nobody is signed in to a Cloud"}, "end-access", bobID)
}

// endless is a list whose pages lead nowhere.
type endless struct {
	cloudv1beta1.PeopleService
	page *cloudv1beta1.ListPeopleResponse
}

func (e endless) ListPeople(context.Context, *cloudv1beta1.ListPeopleRequest) (*cloudv1beta1.ListPeopleResponse, error) {
	return e.page, nil
}

func TestAListOfPeopleThatDoesNotEnd(t *testing.T) {
	for _, page := range []*cloudv1beta1.ListPeopleResponse{
		{NextPageToken: "x"}, {NextPageToken: "x", People: []*cloudv1beta1.Person{{Id: "a"}}},
	} {
		if all, err := onePass(t.Context(), endless{page: page}); err == nil {
			t.Errorf("%v ended with %v", page, all)
		}
	}
}

func refusalOf(t *testing.T, code string) error {
	t.Helper()
	failure := rpc.Errorf(rpc.FailedPrecondition, "PLANTED")
	if err := failure.AddDetail(&corev1.Error{Code: code, Message: "PLANTED"}); err != nil {
		t.Fatal(err)
	}
	return failure
}

func TestCloudPeopleUsage(t *testing.T) {
	never := cloudDoor{dial: func() (client.Cloud, func(), error) {
		t.Error("the daemon was asked")
		return client.Cloud{}, nil, errors.New("no")
	}}
	for _, args := range [][]string{
		{"list"}, {"end-access"}, {"end-access", ""}, {"end-access", "a", "b"}, {"fly", "a"}, {"--yes"}, {"--operation", "op_x"},
		{"end-access", "a", "--yes"}, {"end-access", "a", "--operation", "two words"}, {"end-access", "a", "--operation", strings.Repeat("a", 65)},
		{"end-access", "a", "--token", "PLANTED"},
	} {
		var out, errs bytes.Buffer
		if code := runCloudPeople(t.Context(), never, args, &out, &errs); code != 2 || strings.Contains(errs.String(), "PLANTED") {
			t.Errorf("%q ended with %d: %s", args, code, errs.String())
		}
	}
	var out, errs bytes.Buffer
	if code := runCloudPeople(t.Context(), never, []string{"end-access", "--help"}, &out, &errs); code != 0 || out.String() != cloudPeopleHelp {
		t.Errorf("%d %s", code, errs.String())
	}
	for verb := range personOrders {
		if !strings.Contains(cloudPeopleHelp, "herdsman cloud people "+verb+" <email|id>") || !strings.Contains(cloudPeopleHelp, "\n  "+verb+" ") {
			t.Errorf("the help does not explain %s", verb)
		}
	}
	// The command itself has it beside the others, and hides the listed secrets in it.
	out.Reset()
	if err := run([]string{"cloud", "people", "--help"}, &out, io.Discard); err != nil || out.String() != cloudPeopleHelp {
		t.Errorf("%v %s", err, out.String())
	}
	if rawOutput([]string{"cloud", "people"}) || !rawOutput([]string{"cloud", "serve"}) {
		t.Error("the streams of herdsman cloud")
	}
}
