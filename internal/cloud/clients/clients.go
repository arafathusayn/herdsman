// Package clients has the AI tools that an admin registered, with the addresses that each may
// send a person's browser back to. They are public clients: none has a secret, so what is
// here can be read by every admin. What a person lets such a tool do is in package grants.
package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

var (
	// ErrExists refuses a name that another tool has. People could not tell them apart.
	ErrExists = errors.New("a tool with this name is registered already")
	// ErrUnknown refuses a tool that is not registered, or not with this address.
	ErrUnknown = errors.New("no tool is registered with this id and this address")
)

// Client is a tool that is registered. After a restore from receipts it has neither name nor
// addresses. Then nobody can let it in, and an admin removes it and registers it again.
type Client struct {
	ID, Name  string
	Redirects []string
}

// View reads in one transaction.
type View interface {
	decision.View
	// Clients gives what the terms let through, by the id, from the one after this one on.
	Clients(terms access.Terms, after string, limit int) ([]access.Sealed[Client], error)
	// Client is for the rules of this package. Of what it finds, a caller hears the name alone:
	// see Asking and Name.
	Client(id string) (Client, bool, error)
}

// Tx also writes.
type Tx interface {
	View
	// Do makes one of the Actions with its audit entry and its receipt, once for each
	// operation. Receipt gives the ids of a receipt by its number.
	Do(o operation.Operation, c receipt.Change) (change.Result, error)
	Receipt(number int64) (map[string]string, error)
	Operation(o operation.Operation) (digest []byte, results []string, err error)
	// ClientNamed finds the id, or "" when there is none.
	ClientNamed(name string) (id string, err error)
	// DescribeClient gives a client that is there its name and its addresses.
	DescribeClient(c Client) error
}

// Store keeps the clients in one place with the grants of people, their rights and the audit.
type Store interface {
	decision.Store[View]
	// Change runs fn in one transaction: all of it is kept, or nothing. The context that fn
	// gets carries it, for Joined. One that restricts may use the room that is kept free for
	// that. fn can run a second time.
	Change(ctx context.Context, restricts bool, fn func(context.Context, Tx) error) error
}

// clientID is the name of the id in a receipt. It never changes, because receipts are kept.
const clientID = "client"

// Rows is what a transaction has beside change.Things for the actions here.
type Rows interface {
	// AddMissingClient adds a client without a name, unless it is there.
	AddMissingClient(id string) error
	// RemoveClient deletes a client, if it is there, and EndTools the sign-ins of the tool.
	RemoveClient(id string) error
	EndTools(client string) error
}

// Actions are the changes that leave a receipt. The store is opened with them. A receipt
// holds ids only, so whoever does an addition again gets a client that nobody can use. A
// removal that is done again finds nothing of the client, or ends it with all of its grants.
func Actions() []change.Action {
	with := func(do func(Rows, string) error) func(change.Things, *receipt.Change) error {
		return func(t change.Things, c *receipt.Change) error {
			on, ok := t.(Rows)
			if !ok {
				return errors.New("this transaction does not know the AI tools")
			}
			return do(on, c.IDs[clientID])
		}
	}
	return []change.Action{
		{Name: string(access.MCPClientAdd), Object: clientID, Apply: with(Rows.AddMissingClient)},
		{Name: string(access.MCPClientRemove), Object: clientID, Restricts: true, Apply: with(func(on Rows, id string) error {
			return errors.Join(on.RemoveClient(id), on.EndTools(id))
		})},
	}
}

// Clients is the use cases. It is safe for several requests at once.
type Clients struct {
	desk  *decision.Desk[View]
	pages *decision.Pages
	store Store
}

// New makes Clients.
func New(ctx context.Context, policy *access.Policy, store Store, signIns decision.SignIns) (*Clients, error) {
	if store == nil {
		return nil, errors.New("clients: the store is needed")
	}
	desk, err := decision.New(policy, store, signIns)
	if err != nil {
		return nil, err
	}
	pages, err := decision.NewPages(ctx, store)
	if err != nil {
		return nil, err
	}
	return &Clients{desk, pages, store}, nil
}

const (
	longestName   = 100
	mostRedirects = 10
)

// isName takes what a page can show in one line. Letters that nobody sees are not in it, and
// so none that turns the line around.
func isName(text string) bool {
	return text != "" && len(text) <= longestName && utf8.ValidString(text) && strings.TrimSpace(text) == text &&
		!strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
}

// order is one change with a receipt.
type order struct {
	action access.Action
	// asked is what the caller sent. The same operation with another one is refused.
	asked     []string
	client    string
	restricts bool
	// check refuses what the rights allow and the facts do not. It is not asked about an
	// operation that was done already.
	check func(Tx) error
	// write stores what no receipt may hold.
	write func(Tx) error
}

// change makes a change, once for each operation, and gives the id of the client.
func (c *Clients) change(ctx context.Context, who people.Subject, operationID string, o order) (client string, err error) {
	if !decision.IsID(operationID, "") {
		return "", decision.FieldError{Field: "operation_id"}
	}
	text, err := json.Marshal(append([]string{string(o.action)}, o.asked...))
	if err != nil {
		return "", err
	}
	op, err := operation.New(who.Person(), who.Computer(), operationID, text)
	if err != nil {
		return "", err
	}
	permit := func(r decision.Request[View]) error {
		_, err := r.Permit(o.action, access.MCPClientResource(o.client))
		return err
	}
	err = c.desk.Change(ctx, who, permit, func(allowed decision.Allowed) (repeated bool, err error) {
		err = c.store.Change(ctx, o.restricts, func(ctx context.Context, tx Tx) error {
			before, results, err := tx.Operation(op)
			if err == nil && bytes.Equal(before, op.Digest) {
				// It came before, so it is about the client of that time and not about a new one.
				o.client, err = clientOf(tx, results)
			}
			if err != nil {
				return err
			}
			rule, err := allowed(ctx)
			if err == nil && before == nil {
				err = o.check(tx)
			}
			if err != nil {
				return err
			}
			done, err := tx.Do(op, receipt.Change{Action: string(o.action), Actor: who.Person(), Rule: rule, IDs: map[string]string{clientID: o.client}})
			if errors.Is(err, operation.ErrReused) {
				return fmt.Errorf("%w: %w", people.ErrOtherOrder, err)
			} else if err != nil {
				return err
			}
			if repeated = done.Repeated; !repeated && o.write != nil {
				if err := o.write(tx); err != nil {
					return err
				}
			}
			ids, err := tx.Receipt(done.Number)
			client = ids[clientID]
			return err
		})
		return repeated, err
	})
	if err != nil {
		return "", err
	}
	return client, nil
}

// clientOf gives the client that an order was about, from its receipt.
func clientOf(tx Tx, results []string) (string, error) {
	number, err := change.NumberOf(results)
	if err != nil {
		return "", err
	}
	ids, err := tx.Receipt(number)
	return ids[clientID], err
}

// Add registers a tool. Each time it gets a new id, also when it was here before: whoever let
// that one in has said nothing about this one.
func (c *Clients) Add(ctx context.Context, who people.Subject, operation, name string, redirects []string) (Client, error) {
	if !isName(name) {
		return Client{}, decision.FieldError{Field: "name"}
	}
	sorted := slices.Sorted(slices.Values(redirects))
	if len(sorted) == 0 || len(sorted) > mostRedirects || len(slices.Compact(slices.Clone(sorted))) != len(sorted) ||
		slices.ContainsFunc(sorted, func(one string) bool { return !isRedirect(one) }) {
		return Client{}, decision.FieldError{Field: "redirect_uris"}
	}
	one := Client{ID: id.New("mcp_client"), Name: name, Redirects: sorted}
	client, err := c.change(ctx, who, operation, order{
		action: access.MCPClientAdd, asked: append([]string{name}, sorted...), client: one.ID,
		check: func(tx Tx) error {
			other, err := tx.ClientNamed(name)
			if err == nil && other != "" {
				err = ErrExists
			}
			return err
		},
		write: func(tx Tx) error { return tx.DescribeClient(one) },
	})
	if err != nil {
		return Client{}, err
	}
	one.ID = client // An order that comes again hears of the first one.
	return one, nil
}

// Remove ends a tool, and in the same transaction what every person let it do: the codes, the
// tokens, and the answers that are under way.
func (c *Clients) Remove(ctx context.Context, who people.Subject, operation, client string) error {
	if !decision.IsID(client, "mcp_client") {
		return decision.FieldError{Field: "client_id"}
	}
	_, err := c.change(ctx, who, operation, order{
		action: access.MCPClientRemove, asked: []string{client}, client: client, restricts: true,
		check: func(tx Tx) error {
			_, ok, err := tx.Client(client)
			if err == nil && !ok {
				err = decision.ErrDenied
			}
			return err
		},
	})
	return err
}

// List gives the tools by their id. mark is the next of the page before, and the next one is
// empty at the end.
func (c *Clients) List(ctx context.Context, who people.Subject, size int, mark string) (out []Client, next string, err error) {
	err = c.desk.Read(ctx, who, func(r decision.Request[View]) (err error) {
		out, next, err = decision.Page(c.pages, r.Guard, access.MCPClientRead, access.Question{Method: "McpClientService/ListMcpClients"}, size, mark,
			func(after string, limit int) ([]access.Sealed[Client], error) {
				return r.View.Clients(r.Filter(access.MCPClientRead).Terms(), after, limit)
			}, func(one Client) string { return one.ID })
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return out, next, nil
}

// May implements grants.Clients: it asks in the transaction that the context carries.
func (c *Clients) May(ctx context.Context, client, redirect string) error {
	return c.store.Joined(ctx, func(v View) error { return goesBack(v, client, redirect, new(string)) })
}

// Asking gives the name of a tool that asks somebody to let it in, if it is registered with
// this address. Everybody who is asked has to know who asks, so no right is needed for it.
func (c *Clients) Asking(ctx context.Context, client, redirect string) (name string, err error) {
	err = c.store.Read(ctx, func(v View) error { return goesBack(v, client, redirect, &name) })
	return name, err
}

func goesBack(v View, client, redirect string, name *string) error {
	one, ok, err := v.Client(client)
	if err == nil && (!ok || !slices.ContainsFunc(one.Redirects, func(r string) bool { return matches(r, redirect) })) {
		return ErrUnknown
	}
	*name = one.Name
	return err
}

// Name gives the name of a tool to a person who has let it in. It is empty for one that is not
// there, or that has none since a restore.
func (c *Clients) Name(ctx context.Context, client string) (name string, err error) {
	err = c.store.Read(ctx, func(v View) error {
		one, _, err := v.Client(client)
		name = one.Name
		return err
	})
	return name, err
}
