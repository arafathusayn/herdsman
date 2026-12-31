package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// ErrOutside reports a change that has to be a part of another transaction and is not.
var ErrOutside = errors.New("this change needs the transaction that it belongs to")

// People is the store of the sign-ins. The context of its transactions carries them, so
// that Joined can take part.
func (s *Store) People() people.Store { return peopleStore{s} }

type peopleStore struct{ s *Store }

func (p peopleStore) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	return unavailable(p.s.Read(ctx, func(v View) error { return fn(ctx, v) }))
}

func (p peopleStore) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return p.write(ctx, false, fn)
}

func (p peopleStore) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return p.write(ctx, true, fn)
}

func (p peopleStore) write(ctx context.Context, restricts bool, fn func(context.Context, people.Tx) error) error {
	return unavailable(p.s.write(ctx, restricts, func(tx changeTx) error {
		on := &running{tx: peopleTx{tx}, restricts: restricts}
		defer func() { on.over = true }()
		if err := fn(context.WithValue(ctx, p.s, on), on.tx); err != nil {
			return err
		}
		// Whoever passes over an error of Joined would keep half of a change.
		return on.failed
	}))
}

// unavailable names what can work later for the rules of the sign-in.
func unavailable(err error) error {
	if errors.Is(err, ErrFull) || errors.Is(err, ErrBusy) || errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("%w: %w", people.ErrUnavailable, err)
	}
	return err
}

// peopleTx has the writes of the sign-ins. Only People and Joined give it out: in an
// ordinary Write somebody could be let in or ended with it, without a receipt.
type peopleTx struct{ changeTx }

// running is the transaction in a context.
type running struct {
	tx              peopleTx
	restricts, over bool
	reads           bool // it only lets a decision read, and changes nothing by Joined
	failed          error
}

// Joined makes changes inside the transaction that the context carries, and reports
// ErrOutside without one. The Tx that it gives has the queries of every domain.
func (s *Store) Joined() change.Joined { return s.actions.JoinedIn(joined{s}) }

type joined struct{ s *Store }

func (j joined) Change(ctx context.Context, restricts bool, fn func(change.Tx) error) error {
	on, ok := ctx.Value(j.s).(*running)
	if !ok || on.over || on.reads {
		return ErrOutside
	}
	err := errors.New("a change that takes something away is part of one that adds")
	if on.restricts || !restricts {
		err = fn(on.tx)
	}
	on.failed = errors.Join(on.failed, err)
	return err
}

// when is a time as it is stored. The zero time is NULL.
func when(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func timeOf(r sqlitefile.Row, column int) time.Time {
	if r.Null(column) {
		return time.Time{}
	}
	return time.UnixMilli(r.Int64(column)).UTC()
}

const (
	qInstallation = `SELECT i.epoch, i.epoch_at, f.person FROM installation i LEFT JOIN first_admin f ON f.one = i.one WHERE i.one = 1`

	qPerson = `SELECT p.id, p.issuer, p.subject, p.email, p.added_at, p.email_from, p.ended_at, p.undated, p.generation, b.at
		FROM person p LEFT JOIN blocked b ON b.issuer = p.issuer AND b.subject = p.subject `
	qPersonByID       = qPerson + `WHERE p.id = ?`
	qPersonByIdentity = qPerson + `WHERE p.issuer = ? AND p.subject = ?`

	qFamily     = `SELECT id, person, computer, client, nonce, issued_at, mark_at, saved_at, epoch, resource FROM family `
	qFamilyByID = qFamily + `WHERE id = ?`
	qCredential = `SELECT family, kind, expires_at, used FROM credential WHERE digest = ?`

	// An account that was made anew has the same email and another subject. The one that was
	// seen last is the one that still lives.
	// SQLite takes the id from the row that has the MAX. There is always one row.
	qActiveAdmin = `SELECT p.id, MAX(p.email_from) FROM person p JOIN link l ON l.src = p.id AND l.kind = ? AND l.to_at IS NULL
		WHERE lower(p.email) = lower(?) AND p.email <> '' AND NOT EXISTS (SELECT 1 FROM blocked b WHERE b.issuer = p.issuer AND b.subject = p.subject)`

	qAnyAdmin = `SELECT 1 FROM link l JOIN person p ON p.id = l.src WHERE l.kind = ? AND l.to_at IS NULL AND p.email <> ''
		AND NOT EXISTS (SELECT 1 FROM blocked b WHERE b.issuer = p.issuer AND b.subject = p.subject) LIMIT 1`

	qAddNode    = `INSERT OR IGNORE INTO node(id, kind, added_at) VALUES (?, ?, ?)`
	qSavePerson = `INSERT INTO person(id, issuer, subject, email, added_at, email_from, ended_at, undated, generation) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET email = excluded.email, email_from = excluded.email_from,
			ended_at = excluded.ended_at, undated = excluded.undated, generation = excluded.generation`
	qHasLink     = `SELECT 1 FROM link WHERE kind = ? AND src = ? AND dst = ? AND to_at IS NULL`
	qOtherActive = `SELECT 1 FROM link l JOIN person p ON p.id = l.src WHERE l.kind = ? AND l.dst = ? AND l.to_at IS NULL AND l.src <> ?
		AND NOT EXISTS (SELECT 1 FROM blocked b WHERE b.issuer = p.issuer AND b.subject = p.subject) LIMIT 1`

	qUnblock       = `DELETE FROM blocked WHERE issuer = ? AND subject = ?`
	qSetFirstAdmin = `INSERT INTO first_admin(one, person) VALUES (1, ?)`

	qSaveFamily = `INSERT INTO family(id, person, computer, client, nonce, issued_at, mark_at, saved_at, epoch, resource) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET issued_at = excluded.issued_at, mark_at = excluded.mark_at, saved_at = excluded.saved_at`
	qSaveCredential = `INSERT INTO credential(digest, family, person, kind, expires_at, used) SELECT ?, id, person, ?, ?, ? FROM family WHERE id = ?
		ON CONFLICT(digest) DO UPDATE SET expires_at = excluded.expires_at, used = excluded.used`
	qEndFamily   = `DELETE FROM family WHERE id = ?`
	qEndFamilies = `DELETE FROM family WHERE person = ?`
	qToolsOf     = `SELECT id FROM family WHERE client = ? AND resource <> ''`

	qWaitingCodes = `SELECT COUNT(*) FROM credential c JOIN family f ON f.id = c.family WHERE c.person = ? AND c.kind = 'mcp_code' AND c.used = 0
		AND c.expires_at > ? AND f.epoch = (SELECT epoch FROM installation WHERE one = 1)`

	qSpend             = `INSERT OR IGNORE INTO challenge(digest, until_at) VALUES (?, ?)`
	qForgetFamilies    = `DELETE FROM family WHERE mark_at <= ?`
	qForgetCredentials = `DELETE FROM credential WHERE expires_at <= ?`
	qForgetChallenges  = `DELETE FROM challenge WHERE until_at <= ?`
)

// ErrNoAdmin says that nobody with this email is a Platform Admin who was not removed.
var ErrNoAdmin = errors.New("nobody with this email is an admin of the whole Cloud there; name one who was an admin at that time")

// ActiveAdmin finds the Platform Admin with this email.
func (s *Store) ActiveAdmin(ctx context.Context, email string) (id string, err error) {
	err = s.Read(ctx, func(v View) error {
		_, err := v.one(qActiveAdmin, []any{string(ontology.PlatformAdmin), email}, func(r sqlitefile.Row) { id = r.Text(0) })
		if err == nil && id == "" {
			err = ErrNoAdmin
		}
		return err
	})
	return id, err
}

// Installation implements people.View.
func (v View) Installation() (i people.Installation, err error) {
	_, err = v.one(qInstallation, nil, func(r sqlitefile.Row) {
		i = people.Installation{Epoch: r.Text(0), Since: timeOf(r, 1)}
		if !r.Null(2) {
			i.FirstAdmin = r.Text(2)
		}
	})
	return i, err
}

// Person implements people.View.
func (v View) Person(id string) (people.Person, bool, error) { return v.person(qPersonByID, id) }

// PersonBy implements people.View.
func (v View) PersonBy(who people.Identity) (people.Person, bool, error) {
	return v.person(qPersonByIdentity, who.Issuer, who.Subject)
}

func (v View) person(query string, args ...any) (p people.Person, ok bool, err error) {
	ok, err = v.one(query, args, func(r sqlitefile.Row) { p = personOf(r) })
	return p, ok, err
}

// personOf reads a row of qPerson.
func personOf(r sqlitefile.Row) people.Person {
	p := people.Person{
		ID: r.Text(0), Identity: people.Identity{Issuer: r.Text(1), Subject: r.Text(2)}, Email: r.Text(3), Added: timeOf(r, 4),
		EmailFrom: timeOf(r, 5), Ended: timeOf(r, 6), Undated: r.Int64(7) == 1, Generation: r.Int64(8), State: people.Active,
	}
	if !r.Null(9) {
		p.State = people.Removed
	}
	return p
}

// Family implements people.View.
func (v View) Family(id string) (f people.Family, ok bool, err error) {
	ok, err = v.one(qFamilyByID, []any{id}, func(r sqlitefile.Row) { f = familyOf(r) })
	return f, ok, err
}

func familyOf(r sqlitefile.Row) people.Family {
	return people.Family{
		ID: r.Text(0), Person: r.Text(1), Computer: r.Text(2), Client: r.Text(3), Nonce: r.Text(4),
		Issued: timeOf(r, 5), Mark: timeOf(r, 6), Saved: timeOf(r, 7), Epoch: r.Text(8), Resource: r.Text(9),
	}
}

// WaitingCodes implements people.View.
func (v View) WaitingCodes(person string, now time.Time) (n int, err error) {
	_, err = v.one(qWaitingCodes, []any{person, now.UnixMilli()}, func(r sqlitefile.Row) { n = int(r.Int64(0)) })
	return n, err
}

// Credential implements people.View.
func (v View) Credential(d people.Digest) (c people.Credential, ok bool, err error) {
	ok, err = v.one(qCredential, []any{d[:]}, func(r sqlitefile.Row) {
		c = people.Credential{Digest: d, Family: r.Text(0), Kind: people.Kind(r.Text(1)), Expires: timeOf(r, 2), Used: r.Int64(3) == 1}
	})
	return c, ok, err
}

// HasLink reports a live link.
func (v View) HasLink(p graph.Pair) (bool, error) {
	return v.one(qHasLink, []any{p.Kind, p.From, p.To}, func(sqlitefile.Row) {})
}

// OtherActive reports whether another person, who was not removed, has the same link.
func (v View) OtherActive(p graph.Pair) (bool, error) {
	return v.one(qOtherActive, []any{p.Kind, p.To, p.From}, func(sqlitefile.Row) {})
}

// run executes a statement that gives no rows.
func (t Tx) run(query string, args ...any) error {
	_, err := t.c.Exec(query, args...)
	return err
}

// AddMissingNode is AddNode for a thing that can be there already.
func (t peopleTx) AddMissingNode(n graph.Node) error {
	if err := graph.CheckNode(t.s.kinds, n); err != nil {
		return err
	}
	return t.run(qAddNode, n.ID, n.Kind, t.at)
}

// NewPersonID implements people.Tx.
func (t peopleTx) NewPersonID(who people.Identity) string { return people.PersonID(t.s.personKey, who) }

// SetFirstAdmin implements people.Tx. A second one is an error.
func (t peopleTx) SetFirstAdmin(person string) error { return t.run(qSetFirstAdmin, person) }

// SavePerson implements people.Tx. A person is a node too, which their rights link to. The
// identity of an id never changes.
func (t peopleTx) SavePerson(p people.Person) error {
	before, known, err := t.Person(p.ID)
	if err != nil {
		return err
	}
	blocked, err := t.IsBlocked(p.Issuer, p.Subject)
	if err != nil {
		return err
	}
	switch {
	case known && before.Identity != p.Identity:
		return errors.New("a person cannot get another identity")
	case !known && blocked && p.State == people.Active:
		// Only somebody whom the store knows can be taken back.
		return fmt.Errorf("the identity of a new person is blocked: %w", graph.ErrNotAllowed)
	}
	if !known {
		if err := t.AddMissingNode(graph.Node{ID: p.ID, Kind: "person"}); err != nil {
			return err
		}
	}
	if err := t.run(qSavePerson, p.ID, p.Issuer, p.Subject, p.Email, p.Added.UnixMilli(), when(p.EmailFrom), when(p.Ended), p.Undated, p.Generation); err != nil {
		return err
	}
	switch {
	case p.State == people.Removed && !blocked:
		return t.Block(p.Issuer, p.Subject)
	case p.State == people.Active && blocked:
		return t.run(qUnblock, p.Issuer, p.Subject)
	}
	return nil
}

// SaveFamily implements people.Tx. Whose it is and on which computer never changes.
func (t peopleTx) SaveFamily(f people.Family) error {
	return t.run(qSaveFamily, f.ID, f.Person, f.Computer, f.Client, f.Nonce, f.Issued.UnixMilli(), f.Mark.UnixMilli(), f.Saved.UnixMilli(), f.Epoch, f.Resource)
}

// SaveCredential implements people.Tx.
func (t peopleTx) SaveCredential(c people.Credential) error {
	n, err := t.c.Exec(qSaveCredential, c.Digest[:], string(c.Kind), c.Expires.UnixMilli(), c.Used, c.Family)
	if err == nil && n != 1 {
		err = fmt.Errorf("the sign-in of a token: %w", graph.ErrUnknown)
	}
	return err
}

// EndFamily implements people.Tx. The tokens go with their family.
func (t peopleTx) EndFamily(id string) error { return t.run(qEndFamily, id) }

// EndFamilies implements people.Tx.
func (t peopleTx) EndFamilies(person string) error { return t.run(qEndFamilies, person) }

// EndTools implements people.Tx.
func (t peopleTx) EndTools(client string) error {
	var gone []string
	if err := t.c.Query(qToolsOf, []any{client}, func(r sqlitefile.Row) error { gone = append(gone, r.Text(0)); return nil }); err != nil {
		return err
	}
	t.loss.Families = append(t.loss.Families, gone...)
	for _, id := range gone {
		if err := t.EndFamily(id); err != nil {
			return err
		}
	}
	return nil
}

// Spend implements people.Tx.
func (t peopleTx) Spend(challenge people.Digest, until time.Time) (bool, error) {
	n, err := t.c.Exec(qSpend, challenge[:], until.UnixMilli())
	return n == 1, err
}

// Forget implements people.Tx.
func (t peopleTx) Forget(now time.Time) error {
	for _, query := range []string{qForgetFamilies, qForgetCredentials, qForgetChallenges} {
		if err := t.run(query, now.UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}
