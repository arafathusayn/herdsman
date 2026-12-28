package sqlite

import (
	"errors"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

var errFault = errors.New("injected fault")

// flaky fails the at-th step that runs through it. The end of a transaction is a step.
type flaky struct {
	sqlitefile.Conn
	at    int
	count *int
}

func (f flaky) hit() bool {
	*f.count++
	return *f.count == f.at
}

func (f flaky) Exec(q string, args ...any) (int64, error) {
	if f.hit() {
		return 0, errFault
	}
	return f.Conn.Exec(q, args...)
}

func (f flaky) Query(q string, args []any, fn func(sqlitefile.Row) error) error {
	// The log is emptied behind the change, and nobody waits for it.
	if q != "PRAGMA wal_checkpoint(TRUNCATE)" && f.hit() {
		return errFault
	}
	return f.Conn.Query(q, args, fn)
}

func (f flaky) Tx(fn func(sqlitefile.Conn) error) error {
	return f.Conn.Tx(func(c sqlitefile.Conn) error {
		if err := fn(flaky{Conn: c, at: f.at, count: f.count}); err != nil {
			return err
		}
		if f.hit() {
			return errFault
		}
		return nil
	})
}

// stopEverywhere runs op with a fault at each step in turn. A stopped run must report it
// and leave every row as it was. The run without a fault must change something.
func stopEverywhere(t *testing.T, s *Store, op func() error) (steps int) {
	t.Helper()
	real := s.w
	defer func() { s.w = real }()
	before := dump(t, real)
	for step := 1; step < 500; step++ {
		count := 0
		s.w = flaky{Conn: real, at: step, count: &count}
		err := op()
		if count < step {
			if err != nil || dump(t, real) == before {
				t.Fatalf("without a fault: %v", err)
			}
			return step - 1
		}
		if err == nil || !strings.Contains(err.Error(), errFault.Error()) {
			t.Fatalf("step %d: %v", step, err)
		}
		if after := dump(t, real); after != before {
			t.Fatalf("step %d left a part:\n%s\nbefore:\n%s", step, after, before)
		}
	}
	t.Fatal("the operation never ended")
	return 0
}

func TestAStoppedWriteChangesNothing(t *testing.T) {
	for name, c := range map[string]receipt.Change{
		"grant":  changeOf("link.add", 3, "link", "l9", "kind", "includes", "from", "orchard", "to", "api"),
		"demote": changeOf("link.end", 3, "kind", "member_of", "from", "ada", "to", "orchard"),
		"remove": changeOf("person.remove", 3, "person", "ada", "issuer", "i", "subject", "s"),
		"purge":  changeOf("person.purge", 3, "person", "ada"),
	} {
		t.Run(name, func(t *testing.T) {
			s := team(t)
			if steps := stopEverywhere(t, s, func() error { _, err := try(t, s, c); return err }); steps < 7 {
				t.Errorf("only %d steps", steps)
			}
		})
	}
	s := team(t)
	stopEverywhere(t, s, func() error { return s.Ledger().Safe(t.Context(), 2) })
}
