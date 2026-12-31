package projects

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Role is what somebody is in one project.
type Role string

// The roles. Without one, a person is not in the project.
const (
	NoRole      Role = ""
	RoleMember  Role = "member"
	RoleOfAdmin Role = "admin"
)

// Listed is a project with what the caller is in it.
type Listed struct {
	Project
	Role Role
}

// rolesOf gives the role of a person in each of their projects. Everybody may know their
// own.
func rolesOf(v View, person string) (map[string]Role, error) {
	links, err := v.LinksFrom(person)
	out := map[string]Role{}
	for _, l := range links {
		switch {
		case l.Kind == ontology.ProjectAdmin:
			out[l.To] = RoleOfAdmin
		case l.Kind == ontology.ProjectMember && out[l.To] == NoRole:
			out[l.To] = RoleMember
		}
	}
	return out, err
}

// List gives the projects that somebody may see, by their id. mark is the next of the page
// before, and the next one is empty at the end. That holds for every list here.
func (p *Projects) List(ctx context.Context, who people.Subject, size int, mark string) (out []Listed, next string, err error) {
	err = p.desk.Read(ctx, who, func(r request) error {
		found, more, err := decision.Page(p.pages, r.Guard, access.ProjectRead, access.Question{Method: "ProjectService/ListProjects"}, size, mark,
			func(after string, limit int) ([]access.Sealed[Project], error) {
				return r.View.Projects(r.Filter(access.ProjectRead).Terms(), after, limit)
			}, func(one Project) string { return one.ID })
		if err != nil {
			return err
		}
		roles, err := rolesOf(r.View, who.Person())
		out, next = make([]Listed, len(found)), more
		for i, one := range found {
			out[i] = Listed{one, roles[one.ID]}
		}
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// Person is somebody in a project, with their address.
type Person struct {
	Member
	Email string
}

// Members gives the people of a project, by their id.
func (p *Projects) Members(ctx context.Context, who people.Subject, project string, size int, mark string) (out []Person, next string, err error) {
	err = p.within(ctx, who, project, func(r request) error {
		found, more, err := decision.Page(p.pages, r.Guard, access.MemberRead, about("ListMembers", project), size, mark,
			func(after string, limit int) ([]access.Sealed[Member], error) {
				return r.View.Members(project, r.Filter(access.MemberRead).Terms(), after, limit)
			}, func(one Member) string { return one.Person })
		if err != nil {
			return err
		}
		out, next = make([]Person, len(found)), more
		sealed := make([]access.Sealed[people.Person], len(found))
		for i, one := range found {
			out[i].Member = one
			person, _, err := r.View.Person(one.Person)
			if err != nil {
				return err
			}
			res, err := access.PersonResource(r.View, one.Person)
			if err != nil {
				return err
			}
			sealed[i] = access.Seal(person, res)
		}
		// Whom the caller may not read stays without an address.
		open, err := access.OpenAll(r.Guard, access.PersonRead, sealed)
		for i := range out {
			if at := slices.IndexFunc(open, func(one people.Person) bool { return one.ID == out[i].Person }); at >= 0 {
				out[i].Email = open[at].Email
			}
		}
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// Repositories gives the repositories of a project, by their id.
func (p *Projects) Repositories(ctx context.Context, who people.Subject, project string, size int, mark string) (out []Repository, next string, err error) {
	err = p.within(ctx, who, project, func(r request) (err error) {
		out, next, err = decision.Page(p.pages, r.Guard, access.RepositoryRead, about("ListRepositories", project), size, mark,
			func(after string, limit int) ([]access.Sealed[Repository], error) {
				return r.View.Repositories(project, r.Filter(access.RepositoryRead).Terms(), after, limit)
			}, func(one Repository) string { return one.ID })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// about is the question of a list in one project. A change in another project does not end
// it.
func about(method, project string) access.Question {
	return access.Question{Method: "ProjectService/" + method, Text: project, Projects: []string{project}}
}

// within reads something in a project that the caller may see.
func (p *Projects) within(ctx context.Context, who people.Subject, project string, fn func(request) error) error {
	if !decision.IsID(project, "project") {
		return decision.FieldError{Field: "project_id"}
	}
	return p.desk.Read(ctx, who, func(r request) error {
		if _, err := opened(r, access.ProjectRead, r.View.Project, project); err != nil {
			return err
		}
		return fn(r)
	})
}

// Sample is the time of an answer, by which a computer dates its work. Run names the run of
// the Cloud's clock.
type Sample struct {
	At  time.Time
	Run string
}

// Own is a repository in one of the caller's own projects.
type Own struct {
	Mine
	ProjectName string
}

// Mine gives the repositories of the projects that somebody is a member of, by the id of
// the project and then of the repository. The sample is empty while the time is not known.
func (p *Projects) Mine(ctx context.Context, who people.Subject, size int, mark string) (out []Own, next string, now Sample, err error) {
	if size, err = decision.PageSize(size); err != nil {
		return nil, "", Sample{}, err
	}
	err = p.desk.Read(ctx, who, func(r request) error {
		out, next = nil, ""
		links, err := r.View.LinksFrom(who.Person())
		if err != nil {
			return err
		}
		q := access.Question{Method: "ProjectService/ListMyRepositories"}
		for _, l := range links {
			if l.Kind == ontology.ProjectMember {
				q.Projects = append(q.Projects, l.To)
			}
		}
		if len(q.Projects) == 0 {
			if mark != "" {
				return decision.ErrListChanged // Without a project the question would be about all.
			}
			r.Filter(access.RepositoryRead) // It writes down that somebody asked and may read none.
			return nil
		}
		found, more, err := decision.Page(p.pages, r.Guard, access.RepositoryRead, q, size, mark,
			func(after string, limit int) ([]access.Sealed[Mine], error) {
				project, repository, _ := strings.Cut(after, "/")
				return r.View.Mine(who.Person(), r.Filter(access.RepositoryRead).Terms(), project, repository, limit)
			}, func(one Mine) string { return one.Project + "/" + one.Repository.ID })
		if err != nil {
			return err
		}
		names := map[string]string{}
		for _, one := range found {
			if _, known := names[one.Project]; !known {
				project, err := opened(r, access.ProjectRead, r.View.Project, one.Project)
				if err != nil {
					return err
				}
				names[one.Project] = project.Name
			}
			out = append(out, Own{one, names[one.Project]})
		}
		next = more
		return nil
	})
	if err != nil {
		return nil, "", Sample{}, err
	}
	// It is taken after the read, so no membership or link in the answer is younger than it.
	// Without a time the answer is good as well, and it is no sample.
	if now, err = p.Clock(ctx); err != nil {
		now = Sample{}
	}
	return out, next, now, nil
}
