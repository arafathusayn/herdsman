package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

const (
	projectsPath, projectPath, memberPath, askProject = "/projects", "/projects/project", "/projects/member", "/projects/confirm"
	projectsNav                                       = "projects"
)

// Projects answers for projects. *projects.Projects does.
type Projects interface {
	Create(ctx context.Context, who people.Subject, operation, name string) (projects.Listed, error)
	Rename(ctx context.Context, who people.Subject, operation, project, name string) (projects.Listed, error)
	List(ctx context.Context, who people.Subject, size int, mark string) ([]projects.Listed, string, error)
	One(ctx context.Context, who people.Subject, project string) (projects.Listed, error)
	Names(ctx context.Context, who people.Subject, ids []string) (map[string]string, error)
	Members(ctx context.Context, who people.Subject, project string, size int, mark string) ([]projects.Person, string, error)
	Member(ctx context.Context, who people.Subject, project, person string) (projects.Person, error)
	AddMember(ctx context.Context, who people.Subject, operation, project, person string) error
	RemoveMember(ctx context.Context, who people.Subject, operation, project, person string) error
	Appoint(ctx context.Context, who people.Subject, operation, project, person string) error
	Dismiss(ctx context.Context, who people.Subject, operation, project, person string) error
	Repositories(ctx context.Context, who people.Subject, project string, size int, mark string) ([]projects.Repository, string, error)
	Repository(ctx context.Context, who people.Subject, project, repository string) (projects.Repository, error)
	AddRepository(ctx context.Context, who people.Subject, operation, project, address string) (projects.Repository, error)
	RemoveRepository(ctx context.Context, who people.Subject, operation, project, repository string) error
	May(ctx context.Context, who people.Subject, changes ...projects.Change) (map[projects.Change]bool, error)
}

var (
	errNobody  = errors.New("nobody has this email")
	errSeveral = errors.New("several people have this email")
)

func projectHref(id string) string { return projectPath + "?" + url.Values{"project": {id}}.Encode() }

func backToProject(f map[string]string) link {
	return link{projectHref(f["project"]), "Back to the project"}
}

// projectOrder is a change within a project that has a page of its own to ask for it.
type projectOrder struct {
	word        string
	action      string
	thing       string // the word for what it is about: "person" or "repository"
	title, text string
	button      string
	danger      bool
	fits        func(admin bool) bool // for a person
	path        string
}

// The texts say what the help of the commands says.
var projectOrders = []projectOrder{
	{"make-admin", "project_admin.appoint", "person", "Make an admin of this project", "They may then add and remove people and repositories of this project, and see its usage from now on. They become an admin of no other project.", "Make this person an admin", false, func(admin bool) bool { return !admin }, projectsPath + "/members/make-admin"},
	{"dismiss-admin", "project_admin.remove", "person", "Dismiss as an admin of this project", "They stay a member.", "Dismiss this admin", true, func(admin bool) bool { return admin }, projectsPath + "/members/dismiss-admin"},
	{"remove-member", "member.remove", "person", "Take out of the project", "They keep their sign-ins and their other projects.", "Take this person out", true, func(admin bool) bool { return !admin }, projectsPath + "/members/remove"},
	{"remove-repository", "repository.remove", "repository", "Take the repository out of the project", "Usage from before stays with the project, and the repository itself is not touched.", "Take this repository out", true, nil, projectsPath + "/repositories/remove"},
}

func (o Options) projectPages() []guard.Route {
	p := o.Projects
	within := func(do func(ctx context.Context, who people.Subject, operation, project, thing string) error, thing string) func(context.Context, people.Subject, string, map[string]string) error {
		return func(ctx context.Context, who people.Subject, operation string, f map[string]string) error {
			return do(ctx, who, operation, f["project"], f[thing])
		}
	}
	aPerson, aRepository := []string{"project", "person"}, []string{"project", "repository"}
	return []guard.Route{
		o.page(projectsPath, o.projects, "project.read"),
		o.page(projectPath, o.project, "project.read", "member.read", "person.read", "repository.read"),
		o.page(memberPath, o.member, "project.read", "member.read", "person.read"),
		o.page(askProject, o.askProject, "project.read", "member.read", "person.read", "repository.read"),
		o.change(change{
			path: projectsPath + "/create", action: "project.create", fields: []string{"name"}, done: "that the project was made. Whoever makes a project is not put into it.", at: projectsNav,
			do: func(ctx context.Context, who people.Subject, operation string, f map[string]string) error {
				made, err := p.Create(ctx, who, operation, f["name"])
				f["project"] = made.ID // No form has it, and the answer leads there.
				return err
			},
			back: func(f map[string]string) link { return link{projectHref(f["project"]), "Open the project"} },
		}),
		o.change(change{
			path: projectsPath + "/rename", action: "project.change", fields: []string{"project", "name"}, done: "the new name of the project.", noReceipt: true, at: projectsNav,
			do: func(ctx context.Context, who people.Subject, operation string, f map[string]string) error {
				_, err := p.Rename(ctx, who, operation, f["project"], f["name"])
				return err
			},
			back: backToProject,
		}),
		o.change(change{
			path: projectsPath + "/members/add", action: "member.add", reads: []string{"person.read"}, fields: aPerson, done: "that the person was put into the project, as a member.", at: projectsNav,
			do: o.addMember, back: backToProject,
		}),
		o.change(change{
			path: projectsPath + "/members/remove", action: "member.remove", fields: aPerson, done: "that the person was taken out of the project.", at: projectsNav,
			do: within(p.RemoveMember, "person"), back: backToProject,
		}),
		o.change(change{
			path: projectsPath + "/members/make-admin", action: "project_admin.appoint", fields: aPerson, done: "that the person was made an admin of the project.", at: projectsNav,
			do: within(p.Appoint, "person"), back: backToProject,
		}),
		o.change(change{
			path: projectsPath + "/members/dismiss-admin", action: "project_admin.remove", fields: aPerson, done: "that the person was dismissed as an admin of the project.", at: projectsNav,
			do: within(p.Dismiss, "person"), back: backToProject,
		}),
		o.change(change{
			path: projectsPath + "/repositories/add", action: "repository.add", fields: []string{"project", "address"}, done: "that the repository was linked to the project.", at: projectsNav,
			do: func(ctx context.Context, who people.Subject, operation string, f map[string]string) error {
				// What is wrong can have a password in it, so nothing repeats it.
				address, err := cloud.CanonicalRepository(strings.TrimSpace(f["address"]))
				if err != nil {
					return decision.FieldError{Field: "address"}
				}
				_, err = p.AddRepository(ctx, who, operation, f["project"], address)
				return err
			},
			back: backToProject,
		}),
		o.change(change{
			path: projectsPath + "/repositories/remove", action: "repository.remove", fields: aRepository, done: "that the repository was taken out of the project.", at: projectsNav,
			do: within(p.RemoveRepository, "repository"), back: backToProject,
		}),
	}
}

// addMember takes an id, or the email of somebody whom the caller may see.
func (o Options) addMember(ctx context.Context, who people.Subject, operation string, f map[string]string) error {
	person := strings.TrimSpace(f["person"])
	if strings.Contains(person, "@") {
		found, err := o.People.Find(ctx, who, person)
		switch {
		case err != nil:
			return err
		case len(found) == 0:
			return errNobody
		case len(found) > 1:
			return errSeveral
		}
		person = found[0].ID
	}
	return o.Projects.AddMember(ctx, who, operation, f["project"], person)
}

type projectRow struct{ ID, Name, Href, Role string }

func projectRowOf(p projects.Listed) projectRow {
	return projectRow{p.ID, p.Name, projectHref(p.ID), string(p.Role)}
}

func (o Options) projects(r *http.Request, who people.Subject) (view, error) {
	after := asking(r, "after")
	found, next, err := o.Projects.List(r.Context(), who, rows, after)
	if err != nil {
		return view{}, err
	}
	create := projects.Change{Action: "project.create"}
	may, err := o.Projects.May(r.Context(), who, create)
	about := struct {
		Projects        []projectRow
		Later, Create   bool
		Next, Operation string
	}{Later: after != "", Create: may[create], Operation: newOrder(who)}
	for _, p := range found {
		about.Projects = append(about.Projects, projectRowOf(p))
	}
	if next != "" {
		about.Next = projectsPath + "?" + url.Values{"after": {next}}.Encode()
	}
	return view{"projects", about}, err
}

// memberRow is a person in a project. Href is empty when the reader can do nothing about them.
type memberRow struct {
	Email, ID, Href string
	Admin, You      bool
}

func (m memberRow) Name() string { return shown(m.Email, m.ID) }

type repositoryRow struct{ Address, Remove string }

func (o Options) project(r *http.Request, who people.Subject) (view, error) {
	ctx, id := r.Context(), asking(r, "project")
	p, err := o.Projects.One(ctx, who, id)
	if err != nil {
		return view{}, err
	}
	peopleAfter, repositoriesAfter := asking(r, "people"), asking(r, "repositories")
	members, morePeople, err := o.Projects.Members(ctx, who, id, rows, peopleAfter)
	if err != nil {
		return view{}, err
	}
	repositories, moreRepositories, err := o.Projects.Repositories(ctx, who, id, rows, repositoriesAfter)
	if err != nil {
		return view{}, err
	}
	of := func(a string, thing string) projects.Change {
		return projects.Change{Action: a, Project: id, Thing: thing}
	}
	asks := []projects.Change{of("project.change", ""), of("member.add", ""), of("repository.add", "")}
	for _, m := range members {
		for _, order := range projectOrders {
			if order.fits != nil && order.fits(m.Admin) {
				asks = append(asks, of(order.action, m.Person))
			}
		}
	}
	for _, one := range repositories {
		asks = append(asks, of("repository.remove", one.ID))
	}
	may, err := o.Projects.May(ctx, who, asks...)
	if err != nil {
		return view{}, err
	}
	about := struct {
		projectRow
		Members                                   []memberRow
		Repositories                              []repositoryRow
		LaterPeople, LaterRepositories            bool
		NextPeople, NextRepositories, Usage       string
		Rename, AddMember, AddRepository          bool
		RenameOrder, MemberOrder, RepositoryOrder string
	}{
		projectRow: projectRowOf(p), LaterPeople: peopleAfter != "", LaterRepositories: repositoriesAfter != "",
		Usage:  usagePath + "/projects?" + url.Values{"project": {id}}.Encode(),
		Rename: may[asks[0]], AddMember: may[asks[1]], AddRepository: may[asks[2]],
		RenameOrder: newOrder(who), MemberOrder: newOrder(who), RepositoryOrder: newOrder(who),
	}
	for _, m := range members {
		row := memberRow{Email: m.Email, ID: m.Person, Admin: m.Admin, You: m.Person == who.Person()}
		for _, order := range projectOrders {
			if order.thing == "person" && may[of(order.action, m.Person)] {
				row.Href = memberPath + "?" + url.Values{"project": {id}, "person": {m.Person}}.Encode()
			}
		}
		about.Members = append(about.Members, row)
	}
	for _, one := range repositories {
		row := repositoryRow{Address: shown(one.Address, one.ID)}
		if may[of("repository.remove", one.ID)] {
			row.Remove = askProject + "?" + url.Values{"project": {id}, "repository": {one.ID}, "do": {"remove-repository"}}.Encode()
		}
		about.Repositories = append(about.Repositories, row)
	}
	if morePeople != "" {
		about.NextPeople = projectPath + "?" + url.Values{"project": {id}, "people": {morePeople}}.Encode()
	}
	if moreRepositories != "" {
		about.NextRepositories = projectPath + "?" + url.Values{"project": {id}, "repositories": {moreRepositories}}.Encode()
	}
	return view{"project", about}, nil
}

// orders gives what the caller could do about one person or repository of a project.
func (o Options) orders(ctx context.Context, who people.Subject, project, kind, thing string, admin bool) ([]projectOrder, error) {
	var fit []projectOrder
	var asks []projects.Change
	for _, order := range projectOrders {
		if order.thing == kind && (order.fits == nil || order.fits(admin)) {
			fit = append(fit, order)
			asks = append(asks, projects.Change{Action: order.action, Project: project, Thing: thing})
		}
	}
	may, err := o.Projects.May(ctx, who, asks...)
	var out []projectOrder
	for i, order := range fit {
		if may[asks[i]] {
			out = append(out, order)
		}
	}
	return out, err
}

func (o Options) member(r *http.Request, who people.Subject) (view, error) {
	ctx, id, person := r.Context(), asking(r, "project"), asking(r, "person")
	p, err := o.Projects.One(ctx, who, id)
	if err != nil {
		return view{}, err
	}
	m, err := o.Projects.Member(ctx, who, id, person)
	if err != nil {
		return view{}, err
	}
	orders, err := o.orders(ctx, who, id, "person", person, m.Admin)
	about := struct {
		Name, ID string
		Admin    bool
		Project  projectRow
		Offers   []offer
	}{shown(m.Email, m.Person), m.Person, m.Admin, projectRowOf(p), nil}
	for _, order := range orders {
		about.Offers = append(about.Offers, offer{order.title, order.text, askProject + "?" + url.Values{"project": {id}, "person": {person}, "do": {order.word}}.Encode(), order.danger})
	}
	return view{"member", about}, err
}

// askProject names the person or the repository, and the project.
func (o Options) askProject(r *http.Request, who people.Subject) (view, error) {
	ctx, id, word := r.Context(), asking(r, "project"), asking(r, "do")
	p, err := o.Projects.One(ctx, who, id)
	if err != nil {
		return view{}, err
	}
	for _, order := range projectOrders {
		if order.word != word {
			continue
		}
		thing, name, person, admin, back := asking(r, order.thing), "", "", false, projectHref(id)
		if order.thing == "person" {
			m, err := o.Projects.Member(ctx, who, id, thing)
			if err != nil {
				return view{}, err
			}
			name, person, admin, back = shown(m.Email, m.Person), m.Person, m.Admin, memberPath+"?"+url.Values{"project": {id}, "person": {thing}}.Encode()
		} else {
			one, err := o.Projects.Repository(ctx, who, id, thing)
			if err != nil {
				return view{}, err
			}
			name = shown(one.Address, one.ID)
		}
		can, err := o.orders(ctx, who, id, order.thing, thing, admin)
		if err != nil {
			return view{}, err
		}
		for _, one := range can {
			if one.word == word {
				return view{"confirm", asked{At: projectsNav, Title: order.title, Thing: name + ", in the project " + p.Name, ID: person, Text: []string{order.text}, Action: order.path, Button: order.button, Danger: order.danger,
					Operation: newOrder(who), Fields: []field{{"project", id}, {order.thing, thing}}, Back: link{back, "Cancel"}}}, nil
			}
		}
	}
	return view{}, decision.ErrDenied
}
