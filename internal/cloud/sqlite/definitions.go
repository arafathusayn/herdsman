package sqlite

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// defined are the kinds of nodes that Definitions writes.
const defined = "SELECT id FROM node WHERE kind IN ('project', 'repository')"

// Definitions writes, as JSON, the projects and repositories with the links between them
// that hold, and what the register calls their definition. It names no people.
// Nothing in this program reads what it writes: it is for a person who has to set up a new
// installation by hand.
func (s *Store) Definitions(ctx context.Context, out io.Writer) error {
	type link struct{ Kind, From, To string }
	doc := struct {
		Note  string
		Nodes []graph.Node
		Links []link
		// Tables are rows by table.
		Tables map[string][]map[string]string
	}{Note: "for reading only; it cannot be taken in", Tables: map[string][]map[string]string{}}
	err := s.Read(ctx, func(v View) error {
		if err := v.c.Query("SELECT id, kind FROM node WHERE id IN ("+defined+") ORDER BY kind, id", nil, func(r sqlitefile.Row) error {
			doc.Nodes = append(doc.Nodes, graph.Node{ID: r.Text(0), Kind: r.Text(1)})
			return nil
		}); err != nil {
			return err
		}
		if err := v.c.Query("SELECT kind, src, dst FROM link WHERE to_at IS NULL AND src IN ("+defined+") AND dst IN ("+defined+") ORDER BY kind, src, dst",
			nil, func(r sqlitefile.Row) error {
				doc.Links = append(doc.Links, link{r.Text(0), r.Text(1), r.Text(2)})
				return nil
			}); err != nil {
			return err
		}
		for _, t := range s.tables {
			if len(t.definition) == 0 {
				continue
			}
			q := "SELECT " + strings.Join(t.definition, ", ") + " FROM " + t.name + " WHERE " + t.node + " IN (" + defined + ")"
			if err := v.c.Query(q, nil, func(r sqlitefile.Row) error {
				row := map[string]string{}
				for i, column := range t.definition {
					row[column] = r.Text(i)
				}
				doc.Tables[t.name] = append(doc.Tables[t.name], row)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(doc)
}
