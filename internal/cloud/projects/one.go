package projects

import (
	"context"
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// One gives one project, as List does.
func (p *Projects) One(ctx context.Context, who people.Subject, project string) (out Listed, err error) {
	if !decision.IsID(project, "project") {
		return Listed{}, decision.FieldError{Field: "project_id"}
	}
	err = p.desk.Read(ctx, who, func(r request) error {
		found, err := opened(r, access.ProjectRead, r.View.Project, project)
		if err != nil {
			return err
		}
		roles, err := rolesOf(r.View, who.Person())
		out = Listed{found, roles[project]}
		return err
	})
	if err != nil {
		return Listed{}, err
	}
	return out, nil
}

// Names gives the names of these projects, as far as the caller may read them.
func (p *Projects) Names(ctx context.Context, who people.Subject, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	err := p.desk.Read(ctx, who, func(r request) error {
		clear(out)
		_ = r.Filter(access.ProjectRead) // In the audit this is one list.
		sealed := make([]access.Sealed[Project], len(ids))
		for i, id := range ids {
			if !decision.IsID(id, "project") {
				return decision.FieldError{Field: "project_id"}
			}
			var err error
			if sealed[i], err = r.View.Project(id); err != nil {
				return err
			}
		}
		found, err := access.OpenAll(r.Guard, access.ProjectRead, sealed)
		for _, one := range found {
			out[one.ID] = one.Name
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Member gives one person of a project, as Members does. Whoever is not in it is refused like
// somebody whom the caller may not see.
func (p *Projects) Member(ctx context.Context, who people.Subject, project, person string) (Person, error) {
	if !decision.IsID(person, "person") {
		return Person{}, decision.FieldError{Field: "person_id"}
	}
	return found(func(mark string) ([]Person, string, error) { return p.Members(ctx, who, project, mostRows, mark) },
		func(one Person) bool { return one.Person == person })
}

// Repository gives one repository of a project, as Repositories does.
func (p *Projects) Repository(ctx context.Context, who people.Subject, project, repository string) (Repository, error) {
	if !decision.IsID(repository, "repository") {
		return Repository{}, decision.FieldError{Field: "repository_id"}
	}
	return found(func(mark string) ([]Repository, string, error) {
		return p.Repositories(ctx, who, project, mostRows, mark)
	},
		func(one Repository) bool { return one.ID == repository })
}

const mostRows = 500

// found goes through the pages of a list to one row. So the list alone decides what is in it.
func found[T any](page func(mark string) ([]T, string, error), is func(T) bool) (none T, err error) {
	for mark := ""; ; {
		rows, next, err := page(mark)
		if err != nil {
			return none, err
		}
		if at := slices.IndexFunc(rows, is); at >= 0 {
			return rows[at], nil
		}
		if next == "" {
			return none, decision.ErrDenied
		}
		mark = next
	}
}

// Change is a change that somebody could make: to a project, or to a person or a repository in
// it. Without a thing it is about one that is not in the project yet. Action is its name in the
// table of rights.
type Change struct{ Action, Project, Thing string }

// about is what the rights are asked about, as when the change comes.
func (c Change) about(v View) (access.Resource, error) {
	thing := func(kind string) string {
		if c.Thing == "" {
			return kind + "_none"
		}
		return c.Thing
	}
	switch access.Action(c.Action) {
	case access.ProjectCreate:
		return access.NewProjectResource("project_none"), nil
	case access.ProjectChange:
		return access.ProjectResource(c.Project), nil
	case access.MemberAdd, access.MemberRemove:
		return access.MembershipResource(v, c.Project, thing("person"))
	case access.ProjectAdminAppoint, access.ProjectAdminRemove:
		return access.AppointmentResource(v, c.Project, thing("person"))
	case access.RepositoryAdd, access.RepositoryRemove:
		return access.ProjectRepositoryResource(v, c.Project, thing("repository"))
	}
	return access.Resource{}, nil // Of no type, so it is refused.
}

// May says for each of these whether the caller could make it now. See decision.Desk.Would.
func (p *Projects) May(ctx context.Context, who people.Subject, changes ...Change) (map[Change]bool, error) {
	asks := make([]decision.Ask[View], len(changes))
	for i, c := range changes {
		asks[i] = decision.Ask[View]{Action: access.Action(c.Action), About: c.about}
	}
	yes, err := p.desk.Would(ctx, who, asks)
	if err != nil {
		return nil, err
	}
	out := map[Change]bool{}
	for i, c := range changes {
		out[c] = yes[i]
	}
	return out, nil
}
