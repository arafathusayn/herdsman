package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Projects is the store for the answers about projects, and for their changes.
func (s *Store) Projects() projects.Store {
	return projectStore{decisions[projects.View]{s, func(v View) projects.View { return projectView{v} }}}
}

type projectStore struct{ decisions[projects.View] }

func (p projectStore) Change(ctx context.Context, restricts bool, fn func(context.Context, projects.Tx) error) error {
	return peopleStore{p.s}.write(ctx, restricts, func(ctx context.Context, t people.Tx) error {
		tx, ok := t.(peopleTx)
		if !ok {
			return ErrOutside
		}
		return fn(ctx, projectTx{projectView{tx.View}, tx, ctx})
	})
}

// projectView has the queries about projects.
type projectView struct{ View }

// projectTx also writes. ctx carries the transaction, for Joined.
type projectTx struct {
	projectView
	tx  peopleTx
	ctx context.Context
}

// The terms are ?2, whether all rows pass, and ?3, the projects whose rows do.
const (
	qProject  = `SELECT n.id, COALESCE(p.name, n.id) FROM node n LEFT JOIN project_name p ON p.project = n.id WHERE n.kind = 'project' `
	qProjects = qProject + `AND n.id > ?1 AND (?2 OR n.id IN (SELECT value FROM json_each(?3))) ORDER BY n.id LIMIT ?4`

	// ?5 is somebody whose own row passes.
	qMembers = `SELECT src, MAX(kind = 'admin_of') FROM link WHERE dst = ?4 AND kind IN ('admin_of', 'member_of') AND to_at IS NULL
		AND src > ?1 AND (?2 OR dst IN (SELECT value FROM json_each(?3)) OR src = ?5) GROUP BY src ORDER BY src LIMIT ?6`

	qRepository   = `SELECT n.id, COALESCE(a.address, '') FROM node n LEFT JOIN repository_address a ON a.repository = n.id WHERE n.kind = 'repository' `
	qRepositories = qRepository + `AND n.id > ?1 AND n.id IN (SELECT dst FROM link WHERE src = ?4 AND kind = 'includes' AND to_at IS NULL
		AND (?2 OR src IN (SELECT value FROM json_each(?3)))) ORDER BY n.id LIMIT ?5`

	qMine = `SELECT a.repository, a.address, m.dst, m.generation, i.generation
		FROM link m JOIN link i ON i.src = m.dst AND i.kind = 'includes' AND i.to_at IS NULL
		JOIN repository_address a ON a.repository = i.dst
		WHERE m.src = ?4 AND m.kind = 'member_of' AND m.to_at IS NULL AND (m.dst, i.dst) > (?1, ?5)
		AND (?2 OR m.dst IN (SELECT value FROM json_each(?3))) ORDER BY m.dst, i.dst LIMIT ?6`

	qProjectNamed    = `SELECT project FROM project_name WHERE name = ?`
	qRepositoryAt    = `SELECT repository FROM repository_address WHERE address = ?`
	qNameProject     = `INSERT INTO project_name(project, name) VALUES (?, ?) ON CONFLICT(project) DO UPDATE SET name = excluded.name`
	qPlaceRepository = `INSERT INTO repository_address(repository, address) VALUES (?, ?)`
)

// Organisation implements projects.View.
func (v projectView) Organisation() (string, error) {
	out, err := v.organisation()
	if err == nil && out == "" {
		err = ErrOrganisation
	}
	return out, err
}

// Project implements projects.View.
func (v projectView) Project(id string) (access.Sealed[projects.Project], error) {
	return oneOf(v.View, qProject+`AND n.id = ?`, id, projectOf, v.sealProject, access.Project)
}

// Repository implements projects.View.
func (v projectView) Repository(id string) (access.Sealed[projects.Repository], error) {
	return oneOf(v.View, qRepository+`AND n.id = ?`, id, repositoryOf, v.sealRepository, access.Repository)
}

func projectOf(r sqlitefile.Row) projects.Project {
	return projects.Project{ID: r.Text(0), Name: r.Text(1)}
}

func repositoryOf(r sqlitefile.Row) projects.Repository {
	return projects.Repository{ID: r.Text(0), Address: r.Text(1)}
}

func (v projectView) sealProject(p projects.Project) (access.Resource, error) {
	return access.ProjectResource(p.ID), nil
}

func (v projectView) sealRepository(r projects.Repository) (access.Resource, error) {
	return access.RepositoryResource(v, r.ID)
}

// Projects implements projects.View.
func (v projectView) Projects(t access.Terms, after string, limit int) ([]access.Sealed[projects.Project], error) {
	return listOf(v.View, t, access.Project, qProjects, after, []any{limit}, projectOf, v.sealProject)
}

// Members implements projects.View.
func (v projectView) Members(project string, t access.Terms, after string, limit int) ([]access.Sealed[projects.Member], error) {
	return listOf(v.View, t, access.Membership, qMembers, after, []any{project, t.Owner, limit},
		func(r sqlitefile.Row) projects.Member {
			return projects.Member{Person: r.Text(0), Admin: r.Int64(1) == 1}
		},
		func(m projects.Member) (access.Resource, error) {
			return access.MembershipResource(v, project, m.Person)
		})
}

// Repositories implements projects.View.
func (v projectView) Repositories(project string, t access.Terms, after string, limit int) ([]access.Sealed[projects.Repository], error) {
	return listOf(v.View, t, access.Repository, qRepositories, after, []any{project, limit}, repositoryOf, v.sealRepository)
}

// Mine implements projects.View.
func (v projectView) Mine(person string, t access.Terms, afterProject, afterRepository string, limit int) ([]access.Sealed[projects.Mine], error) {
	return listOf(v.View, t, access.Repository, qMine, afterProject, []any{person, afterRepository, limit},
		func(r sqlitefile.Row) projects.Mine {
			return projects.Mine{
				Repository: projects.Repository{ID: r.Text(0), Address: r.Text(1)}, Project: r.Text(2),
				Membership: r.Int64(3), Link: r.Int64(4),
			}
		},
		func(m projects.Mine) (access.Resource, error) { return access.RepositoryResource(v, m.Repository.ID) })
}

// oneOf seals the row of an id. Without a row it is a thing of which nothing is known, and
// that is refused to everybody.
func oneOf[T any](v View, query, id string, read func(sqlitefile.Row) T, facts func(T) (access.Resource, error), kind access.Type) (none access.Sealed[T], err error) {
	var found T
	ok, err := v.one(query, []any{id}, func(r sqlitefile.Row) { found = read(r) })
	if err != nil {
		return none, err
	}
	res := access.Resource{Type: kind, ID: id}
	if ok {
		if res, err = facts(found); err != nil {
			return none, err
		}
	}
	return access.Seal(found, res), nil
}

// listOf runs a query with the terms as its first parameters, and seals each row with the
// facts of its own.
func listOf[T any](v View, t access.Terms, kind access.Type, query, after string, rest []any, read func(sqlitefile.Row) T, facts func(T) (access.Resource, error)) ([]access.Sealed[T], error) {
	if t.Type != kind {
		return nil, nil // Nobody may read any.
	}
	in, err := json.Marshal(slices.Sorted(maps.Keys(t.Projects)))
	if err != nil {
		return nil, err
	}
	var found []T
	if err := v.c.Query(query, append([]any{after, t.All, string(in)}, rest...), func(r sqlitefile.Row) error {
		found = append(found, read(r))
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]access.Sealed[T], len(found))
	for i, one := range found {
		res, err := facts(one)
		if err != nil {
			return nil, err
		}
		out[i] = access.Seal(one, res)
	}
	return out, nil
}

// Do implements projects.Tx.
func (t projectTx) Do(o operation.Operation, c receipt.Change) (change.Result, error) {
	return t.tx.s.Joined().Do(t.ctx, o, c)
}

// Receipt implements projects.Tx.
func (t projectTx) Receipt(number int64) (map[string]string, error) {
	rs, err := t.receipts("WHERE number = ?", number)
	if err == nil && len(rs) != 1 {
		err = errors.New("the receipt of an operation is missing")
	}
	if err != nil {
		return nil, err
	}
	return rs[0].IDs, nil
}

// Operation implements operation.Log.
func (t projectTx) Operation(o operation.Operation) ([]byte, []string, error) {
	return t.tx.Operation(o)
}

// KeepOperation implements operation.Log.
func (t projectTx) KeepOperation(o operation.Operation, results []string) error {
	return t.tx.KeepOperation(o, results)
}

// Note implements projects.Tx.
func (t projectTx) Note(e audit.Entry) error { return t.tx.Note(e) }

// ProjectNamed implements projects.Tx.
func (t projectTx) ProjectNamed(name string) (string, error) { return t.idBy(qProjectNamed, name) }

// RepositoryAt implements projects.Tx.
func (t projectTx) RepositoryAt(address string) (string, error) {
	return t.idBy(qRepositoryAt, address)
}

func (t projectTx) idBy(query, text string) (id string, err error) {
	_, err = t.one(query, []any{text}, func(r sqlitefile.Row) { id = r.Text(0) })
	return id, err
}

// NewRepositoryID implements projects.Tx.
func (t projectTx) NewRepositoryID(address string) string {
	return projects.RepositoryID(t.tx.s.repositoryKey, address)
}

// NameProject implements projects.Tx.
func (t projectTx) NameProject(id, name string) error {
	return t.text(id, "project", qNameProject, name)
}

// PlaceRepository implements projects.Tx. An address never changes: another one is another
// repository.
func (t projectTx) PlaceRepository(id, address string) error {
	return t.text(id, "repository", qPlaceRepository, address)
}

// text stores the text of a thing of this kind.
func (t projectTx) text(id, kind, query, text string) error {
	n, ok, err := t.Node(id)
	switch {
	case err != nil:
		return err
	case !ok || string(n.Kind) != kind:
		return graph.ErrUnknown
	}
	return t.tx.run(query, id, text)
}
