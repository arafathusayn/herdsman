package rpc_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const (
	orchard = "project_orchard"
	meadow  = "project_meadow"
	desert  = "project_desert" // which does not exist
)

func (s *site) projectsOf(name string) cloudv1beta1.ProjectService {
	return cloudv1beta1.NewProjectServiceClient(s.as(name), s.server.URL)
}

// projectAsk is one call about a project. person and repository are of that project, as
// what each call needs.
type projectAsk struct{ operation, project, person, repository, address string }

// projectCalls has every call of the ProjectService. ready brings the project of a call that
// may work into the state that it needs, and is nil when full does.
var projectCalls = map[string]struct {
	ready func(s *site, a projectAsk)
	call  func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error)
}{
	"CreateProject": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: a.operation, Name: "New"})
	}},
	"RenameProject": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.RenameProject(ctx, &cloudv1beta1.RenameProjectRequest{OperationId: a.operation, ProjectId: a.project, Name: "Other"})
	}},
	"ListProjects": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, _ projectAsk) (any, error) {
		return c.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{})
	}},
	"ListMembers": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.ListMembers(ctx, &cloudv1beta1.ListMembersRequest{ProjectId: a.project})
	}},
	"AddMember": {func(s *site, a projectAsk) { s.order("link.end", "member_of", a.person, a.project) }, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.AddMember(ctx, &cloudv1beta1.AddMemberRequest{OperationId: a.operation, ProjectId: a.project, PersonId: a.person})
	}},
	"RemoveMember": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.RemoveMember(ctx, &cloudv1beta1.RemoveMemberRequest{OperationId: a.operation, ProjectId: a.project, PersonId: a.person})
	}},
	"AppointProjectAdmin": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.AppointProjectAdmin(ctx, &cloudv1beta1.AppointProjectAdminRequest{OperationId: a.operation, ProjectId: a.project, PersonId: a.person})
	}},
	"DismissProjectAdmin": {func(s *site, a projectAsk) { s.linkID("admin_of", a.person, a.project) }, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.DismissProjectAdmin(ctx, &cloudv1beta1.DismissProjectAdminRequest{OperationId: a.operation, ProjectId: a.project, PersonId: a.person})
	}},
	"ListRepositories": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: a.project})
	}},
	"AddRepository": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.AddRepository(ctx, &cloudv1beta1.AddRepositoryRequest{OperationId: a.operation, ProjectId: a.project, Address: a.address})
	}},
	"RemoveRepository": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, a projectAsk) (any, error) {
		return c.RemoveRepository(ctx, &cloudv1beta1.RemoveRepositoryRequest{OperationId: a.operation, ProjectId: a.project, RepositoryId: a.repository})
	}},
	"ListMyRepositories": {nil, func(ctx context.Context, c cloudv1beta1.ProjectService, _ projectAsk) (any, error) {
		return c.ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{})
	}},
}

// listsOfAll answer everybody who is signed in, with what they may see.
var listsOfAll = []string{"ListProjects", "ListMyRepositories"}

// farm is the full site with a repository in each project, added by the calls.
func farm(t *testing.T) (*site, map[string]string) {
	t.Helper()
	s, repositories := full(t), map[string]string{}
	for project, address := range map[string]string{orchard: "git.example.org/team/orchard", meadow: "git.example.org/team/meadow"} {
		repositories[project] = s.addRepository(project, address)
	}
	s.Clock.Add(time.Second)
	return s, repositories
}

func (s *site) addRepository(project, address string) string {
	s.t.Helper()
	res, err := s.projectsOf("admin").AddRepository(s.t.Context(), &cloudv1beta1.AddRepositoryRequest{OperationId: cloud.NewOperation(), ProjectId: project, Address: address})
	noError(s.t, err)
	return res.GetRepository().GetId()
}

// inProject says what the cells give somebody in one project.
func (r table) inProject(action, who, project string) bool {
	cells := r.cells[action]
	if cells == nil || !slices.Contains(strings.Split(cells["channels"], ","), "command") || who == "nobody" {
		return false
	}
	if who == "admin" {
		return cells["admin"] == "yes"
	}
	role := "member"
	if who == "lead" {
		role = "lead"
	}
	return projectOfEach[who] == project && cells[role] == "yes"
}

// What each kind of person gets from each call about their own project, about another one and
// about one that does not exist is what the cells of the table say. A refusal changes
// nothing, says nothing and is in the audit.
func TestEachCallAboutAProjectGoesByTheTable(t *testing.T) {
	rights := readTable(t)
	refusing, repositories := farm(t)
	granted, refused := 0, 0
	for method, one := range projectCalls {
		action := rpc.Actions["ProjectService/"+method][0]
		for _, who := range callers {
			for _, project := range []string{orchard, meadow, desert} {
				name := method + " by " + who + " in " + project
				person := map[string]string{orchard: "target", meadow: "outsider", desert: "target"}[project]
				ask := func(s *site, repositories map[string]string) projectAsk {
					return projectAsk{cloud.NewOperation(), project, s.ids[person], repositories[project], "git.example.org/team/new"}
				}
				if ask := ask(refusing, repositories); ask.repository == "" {
					repositories[desert] = "repository_none"
				}
				allowed := rights.inProject(action, who, project) && project != desert
				if slices.Contains(listsOfAll, method) {
					allowed = who != "nobody"
				} else if method == "CreateProject" {
					allowed = rights.inProject(action, who, "")
				}
				if allowed {
					granted++
					grant := func(t *testing.T, s *site, repositories map[string]string) {
						a := ask(s, repositories)
						if one.ready != nil {
							one.ready(s, a)
						}
						if _, err := one.call(t.Context(), s.projectsOf(who), a); err != nil {
							t.Errorf("%s: %v", name, err)
						} else if !slices.Contains(listsOfAll, method) && !slices.ContainsFunc(s.audit()[:4], func(e entry) bool {
							return e.Actor == s.ids[who] && e.Action == action && e.Rule != "" && !strings.Contains(e.Rule, ":")
						}) {
							t.Errorf("%s is not in the audit: %+v", name, s.audit()[:4])
						}
					}
					if rights.cells[action]["kind"] == "read" {
						grant(t, refusing, repositories)
						continue
					}
					t.Run(name, func(t *testing.T) { // Each on a site of its own, which mostly waits for the disk.
						t.Parallel()
						s, repositories := farm(t)
						grant(t, s, repositories)
					})
					continue
				}
				refused++
				want := cloud.Denied
				if who == "nobody" {
					want = cloud.NotSignedIn
				}
				state := refusing.state()
				before := len(refusing.audit())
				_, err := one.call(t.Context(), refusing.projectsOf(who), ask(refusing, repositories))
				if cloud.CodeOf(err) != want {
					t.Errorf("%s: %v, want %s", name, err, want)
				}
				lines := refusing.audit()
				if lines = lines[:len(lines)-before]; who == "nobody" {
					if len(lines) > 0 {
						t.Errorf("%s is in the audit", name)
					}
				} else if !slices.ContainsFunc(lines, func(e entry) bool {
					return e.Actor == refusing.ids[who] && (strings.HasPrefix(e.Rule, "refused:") || strings.HasPrefix(e.Rule, "not-done:") || project == desert)
				}) {
					t.Errorf("%s is not in the audit: %+v", name, lines)
				}
				if refusing.state() != state {
					t.Errorf("%s changed something", name)
				}
			}
		}
	}
	if granted < 40 || refused < 100 {
		t.Errorf("only %d calls were allowed and %d refused", granted, refused)
	}
}

// state is everything about projects that an admin sees.
func (s *site) state() string {
	s.t.Helper()
	c, ctx := s.projectsOf("admin"), s.t.Context()
	all, err := c.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{})
	noError(s.t, err)
	var out strings.Builder
	for _, p := range all.GetProjects() {
		members, err := c.ListMembers(ctx, &cloudv1beta1.ListMembersRequest{ProjectId: p.GetId()})
		noError(s.t, err)
		repositories, err := c.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: p.GetId()})
		noError(s.t, err)
		out.WriteString(p.GetId() + " " + p.GetName())
		for _, m := range members.GetMembers() {
			out.WriteString(" " + m.GetPersonId() + "=" + m.GetRole().String())
		}
		for _, r := range repositories.GetRepositories() {
			out.WriteString(" " + r.GetId() + "=" + r.GetAddress())
		}
		out.WriteString("\n")
	}
	return out.String()
}

// Each list has the rows that the cells let somebody see, one by one, and no other.
func TestEachListOfProjectsGoesByTheTable(t *testing.T) {
	rights := readTable(t)
	s, repositories := farm(t)
	for _, who := range callers[1:] {
		c, ctx := s.projectsOf(who), t.Context()
		listed, err := c.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{})
		noError(t, err)
		got, want := map[string]string{}, map[string]string{}
		for _, p := range listed.GetProjects() {
			got[p.GetId()] = "none"
			if p.MyRole != nil {
				got[p.GetId()] = p.GetMyRole().String()
			}
		}
		for _, project := range []string{orchard, meadow} {
			if !rights.inProject("project.read", who, project) {
				continue
			}
			want[project] = "none"
			if projectOfEach[who] == project {
				want[project] = "PROJECT_ROLE_MEMBER"
				if who == "lead" {
					want[project] = "PROJECT_ROLE_ADMIN"
				}
			}
			members, err := c.ListMembers(ctx, &cloudv1beta1.ListMembersRequest{ProjectId: project})
			noError(t, err)
			seen, wanted := map[string]string{}, map[string]string{}
			for _, m := range members.GetMembers() {
				seen[m.GetPersonId()] = m.GetEmail() + " " + m.GetRole().String()
			}
			for whom, in := range projectOfEach {
				if in != project || !rights.inProject("member.read", who, project) && !(who == whom && rights.cells["member.read"]["owner"] == "yes") {
					continue
				}
				email, role := "", "PROJECT_ROLE_MEMBER"
				if rights.allows("person.read", who, whom) {
					email = s.email(whom)
				}
				if whom == "lead" {
					role = "PROJECT_ROLE_ADMIN"
				}
				wanted[s.ids[whom]] = email + " " + role
			}
			if !maps.Equal(seen, wanted) {
				t.Errorf("%s sees the members %v of %s, want %v", who, seen, project, wanted)
			}
			found, err := c.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: project})
			noError(t, err)
			if all := found.GetRepositories(); len(all) != 1 || all[0].GetId() != repositories[project] || !strings.HasPrefix(all[0].GetAddress(), "git.example.org/team/") {
				t.Errorf("%s sees %v in %s", who, all, project)
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s sees %v, want %v", who, got, want)
		}
		s.Clock.Add(time.Second)
		mine, err := c.ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{})
		noError(t, err)
		var own []string
		for _, r := range mine.GetRepositories() {
			own = append(own, r.GetProjectId())
			if r.GetRepository().GetId() != repositories[r.GetProjectId()] || r.GetMembershipGeneration() < 1 || r.GetLinkGeneration() < 1 || r.GetProjectName() == "" {
				t.Errorf("%s has %v", who, r)
			}
		}
		in := []string(nil)
		if who != "admin" && who != "lead" { // They see it and are no members.
			in = []string{projectOfEach[who]}
		}
		if !slices.Equal(own, in) || mine.GetServerTimeMs() != s.Clock.Now().UnixMilli() || mine.GetClockRunId() != "clock_1" {
			t.Errorf("%s has the repositories of %v, want %v; at %d in %q", who, own, in, mine.GetServerTimeMs(), mine.GetClockRunId())
		}
	}
}

// A project goes through its life, each step by one call.
func TestTheLifeOfAProject(t *testing.T) {
	s, ctx := newSite(t), t.Context()
	for _, name := range []string{"admin", "ann", "bob"} {
		s.enter(name)
	}
	admin, op := s.projectsOf("admin"), cloud.NewOperation
	first := op()
	made, err := admin.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: first, Name: "Bücher"})
	noError(t, err)
	id := made.GetProject().GetId()
	if !strings.HasPrefix(id, "project_") || made.GetProject().GetName() != "Bücher" || made.GetProject().MyRole != nil || made.GetChange() == nil || made.GetChange().GetSafe() {
		t.Errorf("%v", made)
	}
	again, err := admin.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: first, Name: "Bücher"})
	if err != nil || again.GetProject().GetId() != id {
		t.Errorf("the same order makes %v, %v", again, err)
	}
	_, err = admin.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: first, Name: "Another"})
	wantCode(t, "its id with another name", err, cloud.OperationReused)
	_, err = admin.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: op(), Name: "Bücher"})
	wantCode(t, "a name that is taken", err, cloud.Exists)

	link := func(what string, want cloud.Code, fn func(operation string) error) {
		t.Helper()
		operation := op()
		err := fn(operation)
		if cloud.CodeOf(err) != want {
			t.Errorf("%s: %v, want %q", what, err, want)
		}
		if want == "" {
			if err := fn(operation); err != nil {
				t.Errorf("%s once more: %v", what, err)
			}
		}
	}
	ann := s.ids["ann"]
	add := func(o string) error {
		_, err := admin.AddMember(ctx, &cloudv1beta1.AddMemberRequest{OperationId: o, ProjectId: id, PersonId: ann})
		return err
	}
	remove := func(o string) error {
		_, err := admin.RemoveMember(ctx, &cloudv1beta1.RemoveMemberRequest{OperationId: o, ProjectId: id, PersonId: ann})
		return err
	}
	appoint := func(o string) error {
		_, err := admin.AppointProjectAdmin(ctx, &cloudv1beta1.AppointProjectAdminRequest{OperationId: o, ProjectId: id, PersonId: ann})
		return err
	}
	dismiss := func(o string) error {
		_, err := admin.DismissProjectAdmin(ctx, &cloudv1beta1.DismissProjectAdminRequest{OperationId: o, ProjectId: id, PersonId: ann})
		return err
	}
	link("appoint somebody who is no member", cloud.Denied, appoint)
	link("remove somebody who is no member", cloud.Denied, remove)
	link("add", "", add)
	link("add twice", cloud.Exists, add)
	link("dismiss a member", cloud.Denied, dismiss)
	link("appoint", "", appoint)
	link("appoint twice", cloud.Exists, appoint)
	link("remove an admin", cloud.StillAdmin, remove)
	link("dismiss", "", dismiss)
	link("remove", "", remove)
	link("add again", "", add)

	mine := func(name string) *cloudv1beta1.ListMyRepositoriesResponse {
		t.Helper()
		res, err := s.projectsOf(name).ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{})
		noError(t, err)
		return res
	}
	repository := s.addRepository(id, "git.example.org/team/api")
	if got := mine("ann").GetRepositories(); len(got) != 1 || got[0].GetMembershipGeneration() != 2 || got[0].GetLinkGeneration() != 1 || got[0].GetProjectName() != "Bücher" {
		t.Errorf("ann has %v", got)
	}
	_, err = admin.AddRepository(ctx, &cloudv1beta1.AddRepositoryRequest{OperationId: op(), ProjectId: id, Address: "git.example.org/team/api"})
	wantCode(t, "a repository twice", err, cloud.Exists)
	other, err := admin.CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: op(), Name: "Other"})
	noError(t, err)
	if same := s.addRepository(other.GetProject().GetId(), "git.example.org/team/api"); same != repository {
		t.Errorf("one address is %s and %s", repository, same)
	}
	_, err = admin.RemoveRepository(ctx, &cloudv1beta1.RemoveRepositoryRequest{OperationId: op(), ProjectId: id, RepositoryId: repository})
	noError(t, err)
	_, err = admin.RemoveRepository(ctx, &cloudv1beta1.RemoveRepositoryRequest{OperationId: op(), ProjectId: id, RepositoryId: repository})
	wantCode(t, "a repository that is gone", err, cloud.Denied)
	if got := mine("ann").GetRepositories(); len(got) != 0 {
		t.Errorf("ann still has %v", got)
	}
	s.addRepository(id, "git.example.org/team/api")
	if got := mine("ann").GetRepositories(); len(got) != 1 || got[0].GetLinkGeneration() != 2 || got[0].GetRepository().GetId() != repository {
		t.Errorf("after it came back ann has %v", got)
	}

	rename := func(operation, project, name string) error {
		_, err := admin.RenameProject(ctx, &cloudv1beta1.RenameProjectRequest{OperationId: operation, ProjectId: project, Name: name})
		return err
	}
	operation := op()
	for range 2 {
		noError(t, rename(operation, id, "Books"))
	}
	wantCode(t, "a name of another project", rename(op(), id, "Other"), cloud.Exists)
	noError(t, rename(op(), id, "Books"))
	wantCode(t, "the id of another order", rename(operation, id, "Books 2"), cloud.OperationReused)
	wantCode(t, "a project that does not exist", rename(op(), desert, "X"), cloud.Denied)
	wantCode(t, "a person who was removed", func() error {
		noError(t, s.Remove(ctx, s.ids["bob"]))
		_, err := admin.AddMember(ctx, &cloudv1beta1.AddMemberRequest{OperationId: op(), ProjectId: id, PersonId: s.ids["bob"]})
		return err
	}(), cloud.Denied)
}

// What a caller sends is refused by the name of its field, and never repeated or written
// down.
func TestAProjectWithAWrongField(t *testing.T) {
	s, repositories := farm(t)
	before := len(s.audit())
	good := projectAsk{"op_1", orchard, s.ids["outsider"], repositories[orchard], "git.example.org/team/new"}
	for what, c := range map[string]struct {
		methods []string
		change  func(*projectAsk)
		field   string
	}{
		"no operation": {[]string{"CreateProject", "RenameProject", "AddMember", "RemoveMember", "AppointProjectAdmin", "DismissProjectAdmin", "AddRepository", "RemoveRepository"},
			func(a *projectAsk) { a.operation = "" }, "operation_id"},
		"another kind of project": {[]string{"RenameProject", "ListMembers", "AddMember", "RemoveMember", "AppointProjectAdmin", "DismissProjectAdmin", "ListRepositories", "AddRepository", "RemoveRepository"},
			func(a *projectAsk) { a.project = "person_1" }, "project_id"},
		"an email for a person": {[]string{"AddMember", "RemoveMember", "AppointProjectAdmin", "DismissProjectAdmin"}, func(a *projectAsk) { a.person = "ann@example.org" }, "person_id"},
		"no repository":         {[]string{"RemoveRepository"}, func(a *projectAsk) { a.repository = "" }, "repository_id"},
		"a URL":                 {[]string{"AddRepository"}, func(a *projectAsk) { a.address = "https://ann:secret@git.example.org/team/new" }, "address"},
		"another spelling":      {[]string{"AddRepository"}, func(a *projectAsk) { a.address = "Git.example.org/team/new.git" }, "address"},
	} {
		for _, method := range c.methods {
			a := good
			c.change(&a)
			_, err := projectCalls[method].call(t.Context(), s.projectsOf("admin"), a)
			if wantCode(t, method+" with "+what, err, cloud.Invalid); field(err) != c.field || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s with %s names %q: %v", method, what, field(err), err)
			}
		}
	}
	for what, name := range map[string]string{"no name": "", "a space at the end": "a ", "a line": "a\nb", "a long one": strings.Repeat("a", 201), "a hidden letter": "a\u200bb"} {
		_, err := s.projectsOf("admin").CreateProject(t.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "op_1", Name: name})
		if wantCode(t, what, err, cloud.Invalid); field(err) != "name" {
			t.Errorf("%s names %q", what, field(err))
		}
	}
	if len(s.audit()) != before {
		t.Error("it is in the audit")
	}
}

// Every list has pages. A mark is for one question of one person, and ends when their rights
// in its projects change.
func TestTheListsOfProjectsHavePages(t *testing.T) {
	s, ctx := full(t), t.Context()
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		s.addRepository(orchard, "git.example.org/team/"+name)
		made, err := s.projectsOf("admin").CreateProject(ctx, &cloudv1beta1.CreateProjectRequest{OperationId: cloud.NewOperation(), Name: name})
		noError(t, err)
		s.link("member_of", "member", made.GetProject().GetId())
		s.addRepository(made.GetProject().GetId(), "git.example.org/team/"+name)
	}
	type page struct {
		ids  []string
		next string
	}
	lists := map[string]func(who string, size int32, token string) (page, error){
		"ListProjects": func(who string, size int32, token string) (page, error) {
			res, err := s.projectsOf(who).ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{PageSize: size, PageToken: token})
			var out page
			for _, p := range res.GetProjects() {
				out.ids = append(out.ids, p.GetId())
			}
			out.next = res.GetNextPageToken()
			return out, err
		},
		"ListMembers": func(who string, size int32, token string) (page, error) {
			res, err := s.projectsOf(who).ListMembers(ctx, &cloudv1beta1.ListMembersRequest{ProjectId: orchard, PageSize: size, PageToken: token})
			var out page
			for _, m := range res.GetMembers() {
				out.ids = append(out.ids, m.GetPersonId())
			}
			out.next = res.GetNextPageToken()
			return out, err
		},
		"ListRepositories": func(who string, size int32, token string) (page, error) {
			res, err := s.projectsOf(who).ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: orchard, PageSize: size, PageToken: token})
			var out page
			for _, r := range res.GetRepositories() {
				out.ids = append(out.ids, r.GetId())
			}
			out.next = res.GetNextPageToken()
			return out, err
		},
		"ListMyRepositories": func(who string, size int32, token string) (page, error) {
			res, err := s.projectsOf(who).ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{PageSize: size, PageToken: token})
			var out page
			for _, r := range res.GetRepositories() {
				out.ids = append(out.ids, r.GetProjectId()+" "+r.GetRepository().GetId())
			}
			out.next = res.GetNextPageToken()
			return out, err
		},
	}
	marks := map[string]string{}
	for name, list := range lists {
		whole, err := list("member", 0, "")
		noError(t, err)
		if want := map[string]int{"ListProjects": 6, "ListMembers": 3, "ListRepositories": 5, "ListMyRepositories": 10}[name]; len(whole.ids) != want || whole.next != "" || !slices.IsSorted(whole.ids) {
			t.Errorf("%s: %v, want %d", name, whole, want)
		}
		var all []string
		for token := ""; ; {
			got, err := list("member", 2, token)
			noError(t, err)
			if all = append(all, got.ids...); len(got.ids) > 2 {
				t.Errorf("%s: a page has %d", name, len(got.ids))
			}
			if token = got.next; token == "" {
				break
			}
			if marks[name] == "" {
				marks[name] = token
			}
		}
		if !slices.Equal(all, whole.ids) {
			t.Errorf("%s: the pages have %v, want %v", name, all, whole.ids)
		}
		_, err = list("member", -1, "")
		if wantCode(t, name, err, cloud.Invalid); field(err) != "page_size" {
			t.Errorf("%s names %q", name, field(err))
		}
		_, err = list("target", 2, marks[name])
		wantCode(t, name+" with the mark of somebody else", err, cloud.ListChanged)
	}
	_, err := lists["ListMembers"]("member", 2, marks["ListRepositories"])
	wantCode(t, "the mark of another list", err, cloud.ListChanged)
	s.unlink("member_of", "member", orchard)
	s.link("member_of", "member", orchard)
	for name, list := range lists {
		_, err := list("member", 2, marks[name])
		wantCode(t, name+" after another membership", err, cloud.ListChanged)
	}
}

// Somebody in no project gets an empty list, and the audit has the question.
func TestWhoHasNoProjectIsInTheAudit(t *testing.T) {
	s := full(t)
	s.enter("newcomer")
	before := len(s.audit())
	res, err := s.projectsOf("newcomer").ListMyRepositories(t.Context(), &cloudv1beta1.ListMyRepositoriesRequest{})
	noError(t, err)
	if len(res.GetRepositories()) != 0 || res.GetNextPageToken() != "" {
		t.Errorf("the list has %v", res)
	}
	got := s.audit()
	if len(got) != before+1 {
		t.Fatalf("%d new entries, want 1", len(got)-before)
	}
	if e := got[0]; e.Actor != s.ids["newcomer"] || e.Action != "repository.read" || e.Object != "list" || e.Rule != "refused:no-row-can-be-read" {
		t.Errorf("the audit has %+v", e)
	}
	_, err = s.projectsOf("newcomer").ListMyRepositories(t.Context(), &cloudv1beta1.ListMyRepositoriesRequest{PageToken: "x"})
	wantCode(t, "a mark without a project", err, cloud.ListChanged)
}

// The guard lets somebody through, and then their access ends before the use case begins.
func TestTheProjectsAskForTheSignInAgain(t *testing.T) {
	s, repositories := farm(t)
	ctx := t.Context()
	who, err := s.Authenticate(ctx, s.tokens["admin"].Access)
	noError(t, err)
	noError(t, s.EndAccess(ctx, s.ids["admin"]))
	before, p, op, person := len(s.audit()), s.projects, cloud.NewOperation, s.ids["target"]
	for name, call := range map[string]func() error{
		"create":            func() error { _, err := p.Create(ctx, who, op(), "New"); return err },
		"rename":            func() error { _, err := p.Rename(ctx, who, op(), orchard, "New"); return err },
		"list":              func() error { _, _, err := p.List(ctx, who, 0, ""); return err },
		"members":           func() error { _, _, err := p.Members(ctx, who, orchard, 0, ""); return err },
		"add":               func() error { return p.AddMember(ctx, who, op(), meadow, person) },
		"remove":            func() error { return p.RemoveMember(ctx, who, op(), orchard, person) },
		"appoint":           func() error { return p.Appoint(ctx, who, op(), orchard, person) },
		"dismiss":           func() error { return p.Dismiss(ctx, who, op(), orchard, s.ids["lead"]) },
		"repositories":      func() error { _, _, err := p.Repositories(ctx, who, orchard, 0, ""); return err },
		"add repository":    func() error { _, err := p.AddRepository(ctx, who, op(), orchard, "git.example.org/a/b"); return err },
		"remove repository": func() error { return p.RemoveRepository(ctx, who, op(), orchard, repositories[orchard]) },
		"mine":              func() error { _, _, _, err := p.Mine(ctx, who, 0, ""); return err },
	} {
		if err := call(); people.ReasonOf(err) == "" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after := len(s.audit()); after != before {
		t.Errorf("%d entries for nobody", after-before)
	}
}

// While nobody knows the time, the repositories come without a sample.
func TestMyRepositoriesWithoutATime(t *testing.T) {
	s, _ := farm(t)
	s.projects.Clock = func(context.Context) (projects.Sample, error) { return projects.Sample{Run: "x"}, usage.ErrClock }
	mine, err := s.projectsOf("member").ListMyRepositories(t.Context(), &cloudv1beta1.ListMyRepositoriesRequest{})
	if err != nil || len(mine.GetRepositories()) != 1 || mine.GetServerTimeMs() != 0 || mine.GetClockRunId() != "" {
		t.Errorf("%v, %v", mine, err)
	}
}

// The answer to an order is lost, and before the caller asks again, somebody takes the
// repository out. The order was done, so it is not refused, and it does nothing again.
func TestAnOrderThatWasDoneIsNotRefusedLater(t *testing.T) {
	s, ctx := full(t), t.Context()
	lead := s.projectsOf("lead") // The admin of the orchard, and of nothing else.
	order := &cloudv1beta1.AddRepositoryRequest{OperationId: cloud.NewOperation(), ProjectId: orchard, Address: "git.example.org/team/api"}
	first, err := lead.AddRepository(ctx, order)
	noError(t, err)
	id := first.GetRepository().GetId()
	_, err = lead.RemoveRepository(ctx, &cloudv1beta1.RemoveRepositoryRequest{OperationId: cloud.NewOperation(), ProjectId: orchard, RepositoryId: id})
	noError(t, err)
	again, err := lead.AddRepository(ctx, order)
	if err != nil || again.GetRepository().GetId() != id || again.GetRepository().GetAddress() != order.GetAddress() {
		t.Errorf("once more: %v, %v, want %v", again, err, first)
	}
	left, err := lead.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{ProjectId: orchard})
	if err != nil || len(left.GetRepositories()) != 0 {
		t.Errorf("the repository is back: %v, %v", left, err)
	}
}

// One id is for one order, also when another one is about the same two things.
func TestAnotherChangeWithTheIDOfAnOrder(t *testing.T) {
	s, _ := farm(t)
	admin, operation := s.projectsOf("admin"), cloud.NewOperation()
	_, err := admin.AppointProjectAdmin(t.Context(), &cloudv1beta1.AppointProjectAdminRequest{OperationId: operation, ProjectId: orchard, PersonId: s.ids["member"]})
	noError(t, err)
	_, err = admin.DismissProjectAdmin(t.Context(), &cloudv1beta1.DismissProjectAdminRequest{OperationId: operation, ProjectId: orchard, PersonId: s.ids["member"]})
	wantCode(t, "a dismissal with the id of the appointment", err, cloud.OperationReused)
}

// Somebody can be a member and an admin of a project, and is shown as an admin.
func TestAnAdminWhoIsAMemberIsAnAdmin(t *testing.T) {
	for _, kinds := range [][]string{{"admin_of", "member_of"}, {"member_of", "admin_of"}} {
		s, _ := farm(t)
		s.enter("both")
		for _, kind := range kinds {
			s.link(kind, "both", meadow)
		}
		res, err := s.projectsOf("both").ListProjects(t.Context(), &cloudv1beta1.ListProjectsRequest{})
		if noError(t, err); len(res.GetProjects()) != 1 || res.GetProjects()[0].GetMyRole() != cloudv1beta1.ProjectRole_PROJECT_ROLE_ADMIN {
			t.Errorf("%v: %v", kinds, res.GetProjects())
		}
	}
}

// A mark is for the list of one project. What happens in another one does not end it.
func TestAMarkIsForOneProject(t *testing.T) {
	s, _ := farm(t)
	s.link("member_of", "member", meadow)
	s.link("member_of", "target", meadow)
	list := func(project, mark string) (string, error) {
		res, err := s.projectsOf("member").ListMembers(t.Context(), &cloudv1beta1.ListMembersRequest{ProjectId: project, PageSize: 1, PageToken: mark})
		return res.GetNextPageToken(), err
	}
	mark, err := list(orchard, "")
	if noError(t, err); mark == "" {
		t.Fatal("there is one page only")
	}
	if _, err := list(meadow, mark); err == nil {
		t.Error("it works for another project")
	}
	s.unlink("member_of", "member", meadow)
	if _, err := list(orchard, mark); err != nil {
		t.Errorf("after a change in another project: %v", err)
	}
}

// Whoever can lose a right by one of these changes gets no answer that was made before it, and
// the next one goes by what holds now. That is everybody in the project: see ADR 0054. People
// of another project get theirs, and the admin hears of the change.
func TestALostProjectDropsTheAnswersOfBefore(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*site, cloudv1beta1.ProjectService, string) error
		loses  string
		// near is somebody else in the project, who asks again and has what they had. keeps is
		// somebody of another project, whose answer goes out all the same.
		near, keeps string
		rows        int // that the one who loses gets when they ask again
	}{
		"a member is taken out": {loses: "member", near: "target", keeps: "outsider", change: func(s *site, admin cloudv1beta1.ProjectService, _ string) error {
			_, err := admin.RemoveMember(t.Context(), &cloudv1beta1.RemoveMemberRequest{OperationId: cloud.NewOperation(), ProjectId: orchard, PersonId: s.ids["member"]})
			return err
		}},
		"a Project Admin is dismissed": {loses: "lead", near: "target", keeps: "outsider", rows: 1, change: func(s *site, admin cloudv1beta1.ProjectService, _ string) error {
			_, err := admin.DismissProjectAdmin(t.Context(), &cloudv1beta1.DismissProjectAdminRequest{OperationId: cloud.NewOperation(), ProjectId: orchard, PersonId: s.ids["lead"]})
			return err
		}},
		// Nobody can say at once whom this is about, so everybody asks again.
		"a repository is unlinked": {loses: "target", change: func(_ *site, admin cloudv1beta1.ProjectService, repository string) error {
			_, err := admin.RemoveRepository(t.Context(), &cloudv1beta1.RemoveRepositoryRequest{OperationId: cloud.NewOperation(), ProjectId: orchard, RepositoryId: repository})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, repositories := farm(t)
			s.link("member_of", "lead", orchard)
			mine := func(who string) (int, error) {
				res, err := s.projectsOf(who).ListMyRepositories(t.Context(), &cloudv1beta1.ListMyRepositoriesRequest{})
				return len(res.GetRepositories()), err
			}
			for _, who := range []string{c.near, c.keeps, c.loses} {
				if who == "" {
					continue
				}
				if n, err := mine(who); err != nil || n != 1 {
					t.Fatalf("%s has %d repositories before, %v", who, n, err)
				}
			}
			var changed error
			s.at(beforeSend, func() { changed = c.change(s, s.projectsOf("admin"), repositories[orchard]) })
			n, err := mine(c.loses)
			if n != 0 || cloud.CodeOf(err) != again {
				t.Errorf("an answer from before goes out: %d rows, %v", n, err)
			}
			if changed != nil {
				t.Errorf("the admin hears %v", changed)
			}
			if n, err := mine(c.loses); err != nil || n != c.rows {
				t.Errorf("asked again: %d rows, want %d, %v", n, c.rows, err)
			}
			if c.keeps == "" {
				return
			}
			change := func() {
				s, repositories = farm(t)
				s.link("member_of", "lead", orchard)
				s.at(beforeSend, func() { changed = c.change(s, s.projectsOf("admin"), repositories[orchard]) })
			}
			change()
			if n, err := mine(c.near); n != 0 || cloud.CodeOf(err) != cloud.Unavailable || changed != nil {
				t.Errorf("somebody else in the project gets %d rows, %v, and the admin hears %v", n, err, changed)
			}
			if n, err := mine(c.near); err != nil || n != 1 {
				t.Errorf("somebody else in the project, asked again: %d rows, %v", n, err)
			}
			change()
			if n, err := mine(c.keeps); err != nil || n != 1 || changed != nil {
				t.Errorf("somebody of another project gets %d rows, %v, and the admin hears %v", n, err, changed)
			}
		})
	}
}
