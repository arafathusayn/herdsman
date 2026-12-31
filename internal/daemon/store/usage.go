package store

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"
)

// Usage reporting in the account database (docs/adr/0038): who is signed in
// for each organisation, what that person said yes to about their own accounts, and
// the events for each of its addresses. Nothing here is a token or a secret.

// UsageOutboxRows is the most events that one queue keeps. Rows are counted and
// times are not compared, so a wrong clock deletes nothing.
const UsageOutboxRows = 10_000

// UsagePerson is who is signed in. Issuer and Subject say who it is; Email is
// for display.
type UsagePerson struct {
	Issuer, Subject, Email string
	// Client names the provider's client that the sign-in is of.
	Client string
	// SignIn is the ID of this sign-in. The next one has another.
	SignIn   string
	Ended    bool // of no use until the next sign-in
	SignedIn time.Time
}

// UsageQueue names the events of an organisation for one of its addresses. Each
// address has a queue of its own, so that one that does not answer holds up no
// other.
type UsageQueue struct{ Org, Endpoint string }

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
	Digest string // of the queue, ID and Body; MarkUsageEvent takes it back
}

// UsageOrgs lists the organisations that somebody is signed in for, in order.
func UsageOrgs(c Conn) ([]string, error) {
	return usageOrgs(c, false)
}

// UsageCleanups lists the organisations that somebody signed out of, and whose item
// can still be in the keychain. UsageCleaned takes one off.
func UsageCleanups(c Conn) ([]string, error) {
	return usageOrgs(c, true)
}

// UsageCleaned notes that the keychain has nothing more of an organisation that
// nobody is signed in for.
func UsageCleaned(c Conn, org string) error {
	_, err := c.Exec("DELETE FROM usage_person WHERE org = ? AND signed_out = 1", org)
	return err
}

func usageOrgs(c Conn, signedOut bool) ([]string, error) {
	var out []string
	err := c.Query("SELECT org FROM usage_person WHERE signed_out = ? ORDER BY org", []any{signedOut}, func(r Row) error {
		out = append(out, r.Text(0))
		return nil
	})
	return out, err
}

// ReadUsagePerson returns who is signed in for an organisation; false is nobody.
func ReadUsagePerson(c Conn, org string) (UsagePerson, bool, error) {
	var p UsagePerson
	found := false
	err := c.Query("SELECT issuer, subject, email, client, ended, signed_in, sign_in FROM usage_person WHERE org = ? AND signed_out = 0", []any{org}, func(r Row) error {
		p, found = UsagePerson{Issuer: r.Text(0), Subject: r.Text(1), Email: r.Text(2), Client: r.Text(3), Ended: r.Int64(4) != 0, SignedIn: time.Unix(r.Int64(5), 0).UTC(), SignIn: r.Text(6)}, true
		return nil
	})
	return p, found, err
}

// SignInUsage records who is signed in for an organisation. Unless that is the
// person who already was, everything of the one before is deleted with it: it is
// somebody else's, and would go out under the new name. What waits about a personal
// account goes in any case, because the yes to it was given in another sign-in.
func SignInUsage(c Conn, org string, p UsagePerson) error {
	return c.Tx(func(tx Conn) error { _, err := SignInUsageIn(tx, org, p); return err })
}

// UsageWaiting counts the events that wait for an organisation, in all of its queues.
type UsageWaiting struct {
	Personal int64 // about the person's own account
	Other    int64
}

// CountUsageWaiting counts what waits for an organisation.
func CountUsageWaiting(c Conn, org string) (n UsageWaiting, err error) {
	err = c.Query("SELECT personal, count(*) FROM usage_outbox WHERE org = ? AND state = 'queued' GROUP BY personal", []any{org}, func(r Row) error {
		if r.Int64(0) != 0 {
			n.Personal = r.Int64(1)
		} else {
			n.Other = r.Int64(1)
		}
		return nil
	})
	return n, err
}

// SignInUsageIn is SignInUsage inside a transaction that is open. It returns how many
// events that waited it deleted; without a commit they are still there.
func SignInUsageIn(tx Conn, org string, p UsagePerson) (deleted UsageWaiting, err error) {
	held, found, err := ReadUsagePerson(tx, org)
	if err != nil {
		return UsageWaiting{}, err
	}
	if deleted, err = CountUsageWaiting(tx, org); err != nil {
		return UsageWaiting{}, err
	}
	if !found || held.Issuer != p.Issuer || held.Subject != p.Subject {
		err = signOutUsage(tx, org)
	} else {
		deleted.Other = 0 // Those stay.
		_, err = tx.Exec("DELETE FROM usage_outbox WHERE org = ? AND personal = 1 AND state = 'queued'", org)
	}
	if err != nil {
		return UsageWaiting{}, err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO usage_person(org, issuer, subject, email, client, ended, signed_in, signed_out, sign_in) VALUES (?, ?, ?, ?, ?, 0, ?, 0, ?)", org, p.Issuer, p.Subject, p.Email, p.Client, p.SignedIn.Unix(), p.SignIn)
	return deleted, err
}

// EndUsage notes that a sign-in is of no use any more. The events that wait stay
// for the same person's next sign-in.
func EndUsage(c Conn, org string) error {
	_, err := c.Exec("UPDATE usage_person SET ended = 1 WHERE org = ?", org)
	return err
}

// SignOutUsage deletes the person of an organisation, what they said yes to and
// every event for it, together. UsageCleanups lists it from then on.
func SignOutUsage(c Conn, org string) error {
	return c.Tx(func(tx Conn) error { return signOutUsage(tx, org) })
}

func signOutUsage(tx Conn, org string) error {
	for _, q := range []string{
		"INSERT OR REPLACE INTO usage_person(org, issuer, subject, email, client, ended, signed_in, signed_out) VALUES (?, '', '', '', '', 0, 0, 1)",
		"DELETE FROM usage_personal WHERE org = ?",
		"DELETE FROM usage_personal_address WHERE org = ?",
		"DELETE FROM usage_outbox WHERE org = ?",
	} {
		if _, err := tx.Exec(q, org); err != nil {
			return err
		}
	}
	return nil
}

// UsageConsent is a yes of the person to the reports about their own account at a
// service. internal/usage says what follows from it.
type UsageConsent struct {
	Service   string
	SignIn    string // the UsagePerson.SignIn that it was given in
	Series    string
	Endpoints []string // in order
}

// UsageConsents lists what was said yes to for an organisation, by service.
func UsageConsents(c Conn, org string) ([]UsageConsent, error) {
	var out []UsageConsent
	err := c.Query("SELECT service, sign_in, series FROM usage_personal WHERE org = ? ORDER BY service", []any{org}, func(r Row) error {
		out = append(out, UsageConsent{Service: r.Text(0), SignIn: r.Text(1), Series: r.Text(2)})
		return nil
	})
	for i := range out {
		if err != nil {
			break
		}
		err = c.Query("SELECT endpoint FROM usage_personal_address WHERE org = ? AND service = ? ORDER BY endpoint", []any{org, out[i].Service}, func(r Row) error {
			out[i].Endpoints = append(out[i].Endpoints, r.Text(0))
			return nil
		})
	}
	return out, err
}

// PutUsageConsentIn replaces the yes for a service. It needs a transaction that is
// open.
func PutUsageConsentIn(tx Conn, org string, y UsageConsent) error {
	if err := deleteUsageConsent(tx, org, y.Service); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO usage_personal(org, service, sign_in, series) VALUES (?, ?, ?, ?)", org, y.Service, y.SignIn, y.Series); err != nil {
		return err
	}
	for _, endpoint := range y.Endpoints {
		if _, err := tx.Exec("INSERT INTO usage_personal_address(org, service, endpoint) VALUES (?, ?, ?)", org, y.Service, endpoint); err != nil {
			return err
		}
	}
	return nil
}

// DropUsageConsent takes a yes back, with the events that wait under it.
func DropUsageConsent(c Conn, org, service string) error {
	return c.Tx(func(tx Conn) error {
		if err := deleteUsageConsent(tx, org, service); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM usage_outbox WHERE org = ? AND service = ? AND personal = 1 AND state = 'queued'", org, service)
		return err
	})
}

func deleteUsageConsent(tx Conn, org, service string) error {
	for _, q := range []string{"DELETE FROM usage_personal WHERE org = ? AND service = ?", "DELETE FROM usage_personal_address WHERE org = ? AND service = ?"} {
		if _, err := tx.Exec(q, org, service); err != nil {
			return err
		}
	}
	return nil
}

// NewUsageEvent is an event for PutUsageEventIn.
type NewUsageEvent struct {
	ID       string
	About    string // names its accounts, for KeepUsageEvents
	Service  string // whose use it is about; empty for none
	Personal bool   // it is about the person's own account
	Body     []byte
	// Replaces says whether the event takes the place of the one with its ID that is
	// there, and is asked with the body of that one. Without it every event does.
	Replaces func(held []byte) bool
}

// PutUsageEvent queues an event. For an id that is there it replaces the body
// and queues the event again, but only when the body differs. A queue that
// is over its limit then loses its oldest events: those that were answered
// first, and ones that wait only when nothing else is left.
func PutUsageEvent(c Conn, q UsageQueue, id string, body []byte) error {
	return c.Tx(func(tx Conn) error { return PutUsageEventIn(tx, q, NewUsageEvent{ID: id, Body: body}) })
}

// PutUsageEventIn is PutUsageEvent inside a transaction that is open. An event that does
// not replace the one that is there changes nothing, whatever the state of that one.
func PutUsageEventIn(tx Conn, q UsageQueue, e NewUsageEvent) error {
	body := e.Body
	if body == nil {
		body = []byte{} // nil would be NULL
	}
	if e.Replaces != nil {
		stays := false
		if err := tx.Query("SELECT body FROM usage_outbox WHERE org = ? AND endpoint = ? AND event_id = ?", []any{q.Org, q.Endpoint, e.ID}, func(r Row) error { stays = !e.Replaces(r.Bytes(0)); return nil }); err != nil || stays {
			return err
		}
	}
	n, err := tx.Exec(`INSERT INTO usage_outbox(org, endpoint, event_id, about, service, personal, body, state, queued_at) VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', unixepoch())
		ON CONFLICT(org, endpoint, event_id) DO UPDATE SET about = excluded.about, service = excluded.service, personal = excluded.personal, body = excluded.body, state = 'queued',
			queued_at = CASE state WHEN 'queued' THEN queued_at ELSE excluded.queued_at END WHERE body <> excluded.body`, q.Org, q.Endpoint, e.ID, e.About, e.Service, e.Personal, body)
	if err != nil || n == 0 {
		return err
	}
	var rows int64
	if err := tx.Query("SELECT count(*) FROM usage_outbox WHERE org = ? AND endpoint = ?", []any{q.Org, q.Endpoint}, func(r Row) error { rows = r.Int64(0); return nil }); err != nil {
		return err
	}
	if rows <= UsageOutboxRows {
		return nil
	}
	_, err = tx.Exec("DELETE FROM usage_outbox WHERE seq IN (SELECT seq FROM usage_outbox WHERE org = ? AND endpoint = ? ORDER BY state = 'queued', seq LIMIT ?)", q.Org, q.Endpoint, rows-UsageOutboxRows)
	return err
}

// UsageOutboxOrgs lists the organisations that have events, in order.
func UsageOutboxOrgs(c Conn) (orgs []string, err error) {
	err = c.Query("SELECT DISTINCT org FROM usage_outbox ORDER BY org", nil, func(r Row) error {
		orgs = append(orgs, r.Text(0))
		return nil
	})
	return orgs, err
}

// KeepUsageEvents deletes the queues of an organisation's addresses that are not
// in endpoints, and the events that wait in the others when keep refuses what they
// are about, or reports refuses their service.
func KeepUsageEvents(c Conn, org string, endpoints []string, keep, reports func(string) bool) error {
	return c.Tx(func(tx Conn) error {
		for _, step := range []struct {
			list, remove string
			keep         func(string) bool
		}{
			{"SELECT DISTINCT endpoint FROM usage_outbox WHERE org = ?", "DELETE FROM usage_outbox WHERE org = ? AND endpoint = ?", func(endpoint string) bool { return slices.Contains(endpoints, endpoint) }},
			{"SELECT DISTINCT about FROM usage_outbox WHERE org = ? AND state = 'queued'", "DELETE FROM usage_outbox WHERE org = ? AND about = ? AND state = 'queued'", keep},
			{"SELECT DISTINCT service FROM usage_outbox WHERE org = ? AND service <> '' AND state = 'queued'", "DELETE FROM usage_outbox WHERE org = ? AND service = ? AND state = 'queued'", reports},
		} {
			var gone []string
			if err := tx.Query(step.list, []any{org}, func(r Row) error {
				if value := r.Text(0); !step.keep(value) {
					gone = append(gone, value)
				}
				return nil
			}); err != nil {
				return err
			}
			for _, value := range gone {
				if _, err := tx.Exec(step.remove, org, value); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// NextUsageEvents returns the oldest events that wait in a queue, at most limit of
// them.
func NextUsageEvents(c Conn, q UsageQueue, limit int) ([]UsageEvent, error) {
	if limit <= 0 {
		return nil, nil // A negative LIMIT is none at all in SQL.
	}
	var out []UsageEvent
	err := c.Query("SELECT seq, event_id, body FROM usage_outbox WHERE org = ? AND endpoint = ? AND state = 'queued' ORDER BY seq LIMIT ?", []any{q.Org, q.Endpoint, limit}, func(r Row) error {
		e := UsageEvent{Seq: r.Int64(0), ID: r.Text(1), Body: r.Bytes(2)}
		e.Digest = usageDigest(q, e.ID, e.Body)
		out = append(out, e)
		return nil
	})
	return out, err
}

// CountUsageEvents counts the events that wait in a queue.
func CountUsageEvents(c Conn, q UsageQueue) (n int, err error) {
	err = c.Query("SELECT count(*) FROM usage_outbox WHERE org = ? AND endpoint = ? AND state = 'queued'", []any{q.Org, q.Endpoint}, func(r Row) error { n = int(r.Int64(0)); return nil })
	return n, err
}

// UsageWaitingSince returns when the event that waits longest in a queue came to wait,
// and the zero time when none waits.
func UsageWaitingSince(c Conn, q UsageQueue) (at time.Time, err error) {
	err = c.Query("SELECT queued_at FROM usage_outbox WHERE org = ? AND endpoint = ? AND state = 'queued' ORDER BY queued_at LIMIT 1", []any{q.Org, q.Endpoint}, func(r Row) error {
		at = time.Unix(r.Int64(0), 0).UTC()
		return nil
	})
	return at, err
}

// StoredUsageEvent is an event with the queue that it is in.
type StoredUsageEvent struct {
	Queue UsageQueue
	Seq   int64
	Body  []byte
}

// WaitingUsageEvents lists what waits for an organisation, in all of its queues and
// in the order of Seq. It begins after a Seq, and gives at most limit events.
func WaitingUsageEvents(c Conn, org string, after int64, limit int) ([]StoredUsageEvent, error) {
	return storedUsageEvents(c, "SELECT seq, endpoint, body FROM usage_outbox WHERE org = ? AND state = 'queued' AND seq > ? ORDER BY seq LIMIT ?", org, after, limit)
}

// LatestUsageEvents lists the newest events of an organisation first, whether they
// wait or not, at most limit of them.
func LatestUsageEvents(c Conn, org string, limit int) ([]StoredUsageEvent, error) {
	return storedUsageEvents(c, "SELECT seq, endpoint, body FROM usage_outbox WHERE org = ? AND seq > ? ORDER BY seq DESC LIMIT ?", org, 0, limit)
}

// ReadUsageOfServices calls back with each event of an organisation that is about the use
// of a service and not about a personal account, whether it waits or not, and with the
// names of its accounts. One that several queues have comes once. The body is only good
// until each returns.
func ReadUsageOfServices(c Conn, org string, each func(about string, body []byte) error) error {
	return c.Query("SELECT DISTINCT about, body FROM usage_outbox WHERE org = ? AND personal = 0 AND service <> ''", []any{org}, func(r Row) error { return each(r.Text(0), r.Bytes(1)) })
}

func storedUsageEvents(c Conn, query, org string, after int64, limit int) ([]StoredUsageEvent, error) {
	var out []StoredUsageEvent
	err := c.Query(query, []any{org, after, max(limit, 0)}, func(r Row) error {
		out = append(out, StoredUsageEvent{Seq: r.Int64(0), Queue: UsageQueue{Org: org, Endpoint: r.Text(1)}, Body: r.Bytes(2)})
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
		if err := tx.Query("SELECT org, endpoint, event_id, body FROM usage_outbox WHERE seq = ? AND state = 'queued'", []any{seq}, func(r Row) error {
			same = usageDigest(UsageQueue{Org: r.Text(0), Endpoint: r.Text(1)}, r.Text(2), r.Bytes(3)) == digest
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

// usageDigest covers the queue and the id too: a number can be used again after its event is
// gone, and a late answer must not meet the other event.
func usageDigest(q UsageQueue, id string, body []byte) string {
	h := sha256.New()
	for _, part := range []string{q.Org, q.Endpoint, id} {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}
