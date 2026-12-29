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
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const (
	annID = "person-ann-at-example.org"
	bobID = "person-bob-at-example.org"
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
	errs   string       // what the last command said beside its output
	types  string       // what the person types there, or "" for no terminal
}

// owner is the second part of the orders of whoever is signed in.
func (k *peopleDesk) owner() string {
	k.t.Helper()
	at, done, err := k.door().dial()
	if err != nil {
		k.t.Fatal(err)
	}
	defer done()
	got, err := at.Link.WhoAmI(k.t.Context(), &daemonv1beta1.WhoAmIRequest{})
	if err != nil || got.GetLink().GetOrdersOf() == "" {
		k.t.Fatal(got, err)
	}
	return got.GetLink().GetOrdersOf()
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
	k.want(0, nil, "login", "--url", server.URL)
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
	got := cloudThings["people"].run(k.t.Context(), k.door(), args, &out, &errs)
	k.errs = errs.String()
	all := out.String() + k.errs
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
		{"end-access", "EndAccess", "the order to end every sign-in of Bob@example.org (" + bobID + ").\n"},
		{"make-admin", "GrantPlatformAdmin", "the order to grant the Cloud admin role to Bob@example.org ("},
		{"dismiss-admin", "RevokePlatformAdmin", "the order to revoke the Cloud admin role of Bob@example.org ("},
		{"remove", "RemovePerson", "the order to remove Bob@example.org ("},
		{"take-back", "TakeBackPerson", " may sign in again. What was purged does not come back.\n"},
	} {
		k.do(0, []string{c.says, notSafeYet}, c.verb, "bob@EXAMPLE.org")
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
	if got["experimental"] != "cloud-people/0.1.0" || got["order"] != "people end-access" || got["repeated"] != true || got["operation_id"] != "op_mine" || got["operation"] != "op_mine@"+k.owner() || got["safe"] != true || person["id"] != bobID || person["email"] != "Bob@example.org" || len(got) != 7 {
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
	k.do(1, []string{"2 people are called twin@example.org", "id:person-t1 (active), id:person-t2 (removed)"}, "end-access", "twin@example.org")
	k.do(1, []string{"nobody whom you may see"}, "end-access", "\u0130@example.org") // Two letters for others, one for a Cloud.
	k.people.Everybody[2].Email = "k@example.org"
	k.do(1, []string{"nobody whom you may see"}, "end-access", "\u212a@example.org") // The sign for kelvin, not a K.
	for _, neither := range []string{"https://me:PLANTED@h.example/r", "me:PLANTED@h.example", "PLANTED name", "id:PLANTED@h.example", "id:", "PLANTED\x1b[2J"} {
		if k.do(1, []string{"neither an email address nor an id"}, "end-access", neither); strings.Contains(k.errs, "PLANTED") {
			t.Errorf("%q is repeated: %s", neither, k.errs)
		}
	}
	k.did()
	k.do(0, nil, "end-access", "person-t2")
	k.did("EndAccess person-t2")
	k.do(0, nil, "end-access", "id:person-t1")
	k.did("EndAccess person-t1")
}

func TestCloudPeopleAsksBeforeWhatCannotBeUndone(t *testing.T) {
	k := newPeopleDesk(t)
	k.do(1, []string{"has not been removed", "herdsman cloud people remove id:" + bobID}, "purge", bobID)
	k.do(1, []string{"there is no terminal to ask at", "--yes"}, "purge", "person-old")
	for _, no := range []string{"n", "y", "YES"} {
		k.types = no
		k.do(1, []string{"nothing was done"}, "purge", "person-old")
	}
	k.did()
	k.types = "yes"
	k.do(0, []string{"The Cloud recorded the order to purge old@example.org (person-old): their usage"}, "purge", "person-old")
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

// Somebody is themselves by the id. Their email at the Cloud can be a newer one than the
// daemon has.
func TestAPersonIsThemselvesUnderANewEmail(t *testing.T) {
	k := newPeopleDesk(t)
	k.people.Everybody[0].Email = "ann.new@example.org"
	k.people.Everybody[1].Email = "ann@example.org" // It went to somebody else.
	for _, verb := range []string{"dismiss-admin", "remove"} {
		for _, me := range []string{annID, "ann.new@example.org"} {
			k.do(1, []string{"there is no terminal to ask at"}, verb, me)
		}
	}
	k.did()
	k.do(0, nil, "remove", "ann@example.org")
	k.did("RemovePerson " + bobID)

	// A daemon that does not tell the id leaves the question open.
	for id, asks := range map[string]bool{"": true, annID: true, bobID: false} {
		err := k.door().agree(t.Context(), &daemonv1beta1.CloudLink{PersonId: id, Email: "x@example.org"}, "remove", personOrders["remove"], k.people.Everybody[0])
		if (err != nil) != asks {
			t.Errorf("signed in as %q: %v", id, err)
		}
	}
}

// A lost answer is asked for again with the same order, and that is done once.
func TestCloudPeopleOrdersAreDoneOnce(t *testing.T) {
	k := newPeopleDesk(t)
	k.people.Lost = 2
	k.do(0, []string{"every sign-in of Bob@example.org"}, "end-access", bobID)
	k.did("EndAccess " + bobID)
	if ids := slices.Compact(slices.Clone(k.people.Heard)); len(ids) != 1 || len(k.people.Heard) < 3 {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}

	k.people.Still(func() { k.people.Lost, k.people.Heard = 1000, nil })
	k.do(1, []string{"it is not known whether the Cloud did it", "herdsman cloud people end-access id:" + bobID + " --operation op_"}, "end-access", bobID)
	if ids := slices.Compact(slices.Clone(k.people.Heard)); len(ids) != 1 {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}
	k.people.Still(func() { k.people.Lost = 0 })
	k.do(0, nil, "end-access", bobID, "--operation", k.people.Heard[0])
	k.did("EndAccess " + bobID)

	// Whoever ends their own access hears no answer to the second try.
	k.people.Still(func() { k.people.Lost = 1 })
	k.do(1, []string{"it is not known whether the Cloud did it"}, "end-access", annID)
	k.did("EndAccess " + annID)
}

// The Cloud does the order, its answer is lost, and then it refuses every try. This goes
// through the client's own tries, so the command sees one error.
func TestARefusalDoesNotHideALostAnswer(t *testing.T) {
	k := newPeopleDesk(t)
	for _, code := range []string{"denied", "not_signed_in", "too_many", "unavailable", "full", "closed"} {
		k.people.Still(func() { k.people.Lost, k.people.Refusal = 1, refusalOf(t, code) })
		k.do(1, []string{"it is not known whether the Cloud did it", "--operation op_"}, "dismiss-admin", bobID)
		if strings.Contains(k.errs, "nothing was") || strings.Contains(k.errs, "nothing more was") {
			t.Errorf("%s: %s", code, k.errs)
		}
		k.did("RevokePlatformAdmin " + bobID)
		k.people.Refusal = refusalOf(t, code)
		if code == "not_signed_in" { // The daemon has forgotten the session by now.
			k.people.Refusal = nil
			k.want(0, nil, "login", "--url", k.cloud.Address)
			continue
		}
		if k.do(1, nil, "dismiss-admin", bobID); strings.Contains(k.errs, errUnknownEnd.Error()) {
			t.Errorf("%s by itself: %s", code, k.errs)
		}
		k.did()
		k.people.Refusal = nil
	}
}

// Every order needs a whole answer. A new one is in this test by itself.
func TestAnEmptyAnswerIsNoSuccess(t *testing.T) {
	k := newProjectsDesk(t)
	k.people.Bare = true
	orders := [][]string{{"projects", "create", "New"}, {"projects", "rename", "The API", "New"}, {"repositories", "add", "https://h.example/r", "--project", "The API"}, {"repositories", "remove", "repository-api", "--project", "The API"}}
	orders = append(orders, []string{"ai-tools", "add", "New", "--redirect", "https://new.example/back"}, []string{"ai-tools", "remove", "One"})
	for verb := range personOrders {
		orders = append(orders, []string{"people", verb, "person-old"})
	}
	for _, verb := range []string{"add", "remove", "make-admin", "dismiss-admin"} {
		orders = append(orders, []string{"members", verb, "person-old", "--project", "The API"})
	}
	all := ordersInTheHelp()
	for _, order := range all {
		if !slices.ContainsFunc(orders, func(o []string) bool { return o[0]+" "+o[1] == order }) {
			t.Errorf("no test for %s", order)
		}
	}
	if len(all) != len(orders) {
		t.Errorf("%d orders in the help, and %d here", len(all), len(orders))
	}
	k.types = "yes"
	for _, args := range orders {
		var out, errs bytes.Buffer
		if code := cloudThings[args[0]].run(t.Context(), k.door(), args[1:], &out, &errs); code != 1 || out.Len() != 0 || !strings.Contains(errs.String(), errUnknownEnd.Error()) {
			t.Errorf("%q ended with %d: %s%s", args, code, &out, &errs)
		}
	}
	k.did()
}

// The printed line is for whoever began the order. Anybody else is refused before anything
// goes out, and what the Cloud says to a second time is not said to be so now.
func TestAnOrderIsGivenAgainByWhoeverBeganIt(t *testing.T) {
	k := newPeopleDesk(t)
	k.people.Lost = 1000
	k.do(1, []string{errUnknownEnd.Error()}, "take-back", "person-old")
	_, again, found := strings.Cut(k.errs, "\n  herdsman cloud people ")
	line := strings.Fields(again)
	if !found || len(line) != 4 || line[1] != "id:person-old" || !strings.Contains(line[3], "@") || strings.Contains(line[3], "ann") {
		t.Fatalf("%q", k.errs)
	}
	k.people.Still(func() { k.people.Lost = 0 })
	k.did("TakeBackPerson person-old")
	k.do(0, nil, "remove", "person-old") // Somebody changes it since.
	k.did("RemovePerson person-old")
	heard := len(k.people.Heard)

	k.want(0, nil, "logout")
	if k.do(1, []string{"nobody is signed in to a Cloud"}, line...); strings.Contains(k.errs, "another person") {
		t.Errorf("nobody is called another person: %s", k.errs)
	}
	k.google.Be("bob@example.org", "example.org")
	k.want(0, nil, "login", "--url", k.cloud.Address)
	k.do(1, []string{"this order was begun by another person", "nothing was sent"}, line...)
	if len(k.people.Heard) != heard {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}
	k.want(0, nil, "logout")
	k.google.Be("ann@example.org", "example.org")
	k.want(0, nil, "login", "--url", k.cloud.Address)
	out := k.do(0, []string{"The Cloud recorded that old@example.org (person-old) may sign in again.", "That can be from before. See what counts now with: herdsman cloud people\n"}, line...)
	k.did()
	if again := k.do(0, nil, append(line, "--json")...); !strings.Contains(again, `"repeated":true`) || strings.Contains(out, "repeated") {
		t.Error(again)
	}
	// What a script gets is as safe as the printed line.
	var first struct {
		Operation string `json:"operation"`
	}
	if out := k.do(0, nil, "end-access", bobID, "--json"); strings.Contains(out, "repeated") || json.Unmarshal([]byte(out), &first) != nil || !strings.HasSuffix(first.Operation, "@"+k.owner()) {
		t.Error(out)
	}
	k.want(0, nil, "logout")
	k.google.Be("bob@example.org", "example.org")
	k.want(0, nil, "login", "--url", k.cloud.Address)
	k.do(1, []string{"this order was begun by another person"}, "end-access", bobID, "--operation", first.Operation)
}

// Whoever took away their own right is refused when they ask again, and that is no proof
// that the order was not done.
func TestARefusalOfARepeatedOrderLeavesTheDoubt(t *testing.T) {
	k := newProjectsDesk(t)
	const doubt = "Whether the Cloud did the order before is still not known"
	for _, code := range []string{"denied", "unavailable"} {
		k.people.Refusal = refusalOf(t, code)
		k.give(1, []string{"projects create: on this attempt: ", doubt}, "projects", "create", "x", "--operation", "op_1")
		k.do(1, []string{"people end-access: on this attempt: ", doubt}, "end-access", bobID, "--operation", "op_1")
		if k.do(1, nil, "end-access", bobID); strings.Contains(k.errs, doubt) {
			t.Errorf("a first order: %s", k.errs)
		}
	}
	k.people.Refusal = nil
	k.do(1, []string{doubt}, "end-access", "id:person-gone", "--operation", "op_1") // The list has them no more.
	k.want(0, nil, "logout")
	k.do(1, []string{"nobody is signed in", doubt}, "end-access", bobID, "--operation", "op_1")
}

// The Cloud does the order, and a proxy answers in its place with a page. A server
// without the call answers alike, so both are named, and that nothing was done is not said.
func TestAPageOfAProxyIsNoRefusal(t *testing.T) {
	k := newProjectsDesk(t)
	k.people.Page, k.people.Lost = true, 1000
	k.do(1, []string{errUnknownEnd.Error(), "older, or something else answered in its place", "herdsman cloud people end-access id:" + bobID + " --operation op_"}, "end-access", bobID)
	if strings.Contains(k.errs, "nothing was") {
		t.Error(k.errs)
	}
	k.did("EndAccess " + bobID)
	k.give(1, []string{errUnknownEnd.Error()}, "projects", "create", "New")
	k.people.Lost = 1
	k.do(0, nil, "end-access", bobID) // The second try of the command gets the answer.
}

// A success can be the answer to an earlier try, and somebody can have changed it since. So
// each text says what the Cloud wrote down, and none how it is now. An order that the help
// has and this table has not fails.
func TestWhatIsSaidAfterAnOrder(t *testing.T) {
	const bob, api = "Bob@example.org (" + bobID + ")", "the project The API (project-1)"
	// anyway says that the server takes the order also when there is nothing to change, and then
	// a receipt proves no more than the order. The tests with the real commands try each one.
	says := map[string]struct {
		text   string
		anyway bool
	}{
		"people end-access":     {"the order to end every sign-in of " + bob + ".", true},                                                                        // without a sign-in
		"people remove":         {"the order to remove " + bob + ".", true},                                                                                      // removed before
		"people take-back":      {"that " + bob + " may sign in again. What was purged does not come back.", false},                                              // ErrNotRemoved
		"people purge":          {"the order to purge old@example.org (person-old): their usage, keys, email and texts.", true},                                  // purged before
		"people make-admin":     {"the order to grant the Cloud admin role to " + bob + ".", true},                                                               // an admin before
		"people dismiss-admin":  {"the order to revoke the Cloud admin role of " + bob + ".", true},                                                              // never an admin
		"projects create":       {"the new project New (project-new3). Add people with: herdsman cloud members add <email|id> --project id:project-new3", false}, // always a new one
		"projects rename":       {"the order to rename the project Web's (project-2). The name that came back: Site", true},                                      // the same name
		"members add":           {"that " + bob + " was put into " + api + ", as a member.", false},                                                              // ErrExists
		"members remove":        {"that old@example.org (person-old) was taken out of " + api + ".", false},                                                      // ErrDenied
		"members make-admin":    {"that old@example.org (person-old) was made an admin of " + api + ".", false},                                                  // ErrExists
		"members dismiss-admin": {"that ann@example.org (" + annID + ") was dismissed as an admin of " + api + ".", false},                                       // ErrDenied
		"repositories add":      {"that the repository h.example/r (repository-h.example-r) was linked to " + api + ".", false},                                  // ErrExists
		"repositories remove":   {"that the repository git.example.org/team/api (repository-api) was taken out of " + api + ".", false},                          // ErrDenied
		"ai-tools add":          {"the new AI tool New, with the client id mcp_client_1", false},                                                                 // ErrExists
		"ai-tools remove":       {"that the AI tool One (mcp_client_a) was removed, with every access that people gave it.", false},                              // ErrDenied
	}
	words := map[string][]string{
		"people purge": {"person-old", "--yes"}, "projects create": {"New"}, "projects rename": {"Web's", "Site"}, "members add": {bobID}, "members dismiss-admin": {annID},
		"repositories add": {"https://h.example/r"}, "repositories remove": {"repository-api"},
		"ai-tools add": {"New", "--redirect", "https://new.example/back"}, "ai-tools remove": {"One"},
	}
	if notSafeYet != "herdsman: the Cloud does not say yet that this is also kept outside its server, so an older copy of its database would not have it." {
		t.Errorf("the warning beside it is another one, and may not say how it is now: %s", notSafeYet)
	}
	for _, order := range ordersInTheHelp() {
		text := says[order].text
		if text == "" {
			t.Errorf("no text for %s", order)
			continue
		}
		if strings.HasPrefix(text, "the order to ") != says[order].anyway {
			t.Errorf("%s says %q, and the server takes it with nothing to change: %t", order, text, says[order].anyway)
		}
		thing, verb, _ := strings.Cut(order, " ")
		args := append([]string{verb}, words[order]...)
		if len(args) == 1 {
			args = append(args, map[string]string{"people": bobID, "members": "person-old"}[thing])
		}
		see := "herdsman cloud " + thing
		if thing == "members" || thing == "repositories" {
			args = append(args, "--project", "project-1")
			see += " --project id:project-1"
		}
		for _, more := range []string{"", "\nThat can be from before. See what counts now with: " + see} {
			k := newProjectsDesk(t)
			if more != "" {
				args = append(args, "--operation", "op_1")
			}
			var out, errs bytes.Buffer
			code := cloudThings[thing].run(t.Context(), k.door(), args, &out, &errs)
			if want := "The Cloud recorded " + text + more + "\n"; code != 0 || out.String() != want {
				t.Errorf("%q ended with %d and says\n%swant\n%s%s", args, code, out.String(), want, errs.String())
			}
		}
		for _, now := range []string{"now", "is", "are", "can", "cannot", "has", "have", "any more"} {
			if strings.Contains(" "+strings.NewReplacer(".", " ", ",", " ").Replace(text)+" ", " "+now+" ") {
				t.Errorf("%s says how it is: %s", order, text)
			}
		}
	}
}

// ordersInTheHelp are all of them, as "people remove".
func ordersInTheHelp() (orders []string) {
	for name, thing := range cloudThings {
		for line := range strings.Lines(thing.help) {
			if words := strings.Fields(line); len(words) > 3 && words[0] == "herdsman" && !strings.HasPrefix(words[3], "[") && !strings.HasPrefix(words[3], "-") {
				orders = append(orders, name+" "+words[3])
			}
		}
	}
	return orders
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space") }

// Output that got nowhere is no success, of a list and of an order, as a table and as JSON.
func TestCloudOutputThatIsLost(t *testing.T) {
	k := newProjectsDesk(t)
	for name := range cloudThings {
		for _, more := range [][]string{nil, {"--json"}} {
			args := more
			if name == "members" {
				args = append([]string{"--project", "The API"}, more...)
			}
			door := k.door()
			if name == "ai-tools" {
				door = newToolsDesk(t).door()
			}
			var errs bytes.Buffer
			if code := cloudThings[name].run(t.Context(), door, args, fullDisk{}, &errs); code != 1 || !strings.Contains(errs.String(), "could not be written") {
				t.Errorf("%s %q ended with %d: %s", name, args, code, &errs)
			}
		}
	}
	for _, args := range [][]string{{"end-access", bobID}, {"end-access", bobID, "--json"}} {
		var errs bytes.Buffer
		if code := cloudThings["people"].run(t.Context(), k.door(), args, fullDisk{}, &errs); code != 1 || !strings.Contains(errs.String(), "The Cloud did what was asked") {
			t.Errorf("%q ended with %d: %s", args, code, &errs)
		}
	}
}

// What is not known is said, and what is known to have failed is not called unknown.
func TestTheEndOfAnOrder(t *testing.T) {
	down := &rpc.NotRunningError{Socket: "s", Err: errors.New("down")}
	lost, denied := rpc.Errorf(rpc.Unavailable, "no answer"), refusalOf(t, "denied")
	empty := errors.New("no error, and no change either")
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
		{"an order that took away the sign-in", []error{lost, refusalOf(t, "not_signed_in")}, true, 2},
		{"nobody signed in", []error{refusalOf(t, "not_signed_in")}, false, 1},
		{"another sign-in", []error{lost, rpc.Errorf(rpc.FailedPrecondition, "another")}, true, 2},
		{"too many", []error{refusalOf(t, "too_many")}, false, 1},
		{"then too many", []error{lost, refusalOf(t, "too_many"), refusalOf(t, "too_many")}, true, 3},
		{"then unavailable", []error{lost, refusalOf(t, "unavailable"), refusalOf(t, "unavailable")}, true, 3},
		{"then full", []error{lost, refusalOf(t, "full"), refusalOf(t, "full")}, true, 3},
		{"then closed", []error{lost, refusalOf(t, "closed"), refusalOf(t, "closed")}, true, 3},
		{"then too many, and then it is done", []error{lost, refusalOf(t, "too_many"), nil}, false, 3},
		{"an empty answer", []error{empty, empty, empty}, true, 3},
		{"an empty answer, and then a refusal", []error{empty, denied}, true, 2},
	} {
		tries := 0
		_, err := cloudDoor{wait: time.Millisecond}.order(t.Context(), func(context.Context) (*cloudv1beta1.Change, error) {
			tries++
			if err := c.answers[tries-1]; err != nil && err != empty {
				return nil, err
			} else if err == empty {
				return nil, nil
			}
			return &cloudv1beta1.Change{}, nil
		})
		if last := c.answers[len(c.answers)-1]; errors.Is(err, errUnknownEnd) != c.unknown || tries != c.tries || (err == nil) != (last == nil) {
			t.Errorf("%s: %v after %d tries", c.what, err, tries)
		} else if c.unknown && strings.Contains(err.Error(), "nothing was done") {
			t.Errorf("%s: %v", c.what, err)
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
	k.do(1, []string{"nobody is signed in to a Cloud", "herdsman cloud login --url"})
	k.do(1, []string{"nobody is signed in to a Cloud"}, "end-access", bobID)
}

func TestAListThatDoesNotEnd(t *testing.T) {
	for _, rows := range [][]string{nil, {"a"}} {
		if all, err := onePass(t.Context(), func(context.Context, string) ([]string, string, error) { return rows, "x", nil }); err == nil {
			t.Errorf("%v ended with %v", rows, all)
		}
	}
}

func refusalOf(t *testing.T, code string) error {
	t.Helper()
	failure := rpc.Errorf(rpc.FailedPrecondition, "PLANTED")
	if slices.Contains([]string{"too_many", "unavailable", "full", "closed"}, code) {
		failure.Message += "; nothing was done" // As the daemon says it for these.
	}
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
		{"end-access", "a", "--yes"}, {"end-access", "a", "--operation", "two words"}, {"end-access", "a", "--operation", ""}, {"end-access", "a", "--operation="}, {"end-access", "a", "--operation", "op_1@"}, {"end-access", "a", "--operation", "op_1@x"}, {"end-access", "a", "--operation", strings.Repeat("a", 65)},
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
