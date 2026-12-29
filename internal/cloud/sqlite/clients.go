package sqlite

import (
	"context"
	"encoding/json"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

const (
	qClient = `SELECT c.id, COALESCE(c.name, ''), (SELECT json_group_array(address) FROM
		(SELECT address FROM mcp_redirect WHERE client = c.id ORDER BY address)) FROM mcp_client c `
	qOneClient = qClient + `WHERE c.id = ?`
	// ?3 are the projects of the terms, which say nothing about a tool.
	qClients     = qClient + `WHERE c.id > ?1 AND ?2 AND ?3 IS NOT NULL ORDER BY c.id LIMIT ?4`
	qClientNamed = `SELECT id FROM mcp_client WHERE name = ?`
)

// Clients is the store for the AI tools that are registered.
func (s *Store) Clients() clients.Store {
	return clientStore{decisions[clients.View]{s, func(v View) clients.View { return clientView{v} }}}
}

type clientStore struct{ decisions[clients.View] }

func (c clientStore) Change(ctx context.Context, restricts bool, fn func(context.Context, clients.Tx) error) error {
	return peopleStore{c.s}.write(ctx, restricts, func(ctx context.Context, t people.Tx) error {
		tx, ok := t.(peopleTx)
		if !ok {
			return ErrOutside
		}
		return fn(ctx, clientTx{projectTx{projectView{tx.View}, tx, ctx}})
	})
}

type clientView struct{ View }

// Clients implements clients.View. Nobody may see a part of them, so the terms are all or
// nothing.
func (v clientView) Clients(t access.Terms, after string, limit int) ([]access.Sealed[clients.Client], error) {
	var broken error
	out, err := listOf(v.View, t, access.MCPClient, qClients, after, []any{limit}, func(r sqlitefile.Row) clients.Client {
		one, err := clientOf(r)
		if err != nil {
			broken = err
		}
		return one
	}, func(one clients.Client) (access.Resource, error) { return access.MCPClientResource(one.ID), nil })
	if err == nil {
		err = broken
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Client implements clients.View.
func (v clientView) Client(id string) (one clients.Client, ok bool, err error) {
	var broken error
	if ok, err = v.one(qOneClient, []any{id}, func(r sqlitefile.Row) { one, broken = clientOf(r) }); err == nil {
		err = broken
	}
	return one, ok && err == nil, err
}

func clientOf(r sqlitefile.Row) (clients.Client, error) {
	one := clients.Client{ID: r.Text(0), Name: r.Text(1)}
	return one, json.Unmarshal([]byte(r.Text(2)), &one.Redirects)
}

// clientTx has the receipts and the operations of every change that leaves a receipt.
type clientTx struct{ projectTx }

// Clients implements clients.View.
func (t clientTx) Clients(terms access.Terms, after string, limit int) ([]access.Sealed[clients.Client], error) {
	return clientView{t.View}.Clients(terms, after, limit)
}

// Client implements clients.View.
func (t clientTx) Client(id string) (clients.Client, bool, error) {
	return clientView{t.View}.Client(id)
}

// ClientNamed implements clients.Tx.
func (t clientTx) ClientNamed(name string) (string, error) { return t.idBy(qClientNamed, name) }

// DescribeClient implements clients.Tx.
func (t clientTx) DescribeClient(c clients.Client) error {
	if err := t.tx.run(`UPDATE mcp_client SET name = ? WHERE id = ?`, c.Name, c.ID); err != nil {
		return err
	}
	for _, address := range c.Redirects {
		if err := t.tx.run(`INSERT INTO mcp_redirect(client, address) VALUES (?, ?)`, c.ID, address); err != nil {
			return err
		}
	}
	return nil
}

// AddMissingClient implements clients.Rows.
func (t peopleTx) AddMissingClient(id string) error {
	return t.run(`INSERT INTO mcp_client(id, added_at) VALUES (?, ?) ON CONFLICT(id) DO NOTHING`, id, t.At())
}

// RemoveClient implements clients.Rows. Its addresses go with it.
func (t peopleTx) RemoveClient(id string) error {
	return t.run(`DELETE FROM mcp_client WHERE id = ?`, id)
}
