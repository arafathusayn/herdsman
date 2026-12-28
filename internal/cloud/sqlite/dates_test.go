package sqlite

import (
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// dated checks that the last change has this date in all that it wrote.
func dated(t *testing.T, s *Store, want int64) {
	t.Helper()
	must(t, s.Read(t.Context(), func(v View) error {
		entries, err := v.Audit(1)
		must(t, err)
		rs, err := v.receipts("ORDER BY number DESC LIMIT 1")
		must(t, err)
		var link, latest int64
		_, err = v.one("SELECT (SELECT MAX(MAX(from_at, COALESCE(to_at, from_at))) FROM link), latest_at FROM installation", nil, func(r sqlitefile.Row) {
			link, latest = r.Int64(0), r.Int64(1)
		})
		if entries[0].At != want || rs[0].At != want || link != want || latest != want {
			t.Errorf("audit %d, receipt %d, link %d, latest %d, want %d", entries[0].At, rs[0].At, link, latest, want)
		}
		return err
	}))
}

func TestDatesNeverGoBack(t *testing.T) {
	s := team(t)
	end := func(d int64) {
		t.Helper()
		do(t, s, "link.end", d, "kind", "member_of", "from", "ada", "to", "orchard")
	}
	add := func(d int64, id string) {
		t.Helper()
		do(t, s, "link.add", d, "link", id, "kind", "member_of", "from", "ada", "to", "orchard")
	}
	end(10)
	dated(t, s, 10*day)
	add(5, "back") // the clock was put back
	dated(t, s, 10*day+1)

	path := string(s.folder) // and once more, over a restart
	must(t, s.Close())
	s = openAt(t, path, options(t))
	end(6)
	dated(t, s, 10*day+2)

	add(11, "one") // it has caught up
	dated(t, s, 11*day)
	end(11) // in the same millisecond
	dated(t, s, 11*day+1)
	add(11, "two")
	dated(t, s, 11*day+2)

	end(40000) // far ahead, and right again
	dated(t, s, 40000*day)
	add(12, "right")
	dated(t, s, 40000*day+1)
	end(-9) // from before 1970
	dated(t, s, 40000*day+2)
	do(t, s, "person.remove", 12, "person", "bob", "issuer", "i", "subject", "s")
	dated(t, s, 40000*day+3)
}

func TestAnOrdinaryWriteMovesTheDateToo(t *testing.T) {
	s := team(t)
	s.setClock(20 * day)
	addNode(t, s, "field", "project")
	added := int64(0)
	must(t, s.w.Query("SELECT added_at FROM node WHERE id = 'field'", nil, func(r sqlitefile.Row) error { added = r.Int64(0); return nil }))
	if added != 20*day {
		t.Errorf("added at %d", added)
	}
	do(t, s, "link.add", 7, "link", "x", "kind", "member_of", "from", "ada", "to", "field")
	dated(t, s, 20*day+1)

	// What writes nothing leaves no date, and neither does what was refused.
	s.setClock(30 * day)
	must(t, s.Write(t.Context(), func(Tx) error { return nil }))
	if err := s.Write(t.Context(), func(tx Tx) error { return tx.AddNode(graph.Node{ID: "y", Kind: "wish"}) }); err == nil {
		t.Error("an unknown kind was taken")
	}
	do(t, s, "link.end", 21, "kind", "member_of", "from", "ada", "to", "field")
	dated(t, s, 21*day)
}

// An action works with a change of its own, and all that it can spoil there is the date.
func TestAnActionCannotChangeTheDate(t *testing.T) {
	s, seen := team(t), int64(0)
	path, o := string(s.folder), options(t)
	must(t, s.Close())
	o.Actions = append(o.Actions, change.Action{Name: "domain.end", Object: "to", Restricts: true, Apply: func(t change.Things, c *receipt.Change) error {
		seen, c.At = c.At, 99*day
		return errors.Join(t.EndLinks("ada"), t.Block("i", "s"), t.Mark([]receipt.Mark{{Tool: "linear", ID: "x"}}))
	}})
	s = openAt(t, path, o)
	s.setClock(8 * day)
	_, err := s.Changes().Do(t.Context(), opOf(t, "op", "x"), changeOf("domain.end", 77, "to", "orchard"))
	must(t, err)
	dated(t, s, 8*day)
	if seen != 8*day {
		t.Errorf("the action saw %d", seen)
	}
	var blocked, marked int64
	must(t, s.w.Query("SELECT (SELECT at FROM blocked), (SELECT at FROM mark)", nil, func(r sqlitefile.Row) error {
		blocked, marked = r.Int64(0), r.Int64(1)
		return nil
	}))
	if blocked != 8*day || marked != 8*day {
		t.Errorf("blocked %d, marked %d", blocked, marked)
	}
	must(t, s.write(t.Context(), true, func(tx changeTx) error {
		must(t, tx.Note(audit.Entry{Actor: "root", Action: "a", Object: "b", Rule: "r", At: 99 * day}))
		_, err := tx.AddReceipt(receipt.Change{Action: "a", Actor: "root", Rule: "r", At: 99 * day})
		must(t, err)
		return tx.AddLink("l9", graph.Pair{Kind: "member_of", From: "ada", To: "orchard"})
	}))
	dated(t, s, 8*day+1)
}

func TestNobodyBringsTheDateOfAChange(t *testing.T) {
	s := team(t)
	s.setClock(8 * day)
	c := changeOf("link.end", 99, "kind", "member_of", "from", "ada", "to", "orchard")
	_, err := s.Changes().Do(t.Context(), opOf(t, "op", "x"), c)
	must(t, err)
	dated(t, s, 8*day)
	if got := who(t, s, at(8).Add(-time.Millisecond)); got != "ada1 bob1" {
		t.Errorf("before it: %s", got)
	}
}
