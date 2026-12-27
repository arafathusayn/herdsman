package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// Usage reporting in the account database (docs/adr/0038): the one person who is
// signed in, the services whose owner switched personal tracking on, and the
// events that wait to be sent. Nothing here is a token or a secret.

// UsageOutboxRows is the most events the outbox keeps. Rows are counted and
// times are not compared, so a wrong clock deletes nothing.
const UsageOutboxRows = 10_000

// ErrNoUsagePerson is a change that needs somebody to be signed in.
var ErrNoUsagePerson = errors.New("store: nobody is signed in for usage reporting")

// UsagePerson is who is signed in. Issuer and Subject say who it is; Email is
// for display.
type UsagePerson struct {
	Issuer, Subject, Email string
	SignedIn               time.Time
}

// UsageState is where an event is on its way out.
type UsageState string

const (
	UsageQueued  UsageState = "queued"
	UsageSent    UsageState = "sent"
	UsageRefused UsageState = "refused"
)

// UsageEvent is one event of the outbox.
type UsageEvent struct {
	Seq    int64
	ID     string
	Body   []byte
	Digest string // of ID and Body; MarkUsageEvent takes it back
}

// ReadUsagePerson returns who is signed in; false is nobody.
func ReadUsagePerson(c Conn) (UsagePerson, bool, error) {
	var p UsagePerson
	found := false
	err := c.Query("SELECT issuer, subject, email, signed_in FROM usage_person", nil, func(r Row) error {
		p, found = UsagePerson{Issuer: r.Text(0), Subject: r.Text(1), Email: r.Text(2), SignedIn: time.Unix(r.Int64(3), 0).UTC()}, true
		return nil
	})
	return p, found, err
}

// SignInUsage records who is signed in. Unless that is the person who already
// was, the switches and the events that wait are deleted with it: they are
// somebody else's, and would go out under the new name.
func SignInUsage(c Conn, p UsagePerson) error {
	return c.Tx(func(tx Conn) error {
		held, found, err := ReadUsagePerson(tx)
		if err != nil {
			return err
		}
		if !found || held.Issuer != p.Issuer || held.Subject != p.Subject {
			if err := signOutUsage(tx); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`INSERT INTO usage_person(one, issuer, subject, email, signed_in) VALUES (1, ?, ?, ?, ?)
			ON CONFLICT(one) DO UPDATE SET email = excluded.email, signed_in = excluded.signed_in`, p.Issuer, p.Subject, p.Email, p.SignedIn.Unix())
		return err
	})
}

// SignOutUsage deletes the person, the personal switches and every event that
// waits, together.
func SignOutUsage(c Conn) error { return c.Tx(signOutUsage) }

func signOutUsage(tx Conn) error {
	for _, q := range []string{
		"DELETE FROM usage_person",
		"DELETE FROM usage_personal",
		"DELETE FROM usage_outbox WHERE state = 'queued'",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// SetUsagePersonal switches the tracking of the person's own account at a
// service on or off.
func SetUsagePersonal(c Conn, service string, on bool) error {
	return c.Tx(func(tx Conn) error {
		if !on {
			_, err := tx.Exec("DELETE FROM usage_personal WHERE service = ?", service)
			return err
		}
		if _, found, err := ReadUsagePerson(tx); err != nil {
			return err
		} else if !found {
			return ErrNoUsagePerson
		}
		_, err := tx.Exec("INSERT INTO usage_personal(service) VALUES (?) ON CONFLICT DO NOTHING", service)
		return err
	})
}

// UsagePersonal lists the services that are switched on, in order.
func UsagePersonal(c Conn) ([]string, error) {
	var out []string
	err := c.Query("SELECT service FROM usage_personal ORDER BY service", nil, func(r Row) error {
		out = append(out, r.Text(0))
		return nil
	})
	return out, err
}

// PutUsageEvent queues an event. For an id that is there it replaces the body
// and queues the event again, but only when the body differs. An outbox that
// is over its limit then loses its oldest events: those that were answered
// first, and ones that wait only when nothing else is left.
func PutUsageEvent(c Conn, id string, body []byte) error {
	return c.Tx(func(tx Conn) error { return PutUsageEventIn(tx, id, body) })
}

// PutUsageEventIn is PutUsageEvent inside a transaction that is open.
func PutUsageEventIn(tx Conn, id string, body []byte) error {
	if body == nil {
		body = []byte{} // nil would be NULL
	}
	n, err := tx.Exec(`INSERT INTO usage_outbox(event_id, body, state) VALUES (?, ?, 'queued')
		ON CONFLICT(event_id) DO UPDATE SET body = excluded.body, state = 'queued' WHERE body <> excluded.body`, id, body)
	if err != nil || n == 0 {
		return err
	}
	var rows int64
	if err := tx.Query("SELECT count(*) FROM usage_outbox", nil, func(r Row) error { rows = r.Int64(0); return nil }); err != nil {
		return err
	}
	if rows <= UsageOutboxRows {
		return nil
	}
	_, err = tx.Exec("DELETE FROM usage_outbox WHERE seq IN (SELECT seq FROM usage_outbox ORDER BY state = 'queued', seq LIMIT ?)", rows-UsageOutboxRows)
	return err
}

// NextUsageEvents returns the oldest events that wait, at most limit of them.
func NextUsageEvents(c Conn, limit int) ([]UsageEvent, error) {
	if limit <= 0 {
		return nil, nil // A negative LIMIT is none at all in SQL.
	}
	var out []UsageEvent
	err := c.Query("SELECT seq, event_id, body FROM usage_outbox WHERE state = 'queued' ORDER BY seq LIMIT ?", []any{limit}, func(r Row) error {
		e := UsageEvent{Seq: r.Int64(0), ID: r.Text(1), Body: r.Bytes(2)}
		e.Digest = usageDigest(e.ID, e.Body)
		out = append(out, e)
		return nil
	})
	return out, err
}

// MarkUsageEvent records the answer to an event that was sent. It reports false
// and changes nothing when the event is gone, no longer waits, or has another
// body than the one that was sent: the new body still has to go out.
func MarkUsageEvent(c Conn, seq int64, state UsageState, digest string) (bool, error) {
	if state != UsageSent && state != UsageRefused {
		return false, fmt.Errorf("store: a usage event cannot be marked %q", state)
	}
	marked := false
	err := c.Tx(func(tx Conn) error {
		same := false
		if err := tx.Query("SELECT event_id, body FROM usage_outbox WHERE seq = ? AND state = 'queued'", []any{seq}, func(r Row) error {
			same = usageDigest(r.Text(0), r.Bytes(1)) == digest
			return nil
		}); err != nil || !same {
			return err
		}
		n, err := tx.Exec("UPDATE usage_outbox SET state = ? WHERE seq = ?", string(state), seq)
		marked = err == nil && n == 1
		return err
	})
	return marked && err == nil, err
}

// usageDigest covers the id too: a number can be used again after its event is
// gone, and a late answer must not meet the other event.
func usageDigest(id string, body []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s", len(id), id)
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
