package sqlitefile

import (
	"errors"
	"path/filepath"
	"testing"
)

// OR ROLLBACK lets SQLite end the transaction by itself, as it does after some errors of
// the disk.
const endsItself = "INSERT OR ROLLBACK INTO meta(k, v) VALUES ('kind', 'twice')"

func count(t *testing.T, c Conn) (n int64) {
	t.Helper()
	if err := c.Query("SELECT count(*) FROM note", nil, func(r Row) error { n = r.Int64(0); return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNothingRunsBehindATransactionThatEndedItself(t *testing.T) {
	c := open(t, filepath.Join(dir(t), "notes.db"), Writer)
	defer c.Close()
	add := func(c Conn) error { _, err := c.Exec("INSERT INTO note(a) VALUES (1)"); return err }
	for name, next := range map[string]func(Conn) error{
		"a statement":     add,
		"a question":      func(c Conn) error { return c.Query("SELECT a FROM note", nil, func(Row) error { return nil }) },
		"a pragma":        func(c Conn) error { _, err := c.Exec("PRAGMA user_version = 77"); return err },
		"a script":        func(c Conn) error { return execScript(c, "INSERT INTO note(a) VALUES (2);") },
		"a new beginning": func(c Conn) error { _, err := c.Exec("BEGIN"); return err },
		"nothing":         func(Conn) error { return ErrRolledBack },
	} {
		err := c.Tx(func(c Conn) error {
			if err := add(c); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exec(endsItself); err == nil || errors.Is(err, ErrRolledBack) {
				t.Errorf("%s: the first error is lost: %v", name, err)
			}
			for range 2 {
				if err := next(c); !errors.Is(err, ErrRolledBack) {
					t.Errorf("%s runs behind it: %v", name, err)
				}
			}
			return nil // It passes over all of them.
		})
		if !errors.Is(err, ErrRolledBack) || count(t, c) != 0 {
			t.Errorf("%s: %v, %d rows are kept", name, err, count(t, c))
		}
	}
	mine := errors.New("mine")
	if err := c.Tx(func(c Conn) error { _, _ = c.Exec(endsItself); return mine }); err != mine {
		t.Errorf("an error of the caller became %v", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = c.Tx(func(c Conn) error { _, _ = c.Exec(endsItself); panic("stop") })
	}()
	// The connection is good for the next one, and an error that ends nothing ends nothing.
	if err := c.Tx(func(c Conn) error {
		if _, err := c.Exec("INSERT INTO meta(k, v) VALUES ('kind', 'twice')"); err == nil {
			t.Error("two rows have one key")
		}
		return add(c)
	}); err != nil || count(t, c) != 1 {
		t.Errorf("%v, %d rows", err, count(t, c))
	}
}
