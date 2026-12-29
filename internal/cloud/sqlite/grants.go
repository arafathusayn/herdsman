package sqlite

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/grants"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

const qGrants = qFamily + `WHERE resource <> '' AND person = ? ORDER BY id`

// Grants is the store for what people let AI tools read.
func (s *Store) Grants() grants.Store {
	return grantStore{decisions[grants.View]{s, func(v View) grants.View { return grantView{v} }}}
}

type grantStore struct{ decisions[grants.View] }

// Note implements grants.Store.
func (g grantStore) Note(ctx context.Context, e audit.Entry) error {
	return g.s.Joined().Look(ctx, func(t change.Tx) error { return t.Note(e) })
}

type grantView struct{ View }

// Grants implements grants.View. The table lets a person read their own and nobody else's, so
// the owner is the only one of the terms that counts here.
func (v grantView) Grants(t access.Terms) (out []access.Sealed[people.Family], err error) {
	if t.Type != access.MCPGrant || t.Owner == "" {
		return nil, nil
	}
	err = v.c.Query(qGrants, []any{t.Owner}, func(r sqlitefile.Row) error {
		f := familyOf(r)
		out = append(out, access.Seal(f, access.MCPGrantResource(f.ID, f.Person)))
		return nil
	})
	return out, err
}
