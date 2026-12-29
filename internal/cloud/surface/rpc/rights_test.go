package rpc_test

import (
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
)

// table is rights.txt as this test reads it, by itself and not with the loader: the cells
// of each action, and the actions that the last admin's rule refuses.
type table struct {
	cells     map[string]map[string]string
	lastAdmin []string
}

func readTable(t *testing.T) table {
	t.Helper()
	raw, err := os.ReadFile("../../access/rights.txt")
	noError(t, err)
	out := table{cells: map[string]map[string]string{}}
	for line := range strings.Lines(string(raw)) {
		f := strings.Fields(line)
		switch {
		case len(f) == 10 && f[0] == "action":
			out.cells[f[1]] = map[string]string{"kind": f[2], "admin": f[4], "lead": f[5], "member": f[6], "owner": f[7], "channels": f[8]}
		case len(f) == 4 && f[0] == "forbid" && f[2] == "last-platform-admin":
			out.lastAdmin = strings.Split(f[3], ",")
		}
	}
	if len(out.cells) < 30 || out.cells["person.read"]["kind"] != "read" || out.cells["usage.send"]["kind"] != "write" || len(out.lastAdmin) == 0 {
		t.Fatalf("the table was not read: %d actions, %v", len(out.cells), out.lastAdmin)
	}
	return out
}

// projects says who is in which project. Nobody and the admin are in none.
var projectOfEach = map[string]string{"lead": "project_orchard", "member": "project_orchard", "target": "project_orchard", "outsider": "project_meadow"}

// allows says what the cells give one person about another. A target is a member too.
func (r table) allows(action, who, whom string) bool {
	cells := r.cells[action]
	if cells == nil || !slices.Contains(strings.Split(cells["channels"], ","), "command") {
		return false
	}
	// Their rights are a thing of their own, which is in no project.
	near := projectOfEach[who] != "" && projectOfEach[who] == projectOfEach[whom] && !strings.HasPrefix(action, "rights.")
	role := map[string]string{"admin": "admin", "lead": "lead", "member": "member", "target": "member", "outsider": "member"}[who]
	return who != "nobody" && (role == "admin" && cells["admin"] == "yes" || near && role != "admin" && cells[role] == "yes" || who == whom && cells["owner"] == "yes")
}

var (
	callers = []string{"nobody", "outsider", "member", "target", "lead", "admin"}
	// changes are the calls about one person, with whether that person has to be removed.
	changes = map[string]bool{"EndAccess": false, "RemovePerson": false, "TakeBackPerson": true, "PurgePerson": true, "GrantPlatformAdmin": false, "RevokePlatformAdmin": false}
)

// actionOf is the one action of a change, from the same table that the guard goes by.
func actionOf(t *testing.T, method string) string {
	t.Helper()
	actions := rpc.Actions["PeopleService/"+method]
	if len(actions) != 1 {
		t.Fatalf("%s has the actions %v", method, actions)
	}
	return actions[0]
}

// Every route is in one of the tests here. One that is added later has to come too.
func TestEveryRouteIsHeldAgainstTheTable(t *testing.T) {
	s, tested := newSite(t), []string{}
	for method := range changes {
		tested = append(tested, "PeopleService/"+method)
	}
	tested = append(tested, "PeopleService/ListPeople", "SessionService/WhoAmI")
	for method := range projectCalls {
		tested = append(tested, "ProjectService/"+method)
	}
	tested = append(tested, "UsageService/ListPeopleUsage", "UsageService/ListProjectUsage", "UsageService/SendProjectRecords")
	tested = append(tested, "McpClientService/ListMcpClients", "McpClientService/AddMcpClient", "McpClientService/RemoveMcpClient")
	tested = append(tested, open...)
	want := map[string]string{}
	for _, name := range tested {
		service, method, _ := strings.Cut(name, "/")
		rule := "open: "
		if actions := rpc.Actions[name]; len(actions) > 0 {
			rule = "signed in: " + strings.Join(actions, ", ")
		}
		want["POST "+binding.Path("herdsman.cloud.v1beta1."+service, method)] = rule
	}
	got := s.guard.Rules()
	for route, rule := range got {
		if want[route] == "" || !strings.HasPrefix(rule, want[route]) {
			t.Errorf("%s has the rule %q, and the test has %q", route, rule, want[route])
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d routes and %d in the tests", len(got), len(want))
	}
}

// open are the calls that need nobody. They answer with something else than "sign in".
var open = []string{"DiscoveryService/Describe", "SessionService/BeginSignIn", "SessionService/Exchange", "SessionService/Renew", "SessionService/Extend", "SessionService/SignOut"}

func TestACallWithoutAPerson(t *testing.T) {
	s := full(t)
	post := func(name, authorization string) *http.Response {
		service, method, _ := strings.Cut(name, "/")
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.server.URL+binding.Path("herdsman.cloud.v1beta1."+service, method), strings.NewReader("{}"))
		noError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		res, err := http.DefaultClient.Do(req)
		noError(t, err)
		noError(t, res.Body.Close())
		return res
	}
	for name, actions := range rpc.Actions {
		served := slices.Contains(slices.Collect(maps.Keys(s.guard.Rules())), "POST "+binding.Path("herdsman.cloud.v1beta1."+strings.Split(name, "/")[0], strings.Split(name, "/")[1]))
		for _, authorization := range []string{"", "Bearer wrong", "Bearer " + s.tokens["admin"].Renewal, "Basic " + s.tokens["admin"].Access} {
			res := post(name, authorization)
			switch {
			case !served && res.StatusCode != http.StatusNotImplemented:
				t.Errorf("%s is not served and answers %d", name, res.StatusCode)
			case served && len(actions) > 0 && (res.StatusCode != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") != "Bearer" || res.Header.Get("Content-Type") != "application/json"):
				t.Errorf("%s with %.10q: %d %v", name, authorization, res.StatusCode, res.Header)
			}
		}
	}
	about, err := cloudv1beta1.NewDiscoveryServiceClient(s.as("nobody"), s.server.URL).Describe(t.Context(), &cloudv1beta1.DescribeRequest{})
	if err != nil || about.GetInstallationId() != "installation_1" || about.GetAddress() != s.Home.String() || about.GetSignIn().GetClientId() != "desktop" || about.GetSignIn().GetDomain() != "example.org" {
		t.Errorf("%v %v", about, err)
	}
}

// What nobody, a member, a project admin and an admin get about each person is what the
// cells of the table say. A refusal changes nothing and is in the audit.
func TestAChangeGoesByTheTable(t *testing.T) {
	rights := readTable(t)
	refusing := full(t)
	granted := 0
	run, wait := together(t)
	defer wait()
	for method, needsRemoved := range changes {
		action := actionOf(t, method)
		for _, who := range callers {
			for _, whom := range []string{"target", "outsider", "lead", "admin", who, "unknown"} {
				if whom == "nobody" {
					continue
				}
				name := method + " by " + who + " about " + whom
				last := whom == "admin" && slices.Contains(rights.lastAdmin, action)
				allowed := whom != "unknown" && rights.allows(action, who, whom) && !last
				if allowed {
					granted++
					run(name, func(t *testing.T) { changeIsMade(t, name, method, action, who, whom, needsRemoved) })
					continue
				}
				want := cloud.Denied
				switch {
				case who == "nobody":
					want = cloud.NotSignedIn
				case last && rights.allows("rights.read", who, whom):
					want = cloud.LastPlatformAdmin
				}
				person := refusing.ids[whom]
				if whom == "unknown" {
					person = "person_unknown"
				}
				before := len(refusing.audit())
				if code, _ := refusing.change(who, method, cloud.NewOperation(), person); code != want {
					t.Errorf("%s: %q, want %q", name, code, want)
				}
				answer := "refused:"
				if whom == "unknown" && rights.allows(action, who, whom) {
					answer = "not-done:" // The rights say yes, and there is nobody.
				}
				lines := refusing.audit()
				if who == "nobody" {
					if len(lines) != before {
						t.Errorf("%s is in the audit", name)
					}
					continue
				}
				if len(lines) == before || !slices.ContainsFunc(lines[:len(lines)-before], func(e entry) bool {
					return e.Actor == refusing.ids[who] && e.Action == action && e.Object == person && strings.HasPrefix(e.Rule, answer)
				}) {
					t.Errorf("%s is not in the audit: %+v", name, lines[:len(lines)-before])
				}
			}
		}
	}
	if granted < 10 {
		t.Errorf("only %d changes were allowed", granted)
	}
	// Whoever was refused about is as before.
	for name := range refusing.tokens {
		if _, err := refusing.sessions(name).WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{}); err != nil {
			t.Errorf("%s was changed: %v", name, err)
		}
	}
}

func changeIsMade(t *testing.T, name, method, action, who, whom string, needsRemoved bool) {
	t.Helper()
	s := full(t)
	if needsRemoved {
		if code, _ := s.change("admin", method, cloud.NewOperation(), s.ids[whom]); code != cloud.NotRemoved {
			t.Errorf("%s before they are removed: %q", name, code)
		}
		if whom == who {
			return // Nobody who was removed can ask.
		}
		if code, _ := s.change("admin", "RemovePerson", cloud.NewOperation(), s.ids[whom]); code != "" {
			t.Fatalf("%s: they cannot be removed: %q", name, code)
		}
	}
	if method == "RevokePlatformAdmin" {
		if code, _ := s.change("admin", "GrantPlatformAdmin", cloud.NewOperation(), s.ids[whom]); code != "" {
			t.Fatalf("%s: they do not get the role: %q", name, code)
		}
	}
	operation := cloud.NewOperation()
	code, change := s.change(who, method, operation, s.ids[whom])
	if code != "" || change == nil || change.GetSafe() {
		t.Fatalf("%s: %q %v", name, code, change)
	}
	if e := s.audit()[0]; e.Actor != s.ids[who] || e.Action != action || e.Object != s.ids[whom] || e.Rule == "" || strings.Contains(e.Rule, ":") {
		t.Errorf("%s has the entry %+v", name, e)
	}
	me, err := s.sessions(whom).WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
	if strings.HasSuffix(method, "PlatformAdmin") {
		// The role counts at once, and the sign-in goes on.
		if err != nil || me.GetPerson().GetPlatformAdmin() != strings.HasPrefix(method, "Grant") {
			t.Errorf("%s: %v %v", name, me, err)
		}
		if page, err := s.page(whom, 0, ""); err != nil || (len(page.GetPeople()) == len(s.ids)) != me.GetPerson().GetPlatformAdmin() {
			t.Errorf("%s: they see %d people, %v", name, len(page.GetPeople()), err)
		}
	} else if cloud.CodeOf(err) != cloud.NotSignedIn {
		t.Errorf("%s: they are still in: %v", name, err)
	}
	if who == whom {
		return
	}
	// The same order does nothing twice, and its id is good for nothing else.
	if code, _ := s.change(who, method, operation, s.ids[whom]); code != "" {
		t.Errorf("%s again: %q", name, code)
	}
	if e := s.audit()[0]; e.Action != action || !strings.HasPrefix(e.Rule, "done-before:") {
		t.Errorf("%s again has the entry %+v", name, e)
	}
	if code, _ := s.change(who, "EndAccess", operation, s.ids["member"]); code != cloud.OperationReused {
		t.Errorf("%s: its id went to somebody else: %q", name, code)
	}
}

// Everybody is listed for whom person.read says yes, and the role is there for whom
// rights.read does.
func TestAListGoesByTheTable(t *testing.T) {
	rights, s := readTable(t), full(t)
	for _, who := range callers {
		page, err := s.people(who).ListPeople(t.Context(), &cloudv1beta1.ListPeopleRequest{})
		if who == "nobody" {
			if cloud.CodeOf(err) != cloud.NotSignedIn {
				t.Errorf("nobody gets %v %v", page, err)
			}
			continue
		}
		noError(t, err)
		type row struct {
			email       string
			known, role bool
		}
		got, want := map[string]row{}, map[string]row{}
		for _, p := range page.GetPeople() {
			got[p.GetId()] = row{p.GetEmail(), p.PlatformAdmin != nil, p.GetPlatformAdmin()}
			if p.GetState() != cloudv1beta1.PersonState_PERSON_STATE_ACTIVE {
				t.Errorf("%s sees %v", who, p)
			}
		}
		for whom, id := range s.ids {
			if rights.allows("person.read", who, whom) {
				known := rights.allows("rights.read", who, whom)
				want[id] = row{s.email(whom), known, known && whom == "admin"}
			}
		}
		if !maps.Equal(got, want) || len(page.GetPeople()) != len(want) || page.GetNextPageToken() != "" {
			t.Errorf("%s sees %v, want %v", who, got, want)
		}
		if !slices.IsSortedFunc(page.GetPeople(), func(a, b *cloudv1beta1.Person) int { return strings.Compare(a.GetId(), b.GetId()) }) {
			t.Errorf("%s: the order is not that of the ids", who)
		}
		me, err := s.sessions(who).WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
		if !rights.allows("person.read", who, who) || !rights.allows("rights.read", who, who) {
			t.Fatal("the table does not let people read themselves, so this test has to change")
		}
		if err != nil || me.GetPerson().GetId() != s.ids[who] || me.GetPerson().PlatformAdmin == nil || me.GetPerson().GetPlatformAdmin() != (who == "admin") {
			t.Errorf("%s is %v %v", who, me, err)
		}
	}
}
