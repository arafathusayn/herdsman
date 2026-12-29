package sqlite

import (
	"errors"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

var errFault = errors.New("injected fault")

// flaky fails the at-th step that runs through it, once. The end of a transaction is a
// step. With gone, SQLite has rolled back by itself when it reports the error.
type flaky struct {
	sqlitefile.Conn
	at    int
	count *int
	gone  bool
}

func (f flaky) hit() bool {
	*f.count++
	if *f.count == f.at && f.gone {
		_, _ = f.Conn.Exec("ROLLBACK") // Behind the end of a transaction there is none.
	}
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
		if err := fn(flaky{Conn: c, at: f.at, count: f.count, gone: f.gone}); err != nil {
			return err
		}
		if (flaky{Conn: c, at: f.at, count: f.count, gone: f.gone}).hit() {
			return errFault
		}
		return nil
	})
}

// stopEverywhere runs op with a fault at each step in turn, and once more with a fault
// that ends the transaction. A stopped run must report it
// and leave every row as it was. The run without a fault must change something.
func stopEverywhere(t *testing.T, s *Store, op func() error) (steps int) {
	t.Helper()
	real := s.w
	defer func() { s.w = real }()
	before := dump(t, real)
	for try := 2; try < 1000; try++ {
		step, count := try/2, 0
		s.w = flaky{Conn: real, at: step, count: &count, gone: try%2 == 1}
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
}

// Whoever passes over an error, and goes on, gets it again and keeps nothing. That holds
// for an error that leaves the transaction open, as this one does.
func TestAWriteIsOverWithItsFirstError(t *testing.T) {
	s := team(t)
	before := dump(t, s.w)
	twice := graph.Node{ID: "ada", Kind: "person"}
	for name, fail := range map[string]func(Tx) error{
		"a statement": func(tx Tx) error { return tx.AddNode(twice) },
		"a question": func(tx Tx) error {
			return tx.c.Query("SELECT * FROM nothing", nil, func(sqlitefile.Row) error { return nil })
		},
		"a statement in a question": func(tx Tx) (err error) {
			_ = tx.c.Query("SELECT 1", nil, func(sqlitefile.Row) error { err = tx.AddNode(twice); return nil })
			return err
		},
	} {
		for _, write := range []func(func(Tx) error) error{
			func(fn func(Tx) error) error { return s.Write(t.Context(), fn) },
			func(fn func(Tx) error) error {
				return s.write(t.Context(), true, func(tx changeTx) error { return fn(tx.Tx) })
			},
		} {
			var first error
			err := write(func(tx Tx) error {
				must(t, tx.AddNode(graph.Node{ID: "new", Kind: "person"}))
				if first = fail(tx); first == nil {
					t.Fatal("no error")
				}
				if err := tx.AddNode(graph.Node{ID: "newer", Kind: "person"}); !errors.Is(err, first) {
					t.Errorf("%s: a statement behind it: %v", name, err)
				}
				if err := tx.c.Query("SELECT 1", nil, func(sqlitefile.Row) error {
					t.Errorf("%s: a question behind it reaches SQLite", name)
					return nil
				}); !errors.Is(err, first) {
					t.Errorf("%s: a question behind it: %v", name, err)
				}
				return nil
			})
			if !errors.Is(err, first) || dump(t, s.w) != before {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	// A reader would go on with a later state of the data.
	count, real := 0, s.r
	defer func() { s.r = real }()
	s.r = flaky{Conn: real, at: 1, count: &count, gone: true}
	if err := s.Read(t.Context(), func(v View) error {
		_, _ = v.Audit(1)
		if _, err := v.Audit(1); !errors.Is(err, errFault) {
			t.Errorf("a reader goes on: %v", err)
		}
		return nil
	}); !errors.Is(err, errFault) {
		t.Error(err)
	}
}
