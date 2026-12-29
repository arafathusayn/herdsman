package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/client"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// projectsDesk is a peopleDesk whose Cloud has two projects.
type projectsDesk struct {
	*peopleDesk
	projects *cloudlinktest.Projects
}

func newProjectsDesk(t *testing.T) *projectsDesk {
	t.Helper()
	k := &projectsDesk{peopleDesk: newPeopleDesk(t)}
	member, admin := cloudv1beta1.ProjectRole_PROJECT_ROLE_MEMBER, cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN
	api := &cloudv1beta1.Repository{Id: "repository-api", Address: "git.example.org/team/api"}
	k.projects = &cloudlinktest.Projects{
		People: k.people,
		All: []*cloudv1beta1.Project{
			{Id: "project-1", Name: "The API", MyRole: admin.Enum()},
			{Id: "project-2", Name: "Web's", MyRole: member.Enum()},
			{Id: "project-3", Name: "project-2"}, // Called as another one's id.
		},
		Members: map[string][]*cloudv1beta1.Member{"project-1": {
			{PersonId: annID, Email: "ann@example.org", Role: admin}, {PersonId: "person-old", Email: "old@example.org", Role: member}, {PersonId: "person-hidden", Role: member},
		}},
		Repositories: map[string][]*cloudv1beta1.Repository{"project-1": {api}},
		Mine:         []*cloudv1beta1.ProjectRepository{{Repository: api, ProjectId: "project-1", ProjectName: "The API", LinkGeneration: 3}},
	}
	tools := &cloudlinktest.McpClients{People: k.people, All: []*cloudv1beta1.McpClient{{Id: "mcp_client_a", Name: "One", RedirectUris: []string{"https://one.example/back"}}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, cloudv1beta1.McpClientServiceName) {
			tools.ServeHTTP(w, req)
			return
		}
		k.projects.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	k.want(0, nil, "logout")
	k.cloud.Address = server.URL
	k.want(0, nil, "login", "--url", server.URL)
	return k
}

// give runs herdsman cloud with these words and looks for texts in what it prints.
func (k *projectsDesk) give(code int, texts []string, args ...string) (stdout, stderr string) {
	k.t.Helper()
	var out, errs bytes.Buffer
	got := cloudThings[args[0]].run(k.t.Context(), k.door(), args[1:], &out, &errs)
	all := out.String() + errs.String()
	for _, text := range texts {
		if !strings.Contains(all, text) {
			k.t.Errorf("%q lacks %q:\n%s", args, text, all)
		}
	}
	if got != code || !strings.HasPrefix(errs.String(), cloudProjectsBeta) {
		k.t.Errorf("%q ended with %d, want %d:\n%s", args, got, code, all)
	}
	for _, secret := range append(k.cloud.Secrets(), "PLANTED") {
		if strings.Contains(all, secret) {
			k.t.Errorf("%q shows a secret:\n%s", args, all)
		}
	}
	return out.String(), errs.String()
}

func (k *projectsDesk) lines(want []string, args ...string) {
	k.t.Helper()
	out, _ := k.give(0, nil, args...)
	var got []string
	for line := range strings.Lines(out) {
		got = append(got, strings.Join(strings.Fields(line), " "))
	}
	if !slices.Equal(got, want) {
		k.t.Errorf("%q shows %q, want %q", args, got, want)
	}
}

// same compares the JSON of a command with the JSON that is wanted.
func (k *projectsDesk) same(want string, args ...string) {
	k.t.Helper()
	out, _ := k.give(0, nil, append(args, "--json")...)
	var a, b any
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		k.t.Fatalf("%q: %v\n%s", args, err, out)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		k.t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		k.t.Errorf("%q gives\n%swant\n%s", args, out, want)
	}
}

func TestCloudProjectsAreListed(t *testing.T) {
	k := newProjectsDesk(t)
	k.people.PageSize, k.people.Changing = 1, 1
	k.lines([]string{"NAME YOU ARE ID", "The API admin project-1", "Web's member project-2", "project-2 not in it project-3"}, "projects")
	k.lines([]string{"EMAIL ROLE ID", "ann@example.org admin " + annID, "old@example.org member person-old", "(not shown) member person-hidden"}, "members", "--project", "The API")
	k.lines([]string{"ADDRESS ID", "git.example.org/team/api repository-api"}, "repositories", "--project", "project-1")
	k.lines([]string{"ADDRESS PROJECT ID", "git.example.org/team/api The API repository-api"}, "repositories")

	const head = `{"experimental":"cloud-projects/0.1.0",`
	k.same(head+`"projects":[{"id":"project-1","name":"The API","my_role":"admin"},{"id":"project-2","name":"Web's","my_role":"member"},{"id":"project-3","name":"project-2"}]}`, "projects")
	k.same(head+`"project":{"id":"project-1","name":"The API"},"members":[{"id":"`+annID+`","email":"ann@example.org","role":"admin"},{"id":"person-old","email":"old@example.org","role":"member"},{"id":"person-hidden","email":"","role":"member"}]}`,
		"members", "--project", "project-1")
	k.same(head+`"project":{"id":"project-1","name":"The API"},"repositories":[{"id":"repository-api","address":"git.example.org/team/api"}]}`, "repositories", "--project", "project-1")
	k.same(head+`"repositories":[{"id":"repository-api","address":"git.example.org/team/api","project":{"id":"project-1","name":"The API"}}]}`, "repositories")

	k.give(0, []string{"The Cloud shows you nobody in the project Web's (project-2)."}, "members", "--project", "id:project-2")
	k.same(head+`"project":{"id":"project-2","name":"Web's"},"members":[]}`, "members", "--project", "id:project-2")
	k.give(0, []string{"The Cloud shows you no repository in the project Web's"}, "repositories", "--project", "Web's")
	k.projects.All[1].Name = "a\x1b[2J"
	k.give(0, []string{`"a\x1b[2J"`}, "projects")
	k.projects.All, k.projects.Mine = nil, nil
	k.give(0, []string{"The Cloud shows you no project."}, "projects")
	k.same(head+`"projects":[]}`, "projects")
	k.give(0, []string{"No project that you are a member of has a repository."}, "repositories")
	k.give(1, []string{"no project that you may see", "herdsman cloud projects\n"}, "members", "--project", "The API")
}

func TestCloudProjectOrders(t *testing.T) {
	k := newProjectsDesk(t)
	in := []string{"--project", "The API"}
	for _, c := range []struct {
		args      []string
		did, says string
	}{
		{[]string{"projects", "create", "New one"}, "CreateProject New one", "the new project New one (project-new3). Add people with:"},
		{[]string{"projects", "rename", "New one", "It's new"}, "RenameProject project-new3 It's new", "the order to rename the project New one (project-new3). The name that came back: It's new\n"},
		{append([]string{"members", "add", "bob@EXAMPLE.org"}, in...), "AddMember project-1 " + bobID, "that Bob@example.org (" + bobID + ") was put into the project The API (project-1), as a member."},
		{append([]string{"members", "add", "person-unseen"}, in...), "AddMember project-1 person-unseen", "that person-unseen was put into the project"},
		{append([]string{"members", "make-admin", "person-old"}, in...), "AppointProjectAdmin project-1 person-old", "that old@example.org (person-old) was made an admin of the project The API"},
		{append([]string{"members", "dismiss-admin", "OLD@example.org"}, in...), "DismissProjectAdmin project-1 person-old", "was dismissed as an admin of the project The API (project-1)."},
		{append([]string{"members", "remove", "old@example.org"}, in...), "RemoveMember project-1 person-old", "was taken out of the project The API (project-1)."},
		{append([]string{"repositories", "add", "https://me:PLANTED@git.example.org:8443/Team/Web.git"}, in...), "AddRepository project-1 git.example.org/team/web", "the repository git.example.org/team/web (repository-git.example.org-team-web) was linked to the project The API"},
		{append([]string{"repositories", "remove", "git@git.example.org:team/web"}, in...), "RemoveRepository project-1 repository-git.example.org-team-web", "was taken out of the project The API (project-1)."},
		{append([]string{"repositories", "remove", "git.example.org/team/api"}, in...), "RemoveRepository project-1 repository-api", "was taken out of the project"},
	} {
		_, errs := k.give(0, []string{c.says}, c.args...)
		k.did(c.did)
		if warns := strings.Contains(errs, notSafeYet); warns != (c.args[1] != "rename") {
			t.Errorf("%q warns that it is not safe: %t", c.args, warns)
		}
	}
	if ids := slices.Compact(slices.Sorted(slices.Values(k.people.Heard))); len(ids) != 10 {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}

	k.people.Safe = true
	if _, errs := k.give(0, nil, "projects", "create", "Safe"); strings.Contains(errs, notSafeYet) {
		t.Error(errs)
	}
	const head, project = `{"experimental":"cloud-projects/0.1.0","repeated":true,"operation_id":"op_`, `"project":{"id":"project-1","name":"The API"},"safe":true}`
	k.same(head+`1","operation":"op_1@`+k.owner()+`","order":"projects create","project":{"id":"project-new5","name":"Next"},"safe":true}`, "projects", "create", "Next", "--operation", "op_1")
	k.same(head+`2","operation":"op_2@`+k.owner()+`","order":"projects rename","project":{"id":"project-2","name":"Site"}}`, "projects", "rename", "Web's", "Site", "--operation", "op_2")
	k.same(head+`3","operation":"op_3@`+k.owner()+`","order":"members remove","person":{"id":"`+bobID+`","email":""},`+project, "members", "remove", "id:"+bobID, "--project", "project-1", "--operation", "op_3")
	k.same(head+`4","operation":"op_4@`+k.owner()+`","order":"repositories add","repository":{"id":"repository-h.example-r","address":"h.example/r"},`+project, "repositories", "add", "ssh://git@h.example/r.git", "--project", "project-1", "--operation", "op_4")
	k.people.Safe = false
	k.same(head+`5","operation":"op_5@`+k.owner()+`","order":"repositories remove","repository":{"id":"repository-h.example-r","address":"h.example/r"},`+strings.Replace(project, "true", "false", 1), "repositories", "remove", "h.example/r", "--project", "project-1", "--operation", "op_5")
}

func TestCloudProjectOrdersThatCannotBe(t *testing.T) {
	k := newProjectsDesk(t)
	for _, c := range []struct {
		args []string
		says []string
	}{
		{[]string{"projects", "create", "The API"}, []string{"another project has this name. You may not be able to see it"}},
		{[]string{"projects", "rename", "the api", "x"}, []string{"no project that you may see at the Cloud is called the api"}},
		{[]string{"members", "add", "ann@example.org"}, []string{"in the project already"}},
		{[]string{"members", "add", "eve@example.org"}, []string{"nobody whom you may see", "first sign-in or their first usage report", "you can add them by that"}},
		{[]string{"members", "add", "twin@example.org"}, []string{"2 people are called twin@example.org", "id:person-t1 (active), id:person-t2 (removed)"}},
		{[]string{"members", "remove", "bob@example.org"}, []string{"nobody whom you may see in the project", "herdsman cloud members --project id:project-1\n"}},
		{[]string{"members", "make-admin", "person-unseen"}, []string{"nobody whom you may see in the project"}},
		{[]string{"members", "remove", "ann@example.org"}, []string{"an admin of the project. Take that away first: herdsman cloud members dismiss-admin"}},
		{[]string{"members", "make-admin", "ann@example.org"}, []string{"an admin of the project already"}},
		{[]string{"members", "dismiss-admin", "old@example.org"}, []string{"is not an admin of the project"}},
		{[]string{"repositories", "add", "ssh://git.example.org/team/api"}, []string{"the project has this repository already"}},
		{[]string{"repositories", "add", "https://me:PLANTED@"}, []string{"this is not an address that Git has for another computer"}},
		{[]string{"repositories", "add", "PLANTED/api"}, []string{"Give it as https://host/path"}},
		{[]string{"repositories", "remove", "https://me:PLANTED@h.example/r"}, []string{"the project has no such repository", "herdsman cloud repositories --project id:project-1\n"}},
	} {
		if c.args[0] != "projects" {
			c.args = append(c.args, "--project", "project-1")
		}
		k.give(1, c.says, c.args...)
		k.did()
	}
	k.projects.Members["project-1"][1].Email = "ann@example.org"
	k.give(1, []string{"2 people in the project are called ann@example.org", "id:" + annID + " for ", "id:person-old for "}, "members", "remove", "ann@example.org", "--project", "project-1")
	for code, says := range map[string]string{"invalid": "at most 200 bytes", "denied": "or you may not do this", "full": "no room"} {
		k.people.Refusal = refusalOf(t, code)
		k.give(1, []string{says}, "projects", "create", "x")
	}
	k.did()
	k.want(0, nil, "logout")
	for _, args := range [][]string{{"projects"}, {"members", "--project", "x"}, {"repositories"}, {"projects", "create", "x"}} {
		k.give(1, []string{"nobody is signed in to a Cloud"}, args...)
	}
}

// The command that is printed for a lost answer gives the same order, also when what it is
// about is gone since.
func TestALostCloudProjectOrderIsGivenAgain(t *testing.T) {
	for _, c := range []struct {
		args  []string
		again string
	}{
		{[]string{"projects", "create", "It's new"}, `herdsman cloud projects create 'It'\''s new' --operation `},
		{[]string{"projects", "rename", "The API", "$(x)"}, `herdsman cloud projects rename id:project-1 '$(x)' --operation `},
		{[]string{"projects", "create", "--", "-new"}, "herdsman cloud projects create -- -new --operation "},
		{[]string{"projects", "rename", "The API", "--", "--json"}, "herdsman cloud projects rename id:project-1 -- --json --operation "},
		{[]string{"members", "add", "Bob@example.org", "--project", "The API"}, "herdsman cloud members add id:" + bobID + " --project id:project-1 --operation "},
		{[]string{"members", "remove", "person-hidden", "--project", "The API"}, "herdsman cloud members remove id:person-hidden --project id:project-1 --operation "},
		{[]string{"repositories", "add", "https://me:PLANTED@h.example/R", "--project", "The API"}, "herdsman cloud repositories add https://h.example/r --project id:project-1 --operation "},
		{[]string{"repositories", "remove", "repository-api", "--project", "The API"}, "herdsman cloud repositories remove id:repository-api --project id:project-1 --operation "},
	} {
		k := newProjectsDesk(t)
		k.people.Lost = 1000
		_, errs := k.give(1, []string{errUnknownEnd.Error(), c.again}, c.args...)
		k.people.Still(func() {
			if ids := slices.Compact(slices.Clone(k.people.Heard)); len(ids) != 1 || len(k.people.Done) != 1 {
				t.Errorf("%q: the Cloud heard %q and did %q", c.args, k.people.Heard, k.people.Done)
			}
		})
		// The words of the printed line, without a shell.
		_, line, _ := strings.Cut(errs, "\n  herdsman cloud ")
		line = strings.NewReplacer(`'It'\''s new'`, "It's_new", "'$(x)'", "$(x)").Replace(line)
		words := strings.Fields(line)
		for i := range words {
			words[i] = strings.ReplaceAll(words[i], "_new", " new")
		}
		k.people.Still(func() { k.people.Lost, k.people.Done = 0, nil })
		k.give(0, nil, words...)
		k.did()
	}
}

// What a terminal would act on is in no line that somebody copies.
func TestALostOrderThatCannotBeShown(t *testing.T) {
	k := newProjectsDesk(t)
	k.people.Lost = 1000
	_, errs := k.give(1, []string{errUnknownEnd.Error(), "Give the same order again with --operation op_"}, "projects", "create", "a\x1b[2J")
	if strings.ContainsAny(errs, "\x1b") || strings.Contains(errs, "\n  herdsman") {
		t.Errorf("%q", errs)
	}
}

// Nothing that is no address and no id leaves the command, also when an order is given
// again and what it is about can be gone.
func TestWhatIsNeitherAnAddressNorAnID(t *testing.T) {
	k := newProjectsDesk(t)
	const url = "https://me:PLANTED@git.example.org/team/r?ref=main"
	for _, args := range [][]string{
		{"repositories", "remove", url}, {"repositories", "remove", "me:PLANTED@h.example/r"}, {"repositories", "remove", "id:" + url}, {"repositories", "remove", "id:h.example/r?PLANTED"},
		{"members", "remove", url}, {"members", "add", url}, {"members", "add", "id:" + url}, {"members", "make-admin", "PLANTED one"},
	} {
		for _, more := range [][]string{nil, {"--operation", "op_1"}} {
			k.give(1, []string{"neither"}, append(append(args, "--project", "The API"), more...)...)
		}
	}
	k.give(1, []string{"no such repository"}, "repositories", "remove", "https://h.example/gone", "--project", "The API", "--operation", "op_1")
	k.give(1, []string{"nobody whom you may see"}, "members", "remove", "gone@example.org", "--project", "The API", "--operation", "op_1")
	k.give(1, []string{"at most 200 bytes"}, "projects", "create", "a\xff")
	k.give(1, []string{"at most 200 bytes"}, "projects", "rename", "The API", "a\xff")
	if len(k.people.Heard) != 0 {
		t.Errorf("the Cloud heard %q", k.people.Heard)
	}
}

// A name that is also the id of something else picks neither.
func TestANameThatIsAnotherOnesID(t *testing.T) {
	k := newProjectsDesk(t)
	k.projects.Repositories["project-1"] = append(k.projects.Repositories["project-1"], &cloudv1beta1.Repository{Id: "git.example.org/team/api", Address: "h.example/other"},
		&cloudv1beta1.Repository{Id: "repository-odd", Address: "id:repository-api"})
	twice := []string{"2 projects are called project-2", "id:project-2 for Web's (project-2)", "id:project-3 for project-2 (project-3)"}
	k.give(1, twice, "members", "add", bobID, "--project", "project-2")
	k.give(1, twice, "members", "--project", "project-2")
	k.give(1, twice, "projects", "rename", "project-2", "New")
	k.give(1, []string{"2 repositories of the project fit this", "id:repository-api for ", "id:git.example.org/team/api for "}, "repositories", "remove", "git.example.org/team/api", "--project", "The API")
	k.did()
	k.give(0, []string{"in the project Web's (project-2)"}, "members", "--project", "id:project-2")
	k.give(0, nil, "members", "add", bobID, "--project", "id:project-3")
	k.did("AddMember project-3 " + bobID)
	k.give(0, nil, "repositories", "remove", "id:git.example.org/team/api", "--project", "id:project-1")
	k.did("RemoveRepository project-1 git.example.org/team/api")
	k.give(0, nil, "repositories", "remove", "id:repository-api", "--project", "id:project-1")
	k.did("RemoveRepository project-1 repository-api")
	// An address counts as it stands in the list, also when no URL can have it.
	k.projects.Repositories["project-1"] = []*cloudv1beta1.Repository{{Id: "repository-space", Address: "h.example/a%20b"}}
	k.give(1, []string{"neither"}, "repositories", "remove", "h.example/PLANTED%20b", "--project", "id:project-1")
	k.give(0, nil, "repositories", "remove", "h.example/a%20b", "--project", "id:project-1")
	k.did("RemoveRepository project-1 repository-space")
}

// A new name is the one that came back, not the one that was asked for.
func TestARenameThatIsGivenAgain(t *testing.T) {
	k := newProjectsDesk(t)
	k.projects.Faster = "Theirs"
	k.give(0, []string{"The name that came back: Theirs\n"}, "projects", "rename", "The API", "Mine")
	k.projects.Faster = ""
	k.give(0, nil, "projects", "rename", "Theirs", "The API")
	k.give(0, []string{"The name that came back: Next\n"}, "projects", "rename", "The API", "Next", "--json=false")
	line := []string{"projects", "rename", "id:project-1", "Later", "--operation", "op_mine"}
	k.give(0, nil, line...)
	k.give(0, nil, "projects", "rename", "id:project-1", "Last")
	out, _ := k.give(0, []string{"The name that came back: Last\n", "herdsman cloud projects\n"}, line...)
	if strings.Contains(out, "Later") {
		t.Error(out)
	}
	k.same(`{"experimental":"cloud-projects/0.1.0","repeated":true,"operation_id":"op_mine","operation":"op_mine@`+k.owner()+`","order":"projects rename","project":{"id":"project-1","name":"Last"}}`, line...)
}

func TestCloudProjectsUsage(t *testing.T) {
	never := cloudDoor{dial: func() (client.Cloud, func(), error) {
		t.Error("the daemon was asked")
		return client.Cloud{}, nil, errors.New("no")
	}}
	for _, args := range [][]string{
		{"projects", "list"}, {"projects", "create"}, {"projects", "create", ""}, {"projects", "create", "a", "b"}, {"projects", "rename", "a"},
		{"projects", "delete", "a"}, {"projects", "--project", "a"}, {"projects", "--operation", "op_x"}, {"projects", "create", "a", "--operation", "two words"},
		{"projects", "create", "a", "--yes"},
		{"members"}, {"members", "add", "a"}, {"members", "add", "--project", "p"}, {"members", "fly", "a", "--project", "p"}, {"members", "PLANTED", "--project", "p"},
		{"members", "--project", "p", "--operation", "op_x"},
		{"repositories", "add", "a"}, {"repositories", "remove", "a"}, {"repositories", "add", "a", "--project", "p", "--token", "PLANTED"},
	} {
		var out, errs bytes.Buffer
		if code := cloudThings[args[0]].run(t.Context(), never, args[1:], &out, &errs); code != 2 || strings.Contains(errs.String(), "PLANTED") || !strings.Contains(errs.String(), "herdsman cloud "+args[0]+" --help") {
			t.Errorf("%q ended with %d: %s", args, code, errs.String())
		}
	}
	for name, verbs := range map[string][]string{"projects": {"create", "rename"}, "members": {"add", "remove", "make-admin", "dismiss-admin"}, "repositories": {"add", "remove"}} {
		help := cloudThings[name].help
		for _, verb := range verbs {
			if !strings.Contains(help, "herdsman cloud "+name+" "+verb+" <") || !strings.Contains(help, "\n  "+verb+" ") {
				t.Errorf("the help does not explain %s %s", name, verb)
			}
		}
		var out bytes.Buffer
		if err := run([]string{"cloud", name, "--help"}, &out, io.Discard); err != nil || out.String() != help {
			t.Errorf("%v %s", err, out.String())
		}
	}
}
