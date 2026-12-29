package sqlite

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// View reads in one transaction.
type View struct {
	c sqlitefile.Conn
	s *Store
}

// Tx reads and writes in one transaction. It has no way to change links or to purge: that
// goes through change.Actions, with a receipt.
type Tx struct {
	View
	at   int64
	loss *people.Loss // what this transaction took from whom
}

// At is the date of what this transaction writes, in milliseconds since 1970. See
// change.Tx.
func (t Tx) At() int64 { return t.at }

// changeTx implements change.Tx.
type changeTx struct{ Tx }

// one runs a query that has at most one row.
func (v View) one(query string, args []any, fn func(sqlitefile.Row)) (found bool, err error) {
	err = v.c.Query(query, args, func(r sqlitefile.Row) error {
		found = true
		fn(r)
		return nil
	})
	return found, err
}

// Links returns the links that q picks, in the order in which they began.
func (v View) Links(q graph.Query) ([]graph.Link, error) {
	if q.From == "" && q.To == "" {
		return nil, errors.New("links need one end at least")
	}
	where, args := "kind = ?", []any{q.Kind}
	if q.From != "" {
		where, args = where+" AND src = ?", append(args, q.From)
	}
	if q.To != "" {
		where, args = where+" AND dst = ?", append(args, q.To)
	}
	if q.At.IsZero() {
		where += " AND to_at IS NULL"
	} else {
		at := q.At.UnixMilli()
		where, args = where+" AND from_at <= ? AND (to_at IS NULL OR to_at > ?)", append(args, at, at)
	}
	var links []graph.Link
	err := v.c.Query("SELECT id, kind, src, dst, generation, from_at, to_at FROM link WHERE "+where+" ORDER BY from_at, id", args, func(r sqlitefile.Row) error {
		l := graph.Link{
			ID: r.Text(0), Pair: graph.Pair{Kind: r.Text(1), From: r.Text(2), To: r.Text(3)},
			Generation: r.Int64(4), Since: time.UnixMilli(r.Int64(5)).UTC(),
		}
		if !r.Null(6) {
			l.Until = time.UnixMilli(r.Int64(6)).UTC()
		}
		links = append(links, l)
		return nil
	})
	return links, err
}

// IsBlocked reports a person who was removed.
func (v View) IsBlocked(issuer, subject string) (bool, error) {
	return v.one("SELECT 1 FROM blocked WHERE issuer = ? AND subject = ?", []any{issuer, subject}, func(sqlitefile.Row) {})
}

// IsMarked reports a thing of a task tool that was purged.
func (v View) IsMarked(m receipt.Mark) (bool, error) {
	return v.one("SELECT 1 FROM mark WHERE tool = ? AND id = ?", []any{m.Tool, m.ID}, func(sqlitefile.Row) {})
}

// Audit returns at most limit entries, the newest first.
func (v View) Audit(limit int) ([]audit.Entry, error) {
	var entries []audit.Entry
	err := v.c.Query("SELECT actor, action, object, rule, at FROM audit ORDER BY number DESC LIMIT ?", []any{limit}, func(r sqlitefile.Row) error {
		entries = append(entries, audit.Entry{Actor: r.Text(0), Action: r.Text(1), Object: r.Text(2), Rule: r.Text(3), At: r.Int64(4)})
		return nil
	})
	return entries, err
}

// receipts returns the receipts that where picks, in order.
func (v View) receipts(where string, args ...any) ([]receipt.Receipt, error) {
	var rs []receipt.Receipt
	err := v.c.Query("SELECT body FROM receipt "+where, args, func(r sqlitefile.Row) error {
		var one receipt.Receipt
		if err := json.Unmarshal(r.Bytes(0), &one); err != nil {
			return err
		}
		rs = append(rs, one)
		return nil
	})
	return rs, err
}

// last is the end of the stored receipts.
func (v View) last() (receipt.Head, error) {
	rs, err := v.receipts("ORDER BY number DESC LIMIT 1")
	if err != nil || len(rs) == 0 {
		return receipt.Head{}, err
	}
	return rs[0].Head(), nil
}

// AddNode stores a thing. Its domain writes what else is known about it in the same
// transaction.
func (t Tx) AddNode(n graph.Node) error {
	if err := graph.CheckNode(t.s.kinds, n); err != nil {
		return err
	}
	_, err := t.c.Exec("INSERT INTO node(id, kind, added_at) VALUES (?, ?, ?)", n.ID, n.Kind, t.at)
	return err
}

// AddLink implements change.Things. A pair that was linked before gets a new generation.
func (t changeTx) AddLink(linkID string, p graph.Pair) error {
	if err := id.Check(linkID); err != nil {
		return err
	}
	var kinds [2]string
	for i, node := range []string{p.From, p.To} {
		if _, err := t.one("SELECT kind FROM node WHERE id = ?", []any{node}, func(r sqlitefile.Row) { kinds[i] = r.Text(0) }); err != nil {
			return err
		}
	}
	ends, err := graph.CheckEnds(t.s.kinds, p.Kind, kinds[0], kinds[1])
	if err != nil {
		return err
	}
	generation, err := t.free("src = ? AND dst = ?", p.Kind, p.From, p.To)
	if err != nil {
		return err
	}
	for _, end := range []struct {
		one         bool
		where, node string
	}{{ends.OneFrom, "src = ?", p.From}, {ends.OneTo, "dst = ?", p.To}} {
		if !end.one {
			continue
		}
		if _, err = t.free(end.where, p.Kind, end.node); err != nil {
			return err
		}
	}
	_, err = t.c.Exec("INSERT INTO link(id, kind, src, dst, from_at, generation) VALUES (?, ?, ?, ?, ?, ?)",
		linkID, p.Kind, p.From, p.To, t.at, generation+1)
	return err
}

// free reports graph.ErrExists while one of the links that where picks holds. Else it
// returns their highest generation.
func (t changeTx) free(where, kind string, nodes ...any) (generation int64, err error) {
	var live int64
	_, err = t.one("SELECT COALESCE(MAX(generation), 0), COUNT(*) - COUNT(to_at) FROM link WHERE kind = ? AND "+where,
		append([]any{kind}, nodes...), func(r sqlitefile.Row) { generation, live = r.Int64(0), r.Int64(1) })
	if err == nil && live > 0 {
		err = fmt.Errorf("a live %s: %w", kind, graph.ErrExists)
	}
	return generation, err
}

// lose notes who can read less without the live links that where picks. Every end of a link
// comes by here, so no change can forget to say whom it is about. It has to be called before
// the end, while those in a project are still known.
func (t changeTx) lose(where string, args ...any) error {
	var ending []ontology.Link
	err := t.c.Query("SELECT kind, src, dst FROM link WHERE to_at IS NULL AND "+where, args, func(r sqlitefile.Row) error {
		ending = append(ending, ontology.Link{Kind: ontology.Kind(r.Text(0)), From: r.Text(1), To: r.Text(2)})
		return nil
	})
	projects := map[string]bool{}
	for _, l := range ending {
		switch access.LostWith(l.Kind) {
		case access.ThatPerson:
			t.loss.People = append(t.loss.People, l.From)
		case access.TheProject:
			projects[l.To] = true
		default:
			t.loss.Everyone = true
		}
	}
	for project := range projects {
		err = errors.Join(err, t.loseIn(project))
	}
	return err
}

// loseIn notes everybody who is in a project.
func (t changeTx) loseIn(project string) error {
	return t.c.Query("SELECT DISTINCT src FROM link WHERE to_at IS NULL AND dst = ? AND kind IN (?, ?)",
		[]any{project, string(ontology.ProjectAdmin), string(ontology.ProjectMember)}, func(r sqlitefile.Row) error {
			t.loss.People = append(t.loss.People, r.Text(0))
			return nil
		})
}

// EndLink implements change.Things.
func (t changeTx) EndLink(p graph.Pair) error {
	if err := t.lose("kind = ? AND src = ? AND dst = ?", p.Kind, p.From, p.To); err != nil {
		return err
	}
	n, err := t.c.Exec("UPDATE link SET to_at = ? WHERE kind = ? AND src = ? AND dst = ? AND to_at IS NULL", t.at, p.Kind, p.From, p.To)
	if err == nil && n == 0 {
		err = fmt.Errorf("a live %s: %w", p.Kind, graph.ErrUnknown)
	}
	return err
}

// EndLinks implements change.Things.
func (t changeTx) EndLinks(node string) error {
	if err := t.lose("(src = ? OR dst = ?)", node, node); err != nil {
		return err
	}
	_, err := t.c.Exec("UPDATE link SET to_at = ? WHERE (src = ? OR dst = ?) AND to_at IS NULL", t.at, node, node)
	return err
}

// Block implements change.Things.
func (t changeTx) Block(issuer, subject string) error {
	if err := id.Check(issuer, subject); err != nil {
		return err
	}
	_, err := t.c.Exec("INSERT OR IGNORE INTO blocked(issuer, subject, at) VALUES (?, ?, ?)", issuer, subject, t.at)
	return err
}

// Purge implements change.Things. Nobody loses a right by it, but an answer under way can
// still have what is to be gone.
func (t changeTx) Purge(person string) ([]receipt.Mark, error) {
	t.loss.Everyone = true
	var marks []receipt.Mark
	for _, table := range t.s.tables {
		found, err := table.purge(t.c, person)
		if err != nil {
			return nil, err
		}
		marks = append(marks, found...)
	}
	return marks, nil
}

// Mark implements change.Things.
func (t changeTx) Mark(marks []receipt.Mark) error {
	for _, m := range marks {
		if _, err := t.c.Exec("INSERT OR IGNORE INTO mark(tool, id, at) VALUES (?, ?, ?)", m.Tool, m.ID, t.at); err != nil {
			return err
		}
	}
	return nil
}

// Note implements change.Tx.
func (t changeTx) Note(e audit.Entry) error {
	if err := e.Check(); err != nil {
		return err
	}
	_, err := t.c.Exec("INSERT INTO audit(actor, action, object, rule, at) VALUES (?, ?, ?, ?, ?)", e.Actor, e.Action, e.Object, e.Rule, t.at)
	return err
}

// AddReceipt implements change.Tx.
func (t changeTx) AddReceipt(c receipt.Change) (receipt.Receipt, error) {
	c.At = t.at
	if c.Request != nil {
		r := t.s.keyed(operation.Operation(*c.Request))
		c.Request = &r
	}
	last, err := t.last()
	if err != nil {
		return receipt.Receipt{}, err
	}
	r, err := receipt.Seal(t.s.receiptKey, t.s.installation, last, c)
	if err != nil {
		return receipt.Receipt{}, err
	}
	return r, storeReceipt(t.c, r)
}

func storeReceipt(c sqlitefile.Conn, r receipt.Receipt) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = c.Exec("INSERT INTO receipt(number, body) VALUES (?, ?)", r.Number, body)
	return err
}

// Operation implements operation.Log.
func (t Tx) Operation(o operation.Operation) (digest []byte, results []string, err error) {
	var list string
	found, err := t.one("SELECT digest, results FROM operation WHERE person = ? AND computer = ? AND id = ?",
		[]any{o.Person, o.Computer, o.ID}, func(r sqlitefile.Row) { digest, list = r.Bytes(0), r.Text(1) })
	if err != nil || !found {
		return nil, nil, err
	}
	if hmac.Equal(digest, t.s.keyed(o).Digest) {
		digest = o.Digest
	}
	return digest, results, json.Unmarshal([]byte(list), &results)
}

// KeepOperation implements operation.Log.
func (t Tx) KeepOperation(o operation.Operation, results []string) error {
	return t.keepRequest(t.s.keyed(o), results)
}

// keyed is o as it is stored, in the table and in a receipt. The digest that it came with
// would tell whoever has a copy of the two whether they guessed a text right. This one tells
// it only to whoever has the key too, and nobody sees that two requests were alike.
func (s *Store) keyed(o operation.Operation) receipt.Request {
	h := hmac.New(sha256.New, s.requestKey)
	for _, part := range [][]byte{[]byte(o.Person), []byte(o.Computer), []byte(o.ID), o.Digest} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		h.Write(part)
	}
	r := receipt.Request(o)
	r.Digest = h.Sum(nil)
	return r
}

// keepRequest stores a request with the digest that its receipt has.
func (t Tx) keepRequest(o receipt.Request, results []string) error {
	list, err := json.Marshal(results)
	if err != nil {
		return err
	}
	_, err = t.c.Exec("INSERT INTO operation(person, computer, id, digest, results) VALUES (?, ?, ?, ?, ?)", o.Person, o.Computer, o.ID, o.Digest, string(list))
	return err
}

// refused gives errors of SQLite a name that callers can ask for.
func refused(err error) error {
	switch {
	case err == nil:
		return nil
	case sqlitefile.IsFull(err):
		return fmt.Errorf("%w: %w", ErrFull, err)
	case strings.Contains(err.Error(), purged):
		return fmt.Errorf("%w: %w", ErrPurged, err)
	}
	return err
}
