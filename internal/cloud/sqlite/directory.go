package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Directory is the store for the answers about people.
func (s *Store) Directory() directory.Store {
	return decisions[directory.View]{s, func(v View) directory.View { return v }}
}

// decisions implements decision.Store for the use cases that see the store as a V.
type decisions[V decision.View] struct {
	s  *Store
	as func(View) V
}

func (d decisions[V]) Read(ctx context.Context, fn func(V) error) error {
	return unavailable(d.s.Read(ctx, func(v View) error { return fn(d.as(v)) }))
}

func (d decisions[V]) Joined(ctx context.Context, fn func(V) error) error {
	if on, ok := ctx.Value(d.s).(*running); ok && on.reads && !on.over { // One of askedUsage.
		err := fn(d.as(on.tx.View))
		on.failed = errors.Join(on.failed, err)
		return err
	}
	return d.s.Joined().Look(ctx, func(t change.Tx) error {
		tx, ok := t.(peopleTx)
		if !ok {
			return errors.New("this transaction does not know the people")
		}
		return fn(d.as(tx.View))
	})
}

func (d decisions[V]) Record(ctx context.Context, entries []audit.Entry, allowed bool, look func(V)) error {
	actions := make([]string, len(entries))
	for i, e := range entries {
		actions[i] = e.Action
	}
	return unavailable(d.s.write(ctx, allowed && d.s.actions.Restrict(actions...), func(tx changeTx) error {
		for _, e := range entries {
			if err := tx.Note(e); err != nil {
				return err
			}
		}
		look(d.as(tx.View))
		return nil
	}))
}

// What access reads of a person, beside who they are.
const (
	removedAttr = "removed"
	endedAttr   = "access_ended"
)

const (
	qNode          = `SELECT kind FROM node WHERE id = ?`
	qLive          = `SELECT kind, src, dst, from_at, generation FROM link WHERE to_at IS NULL AND `
	qRevision      = `SELECT COALESCE(MAX(number), 0) FROM receipt`
	qOrganisations = `SELECT id FROM node WHERE kind = 'organisation' LIMIT 2`

	// ?1 is the id after which the page begins, ?2 whether everybody is let through, ?3 the
	// reader or nobody, ?4 their projects, and ?5 the kinds of links that put a person into
	// one.
	qPeople = qPerson + `WHERE p.id > ?1 AND (?2 OR p.id = ?3 OR EXISTS (SELECT 1 FROM link l WHERE l.src = p.id AND l.to_at IS NULL
		AND l.kind IN (SELECT value FROM json_each(?5)) AND l.dst IN (SELECT value FROM json_each(?4)))) ORDER BY p.id LIMIT ?6`
)

// inProject are the links that put a person into a project. See access.PersonResource.
const inProject = `["admin_of","member_of"]`

// Node implements access.Graph. A person comes with what a decision reads of them, and
// everything else with its kind alone.
func (v View) Node(id string) (ontology.Node, bool, error) {
	n := ontology.Node{ID: id}
	ok, err := v.one(qNode, []any{id}, func(r sqlitefile.Row) { n.Kind = ontology.Kind(r.Text(0)) })
	if err != nil || !ok || n.Kind != ontology.Person {
		return n, ok, err
	}
	p, ok, err := v.Person(id)
	if err != nil || !ok {
		return ontology.Node{}, false, err
	}
	n.Attrs = map[string]string{"issuer": p.Issuer, "subject": p.Subject}
	if p.State != people.Active {
		n.Attrs[removedAttr] = "yes"
	}
	switch {
	case p.Undated:
		n.Attrs[endedAttr] = "undated" // Which is no time, so every sign-in is over.
	case !p.Ended.IsZero():
		n.Attrs[endedAttr] = strconv.FormatInt(p.Ended.UnixMilli(), 10)
	}
	return n, true, nil
}

// LinksFrom implements access.Graph.
func (v View) LinksFrom(id string) ([]ontology.Link, error) { return v.live("src = ?", id) }

// LinksTo implements access.Graph.
func (v View) LinksTo(id string) ([]ontology.Link, error) { return v.live("dst = ?", id) }

func (v View) live(where, id string) ([]ontology.Link, error) {
	var out []ontology.Link
	err := v.c.Query(qLive+where, []any{id}, func(r sqlitefile.Row) error {
		out = append(out, ontology.Link{Kind: ontology.Kind(r.Text(0)), From: r.Text(1), To: r.Text(2), Since: r.Int64(3), Generation: r.Int64(4)})
		return nil
	})
	return out, err
}

// Revision implements access.Graph. Each change that rights depend on has a receipt, and
// nothing else has one.
func (v View) Revision() (n int64, err error) {
	_, err = v.one(qRevision, nil, func(r sqlitefile.Row) { n = r.Int64(0) })
	return n, err
}

// Seen implements access.Graph. There are no items of task tools yet.
func (v View) Seen(string, string) (int64, error) {
	return 0, errors.New("nothing is known of the items of task tools")
}

// People implements directory.View.
func (v View) People(t access.Terms, after string, limit int) ([]access.Sealed[people.Person], error) {
	if t.Type != access.Person {
		return nil, nil // Nobody may read anybody.
	}
	projects, err := json.Marshal(slices.Sorted(maps.Keys(t.Projects)))
	if err != nil {
		return nil, err
	}
	var found []people.Person
	err = v.c.Query(qPeople, []any{after, t.All, t.Owner, string(projects), inProject, limit}, func(r sqlitefile.Row) error {
		found = append(found, personOf(r))
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]access.Sealed[people.Person], len(found))
	for i, p := range found {
		res, err := access.PersonResource(v, p.ID)
		if err != nil {
			return nil, err
		}
		out[i] = access.Seal(p, res)
	}
	return out, nil
}

// Role implements directory.View.
func (v View) Role(id string) (none access.Sealed[directory.Role], err error) {
	links, err := v.LinksFrom(id)
	if err != nil {
		return none, err
	}
	res, err := access.RightsResource(v, id)
	if err != nil {
		return none, err
	}
	admin := slices.ContainsFunc(links, func(l ontology.Link) bool { return l.Kind == ontology.PlatformAdmin })
	return access.Seal(directory.Role{Person: id, PlatformAdmin: admin}, res), nil
}

// ErrOrganisation reports an installation that does not know which organisation it is for.
var ErrOrganisation = errors.New("the installation has to have one organisation")

// Organisation gives the id of the one that this installation is for.
func (s *Store) Organisation(ctx context.Context) (out string, err error) {
	err = s.Read(ctx, func(v View) (err error) { out, err = v.organisation(); return err })
	if err == nil && out == "" {
		err = ErrOrganisation
	}
	return out, err
}

func (v View) organisation() (string, error) {
	var ids []string
	err := v.c.Query(qOrganisations, nil, func(r sqlitefile.Row) error { ids = append(ids, r.Text(0)); return nil })
	switch {
	case err != nil:
		return "", err
	case len(ids) > 1:
		return "", fmt.Errorf("%w and has more", ErrOrganisation)
	case len(ids) == 0:
		return "", nil
	}
	return ids[0], nil
}

// MakeOrganisation makes the organisation that the installation is for, unless it is there.
func (s *Store) MakeOrganisation(ctx context.Context) error {
	return s.Write(ctx, func(tx Tx) error {
		have, err := tx.organisation()
		if err != nil || have != "" {
			return err
		}
		return tx.AddNode(graph.Node{ID: id.New("organisation"), Kind: string(ontology.Organisation)})
	})
}
