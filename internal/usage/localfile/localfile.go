// Package localfile keeps the usage sessions that run, and their reports until the outbox
// has them, in a file of its own. It is apart from the account database because an older
// herdsman does not start with a newer schema there, and does not look at this file.
package localfile

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
)

//go:embed schema/usage/*.sql
var schemaFS embed.FS

// File is the open file.
type File struct {
	mu sync.Mutex // a connection is for one goroutine at a time
	db sqlitefile.Conn
	// rows is the most reports of one organisation that wait.
	rows int64
}

// maxRows is as many as the outbox keeps for one address.
const maxRows = 10_000

// Open opens the file at path, and creates a missing one. Its folder has mode 700.
// program is the version of herdsman that writes. One that a newer herdsman wrote, or
// that is no such file, is refused and not changed. Whoever gets an error can go on with
// usage.InRAM: the sessions are counted then, and end with the daemon.
func Open(path, program string) (*File, error) {
	db, err := sqlitefile.Open(path, sqlitefile.Writer, sqlitefile.Schema{Kind: "usage", Files: schemaFS, Program: program, Remedy: "start the daemon"})
	if err != nil {
		return nil, err
	}
	return &File{db: db, rows: maxRows}, nil
}

// Close closes the file. Nothing of it may be used after that.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.db.Close()
}

// Of returns the memory of one organisation.
func (f *File) Of(org string) usage.Memory { return memory{f, org} }

type memory struct {
	*File
	org string
}

func (m memory) tx(do func(sqlitefile.Conn) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.db.Tx(do)
}

// Save implements usage.Memory in one transaction.
func (m memory) Save(records []usage.Record, keep func(usage.Handover) bool) error {
	return m.tx(func(tx sqlitefile.Conn) error {
		if keep != nil {
			if err := m.refuse(tx, keep); err != nil {
				return err
			}
		}
		for _, r := range records {
			if err := m.save(tx, r); err != nil {
				return err
			}
		}
		return m.bound(tx)
	})
}

// refuse deletes the reports that keep does not want.
func (m memory) refuse(tx sqlitefile.Conn, keep func(usage.Handover) bool) error {
	var gone []int64
	err := m.pending(tx, 0, -1, func(seq int64, h usage.Handover) {
		if !keep(h) {
			gone = append(gone, seq)
		}
	})
	for _, seq := range gone {
		if err != nil {
			break
		}
		_, err = tx.Exec("DELETE FROM pending_event WHERE seq = ?", seq)
	}
	return err
}

func (m memory) save(tx sqlitefile.Conn, r usage.Record) error {
	if r.State != nil {
		if err := m.saveState(tx, *r.State); err != nil {
			return err
		}
	}
	if r.Lost {
		if err := m.note(tx); err != nil {
			return err
		}
	}
	by := r.Binding
	return each(r.Handover, func(e usage.Event, body, endpoint string) error {
		// The end is as in usage.Event.over.
		_, err := tx.Exec(`INSERT INTO pending_event(seq, org, endpoint, event_id, session, conversation, named, replaced, service, issuer, subject, sign_in, series, event) VALUES ((SELECT coalesce(max(seq), 0) + 1 FROM pending_event), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(org, endpoint, event_id, session, conversation) DO UPDATE SET seq = excluded.seq, service = excluded.service, issuer = excluded.issuer, subject = excluded.subject, sign_in = excluded.sign_in, series = excluded.series, event = excluded.event,
				named = iif(event = excluded.event, named, excluded.named), replaced = iif(event = excluded.event, replaced, 1)`,
			m.org, endpoint, e.ID, e.Origin.Session[:], e.Origin.Conversation, e.Origin.By, e.Origin.Replaced, r.Service, by.Person.Issuer, by.Person.Subject, by.Person.SignIn, by.Series, body)
		return err
	})
}

// bound deletes the reports that were written longest ago when more wait than rows, as
// the outbox does, and notes that some are lost.
func (m memory) bound(tx sqlitefile.Conn) error {
	n := int64(0)
	if err := tx.Query("SELECT count(*) FROM pending_event WHERE org = ?", []any{m.org}, func(r sqlitefile.Row) error { n = r.Int64(0); return nil }); err != nil || n <= m.rows {
		return err
	}
	if _, err := tx.Exec("DELETE FROM pending_event WHERE seq IN (SELECT seq FROM pending_event WHERE org = ? ORDER BY seq LIMIT ?)", m.org, n-m.rows); err != nil {
		return err
	}
	return m.note(tx)
}

// note says that counts can be missing. An older note keeps its time.
func (m memory) note(tx sqlitefile.Conn) error {
	_, err := tx.Exec("INSERT INTO lost(org, since) VALUES (?, unixepoch()) ON CONFLICT(org) DO NOTHING", m.org)
	return err
}

// Lost implements usage.Memory.
func (m memory) Lost() (since time.Time, err error) {
	err = m.tx(func(tx sqlitefile.Conn) error {
		return tx.Query("SELECT since FROM lost WHERE org = ?", []any{m.org}, func(r sqlitefile.Row) error {
			since = time.Unix(r.Int64(0), 0).UTC()
			return nil
		})
	})
	return since, err
}

// each calls do for every event and address of a handover.
func each(h usage.Handover, do func(e usage.Event, body, endpoint string) error) error {
	for _, e := range h.Events {
		to := e.To
		e.To = nil // Each row has one of them.
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		for _, endpoint := range to {
			if err := do(e, string(body), endpoint); err != nil {
				return err
			}
		}
	}
	return nil
}

// thing is what a row of live_seen is about, and seen the rest of the row.
type (
	thing struct{ kind, name string }
	seen  struct{ started, ended, total int64 }
)

func (m memory) saveState(tx sqlitefile.Conn, s usage.State) error {
	want := make(map[thing]seen, len(s.Counters)+len(s.Intervals))
	for name, c := range s.Counters {
		want[thing{"counter", name}] = seen{c.Start.UnixNano(), c.End.UnixNano(), c.Count}
	}
	for name, end := range s.Intervals {
		want[thing{"interval", name}] = seen{ended: end.UnixNano()}
	}
	s.Counters, s.Intervals = nil, nil
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO live_member(org, session, state) VALUES (?, ?, ?) ON CONFLICT(org, session) DO UPDATE SET state = excluded.state", m.org, s.Key[:], string(body)); err != nil {
		return err
	}
	id, _, _, err := m.member(tx, s.Key)
	if err != nil {
		return err
	}
	// The file is compared, and not what was written last: a write that failed can be
	// in it all the same.
	have, err := seenOf(tx, id)
	if err != nil {
		return err
	}
	for t := range have {
		if _, there := want[t]; there {
			continue
		}
		if _, err := tx.Exec("DELETE FROM live_seen WHERE member = ? AND kind = ? AND name = ?", id, t.kind, t.name); err != nil {
			return err
		}
	}
	maps.DeleteFunc(want, func(t thing, w seen) bool { h, there := have[t]; return there && h == w })
	for t, w := range want {
		if _, err := tx.Exec(`INSERT INTO live_seen(member, kind, name, started, ended, total) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(member, kind, name) DO UPDATE SET started = excluded.started, ended = excluded.ended, total = excluded.total`, id, t.kind, t.name, w.started, w.ended, w.total); err != nil {
			return err
		}
	}
	return nil
}

func (m memory) member(tx sqlitefile.Conn, session usage.SessionKey) (id int64, state string, found bool, err error) {
	err = tx.Query("SELECT id, state FROM live_member WHERE org = ? AND session = ?", []any{m.org, session[:]}, func(r sqlitefile.Row) error {
		id, state, found = r.Int64(0), r.Text(1), true
		return nil
	})
	return id, state, found, err
}

func seenOf(tx sqlitefile.Conn, member int64) (map[thing]seen, error) {
	out := map[thing]seen{}
	err := tx.Query("SELECT kind, name, started, ended, total FROM live_seen WHERE member = ?", []any{member}, func(r sqlitefile.Row) error {
		out[thing{r.Text(0), r.Text(1)}] = seen{r.Int64(2), r.Int64(3), r.Int64(4)}
		return nil
	})
	return out, err
}

// Sessions implements usage.Memory.
func (m memory) Sessions() (all []usage.SessionKey, err error) {
	err = m.tx(func(tx sqlitefile.Conn) error {
		return tx.Query("SELECT session FROM live_member WHERE org = ? ORDER BY session", []any{m.org}, func(r sqlitefile.Row) error {
			var id usage.SessionKey
			if n := copy(id[:], r.Bytes(0)); n != len(id) {
				return fmt.Errorf("the name of a usage session has %d bytes", n)
			}
			all = append(all, id)
			return nil
		})
	})
	return all, err
}

// Load implements usage.Memory.
func (m memory) Load(session usage.SessionKey) (s usage.State, found bool, err error) {
	err = m.tx(func(tx sqlitefile.Conn) error {
		id, body, there, err := m.member(tx, session)
		if err != nil || !there {
			return err
		}
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			return fmt.Errorf("the state of a usage session cannot be read: %w", err)
		}
		all, err := seenOf(tx, id)
		if err != nil {
			return err
		}
		at := func(nanos int64) time.Time { return time.Unix(0, nanos).UTC() }
		s.Counters, s.Intervals = map[string]usage.Counter{}, map[string]time.Time{}
		for t, v := range all {
			if t.kind == "counter" {
				s.Counters[t.name] = usage.Counter{Start: at(v.started), End: at(v.ended), Count: v.total}
			} else {
				s.Intervals[t.name] = at(v.ended)
			}
		}
		found = true
		return nil
	})
	return s, found && err == nil, err
}

// End implements usage.Memory.
func (m memory) End(session usage.SessionKey) error {
	return m.tx(func(tx sqlitefile.Conn) error {
		_, err := tx.Exec("DELETE FROM live_member WHERE org = ? AND session = ?", m.org, session[:])
		return err
	})
}

// Clear implements usage.Memory. A row that has another event or another binding by now
// is a newer one.
func (m memory) Clear(h usage.Handover) error {
	return m.tx(func(tx sqlitefile.Conn) error {
		return each(h, func(e usage.Event, body, endpoint string) error {
			by := h.Binding
			_, err := tx.Exec(`DELETE FROM pending_event WHERE org = ? AND endpoint = ? AND event_id = ? AND session = ? AND conversation = ? AND service = ? AND issuer = ? AND subject = ? AND sign_in = ? AND series = ? AND event = ?`,
				m.org, endpoint, e.ID, e.Origin.Session[:], e.Origin.Conversation, h.Service, by.Person.Issuer, by.Person.Subject, by.Person.SignIn, by.Series, body)
			return err
		})
	})
}

// Pending implements usage.Memory, with one handover for each row.
func (m memory) Pending(after int64, limit int) (out []usage.Handover, last int64, err error) {
	err = m.tx(func(tx sqlitefile.Conn) error {
		return m.pending(tx, after, limit, func(seq int64, h usage.Handover) { out, last = append(out, h), seq })
	})
	return out, last, err
}

// pending gives the rows after a seq in their order. A limit below 0 is none.
func (m memory) pending(tx sqlitefile.Conn, after int64, limit int, do func(int64, usage.Handover)) error {
	return tx.Query("SELECT seq, endpoint, service, issuer, subject, sign_in, series, event, session, conversation, named, replaced FROM pending_event WHERE org = ? AND seq > ? ORDER BY seq LIMIT ?", []any{m.org, after, limit}, func(r sqlitefile.Row) error {
		var e usage.Event
		read := json.NewDecoder(bytes.NewReader(r.Bytes(7)))
		read.UseNumber() // The body has to be the same again, or it would be another report.
		if err := read.Decode(&e); err != nil {
			return fmt.Errorf("a usage report that waits cannot be read: %w", err)
		}
		e.To = []string{r.Text(1)}
		e.Origin = usage.Origin{Conversation: r.Text(9), By: r.Int64(10), Replaced: r.Int64(11) == 1}
		copy(e.Origin.Session[:], r.Bytes(8))
		by := usage.Binding{Person: usage.Person{Issuer: r.Text(3), Subject: r.Text(4), SignIn: r.Text(5)}, Series: r.Text(6)}
		do(r.Int64(0), usage.Handover{Service: r.Text(2), Binding: by, Events: []usage.Event{e}})
		return nil
	})
}
