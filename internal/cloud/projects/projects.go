// Package projects answers for the projects of a Cloud, and changes them: which there are,
// and which people and repositories belong to them. Each answer and each change is asked of
// the rights by package decision.
package projects

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

var (
	// ErrExists refuses a name that is taken, and to add what is there already.
	ErrExists = errors.New("it exists already")
	// ErrStillAdmin refuses to take a Project Admin out of their project.
	ErrStillAdmin = errors.New("the Project Admin has to be dismissed first")
)

// Options is what the use cases need. All of it is needed.
type Options struct {
	Policy  *access.Policy
	Store   Store
	SignIns decision.SignIns
	// IsAddress says whether a text is the address of a repository in the one spelling that
	// everybody uses. Nothing else gets into the store, so no password in a URL does.
	IsAddress func(string) bool
	// Clock gives the time for the computers that date their work by it.
	Clock func(context.Context) (Sample, error)
}

// Projects is the use cases. It is safe for several requests at once.
type Projects struct {
	Options
	desk  *decision.Desk[View]
	pages *decision.Pages
}

// New makes Projects.
func New(ctx context.Context, o Options) (*Projects, error) {
	if o.IsAddress == nil || o.Clock == nil || o.Store == nil {
		return nil, errors.New("projects: the store, the addresses and the clock are needed")
	}
	desk, err := decision.New(o.Policy, o.Store, o.SignIns)
	if err != nil {
		return nil, err
	}
	pages, err := decision.NewPages(ctx, o.Store)
	if err != nil {
		return nil, err
	}
	return &Projects{o, desk, pages}, nil
}

type request = decision.Request[View]

// longestName is the most bytes of a project's name.
const longestName = 200

func isName(text string) bool {
	return text != "" && len(text) <= longestName && utf8.ValidString(text) && strings.TrimSpace(text) == text &&
		!strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
}

// order is one change that leaves a receipt.
type order struct {
	action access.Action
	// asked is what the caller sent. The same operation with another one is refused.
	asked []string
	// ids are those of the receipt. find can add what only the transaction knows.
	ids  map[string]string
	find func(Tx, map[string]string) error
	// about is the thing that the permit is for.
	about func(View, map[string]string) (access.Resource, error)
	// check refuses what the rights allow and the facts do not. It is not asked about an
	// operation that was done already.
	check func(Tx, map[string]string) error
	// lost says whether the change is in force and only its text is missing, as after a
	// restore from receipts. Then write alone runs, and there is no other receipt.
	lost func(Tx, map[string]string) (bool, error)
	// write stores what no receipt may hold.
	write func(Tx, map[string]string) error
	// answer reads what the caller hears, by the ids of the receipt. It is nil for a change
	// that has no answer.
	answer func(request, map[string]string) error
	// restricts is true for what takes something away, so it works in a full store.
	restricts bool
}

func (p *Projects) operation(who people.Subject, name string, asked ...string) (operation.Operation, error) {
	if !decision.IsID(name, "") {
		return operation.Operation{}, decision.FieldError{Field: "operation_id"}
	}
	text, err := json.Marshal(asked) // In a list no two requests look the same.
	if err != nil {
		return operation.Operation{}, err
	}
	return operation.New(who.Person(), who.Computer(), name, text)
}

// change makes a change, once for each operation.
func (p *Projects) change(ctx context.Context, who people.Subject, name string, o order) error {
	op, err := p.operation(who, name, append([]string{string(o.action)}, o.asked...)...)
	if err != nil {
		return err
	}
	var ids map[string]string // Those of the receipt, which are from the first time.
	permit := func(r request) error {
		res, err := o.about(r.View, o.ids)
		if err != nil {
			return err
		}
		_, err = r.Permit(o.action, res)
		return err
	}
	answer := func(r request) error { return o.answer(r, ids) }
	return p.desk.ChangeAndAnswer(ctx, who, permit, answer, func(allowed decision.Allowed, answered decision.Answered) (repeated bool, err error) {
		err = p.Store.Change(ctx, o.restricts, func(ctx context.Context, tx Tx) error {
			if o.find != nil {
				if err := o.find(tx, o.ids); err != nil {
					return err
				}
			}
			rule, err := allowed(ctx)
			if err != nil {
				return err
			}
			before, results, err := tx.Operation(op)
			if err != nil {
				return err
			}
			if o.lost != nil {
				// The result of such an order is the id of the thing. Others have a number.
				only := len(results) == 1 && decision.IsID(results[0], "repository")
				if before == nil {
					if only, err = o.lost(tx, o.ids); err != nil {
						return err
					}
				}
				if only {
					if ids, repeated, err = p.giveBack(tx, op, o, who.Person(), rule); err != nil {
						return reused(err)
					}
					return answered(ctx, tx.Note)
				}
			}
			if before == nil && o.check != nil {
				if err := o.check(tx, o.ids); err != nil {
					return err
				}
			}
			done, err := tx.Do(op, receipt.Change{Action: string(o.action), Actor: who.Person(), Rule: rule, IDs: o.ids})
			if err != nil {
				return reused(err)
			}
			if repeated = done.Repeated; !repeated && o.write != nil {
				if err := o.write(tx, o.ids); err != nil {
					return err
				}
			}
			if o.answer == nil {
				return nil
			}
			if ids, err = tx.Receipt(done.Number); err != nil {
				return err
			}
			return answered(ctx, tx.Note)
		})
		return repeated, err
	})
}

// giveBack stores the text of something that has lost it.
func (p *Projects) giveBack(tx Tx, op operation.Operation, o order, actor, rule string) (map[string]string, bool, error) {
	found, repeated, err := operation.Once(tx, op, func() ([]string, error) {
		if err := o.write(tx, o.ids); err != nil {
			return nil, err
		}
		return []string{o.ids[repositoryID]}, tx.Note(audit.Entry{Actor: actor, Action: string(o.action), Object: o.ids[pairID], Rule: rule})
	})
	if err != nil {
		return nil, false, err
	}
	return map[string]string{repositoryID: found[0]}, repeated, nil
}

// reused names the error for a surface, which knows the rules of people.
func reused(err error) error {
	if errors.Is(err, operation.ErrReused) {
		return fmt.Errorf("%w: %w", people.ErrOtherOrder, err)
	}
	return err
}

// project reads a project that the caller may read, as it is now.
func project(r request, who people.Subject, id string) (Listed, error) {
	one, err := opened(r, access.ProjectRead, r.View.Project, id)
	if err != nil {
		return Listed{}, err
	}
	roles, err := rolesOf(r.View, who.Person())
	return Listed{one, roles[id]}, err
}

func opened[T any](r request, a access.Action, read func(string) (access.Sealed[T], error), id string) (none T, err error) {
	sealed, err := read(id)
	if err != nil {
		return none, err
	}
	return access.Open(r.Guard, a, sealed)
}

// Create makes a project without members.
func (p *Projects) Create(ctx context.Context, who people.Subject, operation, name string) (out Listed, err error) {
	if !isName(name) {
		return Listed{}, decision.FieldError{Field: "name"}
	}
	err = p.change(ctx, who, operation, order{
		action: access.ProjectCreate, asked: []string{name},
		ids: map[string]string{projectID: id.New("project"), linkID: id.New("link")},
		find: func(tx Tx, ids map[string]string) (err error) {
			ids[organisationID], err = tx.Organisation()
			return err
		},
		about: func(_ View, ids map[string]string) (access.Resource, error) {
			return access.NewProjectResource(ids[projectID]), nil
		},
		check: func(tx Tx, _ map[string]string) error { return free(tx, name, "") },
		write: func(tx Tx, ids map[string]string) error { return tx.NameProject(ids[projectID], name) },
		answer: func(r request, ids map[string]string) (err error) {
			out, err = project(r, who, ids[projectID])
			return err
		},
	})
	if err != nil {
		return Listed{}, err
	}
	return out, nil
}

// free refuses a name that another project has.
func free(tx Tx, name, own string) error {
	other, err := tx.ProjectNamed(name)
	if err == nil && other != "" && other != own {
		err = ErrExists
	}
	return err
}

// Rename gives a project another name. It changes no rights, so there is no receipt.
func (p *Projects) Rename(ctx context.Context, who people.Subject, operationID, projectID, name string) (out Listed, err error) {
	switch {
	case !decision.IsID(projectID, "project"):
		return Listed{}, decision.FieldError{Field: "project_id"}
	case !isName(name):
		return Listed{}, decision.FieldError{Field: "name"}
	}
	op, err := p.operation(who, operationID, string(access.ProjectChange), projectID, name)
	if err != nil {
		return Listed{}, err
	}
	permit := func(r request) error {
		_, err := r.Permit(access.ProjectChange, access.ProjectResource(projectID))
		return err
	}
	answer := func(r request) (err error) {
		out, err = project(r, who, projectID)
		return err
	}
	err = p.desk.ChangeAndAnswer(ctx, who, permit, answer, func(allowed decision.Allowed, answered decision.Answered) (repeated bool, err error) {
		err = p.Store.Change(ctx, false, func(ctx context.Context, tx Tx) error {
			rule, err := allowed(ctx)
			if err != nil {
				return err
			}
			_, repeated, err = operation.Once(tx, op, func() ([]string, error) {
				if err := errors.Join(is(tx, projectID, ontology.Project), free(tx, name, projectID)); err != nil {
					return nil, err
				}
				if err := tx.NameProject(projectID, name); err != nil {
					return nil, err
				}
				return []string{projectID}, tx.Note(audit.Entry{Actor: who.Person(), Action: string(access.ProjectChange), Object: projectID, Rule: rule})
			})
			if err != nil {
				return reused(err)
			}
			return answered(ctx, tx.Note)
		})
		return repeated, err
	})
	if err != nil {
		return Listed{}, err
	}
	return out, nil
}

// is refuses an id that names no thing of this kind, as one that the caller may not have.
func is(v View, id string, kind ontology.Kind) error {
	n, ok, err := v.Node(id)
	if err == nil && (!ok || n.Kind != kind) {
		err = decision.ErrDenied
	}
	return err
}

// linked says whether a link holds now.
func linked(v View, kind ontology.Kind, from, to string) (bool, error) {
	links, err := v.LinksFrom(from)
	for _, l := range links {
		if l.Kind == kind && l.To == to {
			return true, err
		}
	}
	return false, err
}

// want gives an error unless a link holds, or unless it does not.
func want(v View, holds bool, kind ontology.Kind, from, to string, otherwise error) error {
	now, err := linked(v, kind, from, to)
	if err == nil && now != holds {
		err = otherwise
	}
	return err
}

// AddMember adds a person. It changes no role.
func (p *Projects) AddMember(ctx context.Context, who people.Subject, operation, project, person string) error {
	return p.link(ctx, who, operation, access.MemberAdd, project, person, func(tx Tx) error {
		one, ok, err := tx.Person(person)
		if err == nil && (!ok || one.State != people.Active) {
			err = decision.ErrDenied
		}
		if err != nil {
			return err
		}
		return want(tx, false, ontology.ProjectMember, person, project, ErrExists)
	})
}

// RemoveMember takes a person out of a project.
func (p *Projects) RemoveMember(ctx context.Context, who people.Subject, operation, project, person string) error {
	return p.link(ctx, who, operation, access.MemberRemove, project, person, func(tx Tx) error {
		if err := want(tx, false, ontology.ProjectAdmin, person, project, ErrStillAdmin); err != nil {
			return err
		}
		return want(tx, true, ontology.ProjectMember, person, project, decision.ErrDenied)
	})
}

// Appoint makes a member a Project Admin.
func (p *Projects) Appoint(ctx context.Context, who people.Subject, operation, project, person string) error {
	return p.link(ctx, who, operation, access.ProjectAdminAppoint, project, person, func(tx Tx) error {
		if err := want(tx, true, ontology.ProjectMember, person, project, decision.ErrDenied); err != nil {
			return err
		}
		return want(tx, false, ontology.ProjectAdmin, person, project, ErrExists)
	})
}

// Dismiss takes that role away. The person stays a member.
func (p *Projects) Dismiss(ctx context.Context, who people.Subject, operation, project, person string) error {
	return p.link(ctx, who, operation, access.ProjectAdminRemove, project, person, func(tx Tx) error {
		return want(tx, true, ontology.ProjectAdmin, person, project, decision.ErrDenied)
	})
}

// link changes one link between a person and a project.
func (p *Projects) link(ctx context.Context, who people.Subject, operation string, a access.Action, project, person string, check func(Tx) error) error {
	switch {
	case !decision.IsID(project, "project"):
		return decision.FieldError{Field: "project_id"}
	case !decision.IsID(person, "person"):
		return decision.FieldError{Field: "person_id"}
	}
	resource, ids := access.MembershipResource, map[string]string{projectID: project, personID: person, pairID: project + "/" + person}
	if a == access.ProjectAdminAppoint || a == access.ProjectAdminRemove {
		resource = access.AppointmentResource
	}
	adds := a == access.MemberAdd || a == access.ProjectAdminAppoint
	if adds {
		ids[linkID] = id.New("link")
	}
	var find func(Tx, map[string]string) error
	if a == access.MemberAdd {
		// So the receipt is enough to do it again in a copy from before they came.
		find = func(tx Tx, ids map[string]string) error {
			one, _, err := tx.Person(person)
			ids[issuerID], ids[subjectID] = one.Issuer, one.Subject
			return err
		}
	}
	return p.change(ctx, who, operation, order{
		action: a, asked: []string{project, person}, ids: ids, find: find, restricts: !adds,
		about: func(v View, _ map[string]string) (access.Resource, error) { return resource(v, project, person) },
		check: func(tx Tx, _ map[string]string) error {
			if err := is(tx, project, ontology.Project); err != nil {
				return err
			}
			return check(tx)
		},
	})
}

// RepositoryID makes the id of a repository from its address, in the one spelling that
// everybody uses. A copy of the installation that has lost the address, such as a restored
// one, gives it the same id again, and with it its links and the work in it. Nobody can go
// from an id to the address without the key. The way to it never changes.
func RepositoryID(key []byte, address string) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(address))
	return "repository_" + base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

// AddRepository links a repository to a project. An address that another project has is the
// same repository, and nobody hears that it is. One that is linked and has lost its address
// gets it back.
func (p *Projects) AddRepository(ctx context.Context, who people.Subject, operation, project, address string) (out Repository, err error) {
	switch {
	case !decision.IsID(project, "project"):
		return Repository{}, decision.FieldError{Field: "project_id"}
	case !p.IsAddress(address):
		return Repository{}, decision.FieldError{Field: "address"}
	}
	known := false
	err = p.change(ctx, who, operation, order{
		action: access.RepositoryAdd, asked: []string{project, address},
		ids: map[string]string{projectID: project, linkID: id.New("link")},
		find: func(tx Tx, ids map[string]string) error {
			found, err := tx.RepositoryAt(address)
			if known = found != ""; !known {
				found = tx.NewRepositoryID(address)
			}
			ids[repositoryID], ids[pairID] = found, project+"/"+found
			return err
		},
		about: aboutRepository,
		lost: func(tx Tx, ids map[string]string) (bool, error) {
			if known {
				return false, nil
			}
			return linked(tx, ontology.Includes, project, ids[repositoryID])
		},
		check: func(tx Tx, ids map[string]string) error {
			if err := is(tx, project, ontology.Project); err != nil {
				return err
			}
			return want(tx, false, ontology.Includes, project, ids[repositoryID], ErrExists)
		},
		write: func(tx Tx, ids map[string]string) error {
			if known {
				return nil
			}
			return tx.PlaceRepository(ids[repositoryID], address)
		},
		answer: func(r request, ids map[string]string) (err error) {
			out, err = opened(r, access.RepositoryRead, r.View.Repository, ids[repositoryID])
			return err
		},
	})
	if err != nil {
		return Repository{}, err
	}
	return out, nil
}

func aboutRepository(v View, ids map[string]string) (access.Resource, error) {
	return access.ProjectRepositoryResource(v, ids[projectID], ids[repositoryID])
}

// RemoveRepository ends the link of a repository. The usage from before stays.
func (p *Projects) RemoveRepository(ctx context.Context, who people.Subject, operation, project, repository string) error {
	switch {
	case !decision.IsID(project, "project"):
		return decision.FieldError{Field: "project_id"}
	case !decision.IsID(repository, "repository"):
		return decision.FieldError{Field: "repository_id"}
	}
	return p.change(ctx, who, operation, order{
		action: access.RepositoryRemove, asked: []string{project, repository}, restricts: true,
		ids:   map[string]string{projectID: project, repositoryID: repository, pairID: project + "/" + repository},
		about: aboutRepository,
		check: func(tx Tx, _ map[string]string) error {
			return want(tx, true, ontology.Includes, project, repository, decision.ErrDenied)
		},
	})
}
