package sqlitefile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"
)

// The copy that is left shows that SQLite stopped in the middle, and did not end first.
func TestCopyStopsInTheMiddle(t *testing.T) {
	d, s := dir(t), schemaOf(map[string]*fstest.MapFile{"0001_init.sql": v1, "0002_big.sql": {Data: []byte("CREATE TABLE big (b BLOB NOT NULL) STRICT;")}})
	path := filepath.Join(d, "a.db")
	c := open(t, path, Writer, s)
	if _, err := c.Exec("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1200) INSERT INTO big SELECT zeroblob(100000) FROM n"); err != nil {
		t.Fatal(err)
	}
	size := func(name string) int64 {
		st, err := os.Stat(filepath.Join(d, name))
		if err != nil {
			return 0
		}
		return st.Size()
	}
	if err := Copy(t.Context(), path, s, filepath.Join(d, "whole.db")); err != nil {
		t.Fatal(err)
	}
	if err := Copy(t.Context(), path, s, filepath.Join(d, "whole.db")); !errors.Is(err, os.ErrExist) {
		t.Errorf("over another file: %v", err)
	}
	why := errors.New("no more")
	ctx, cancel := context.WithCancelCause(t.Context())
	go func() {
		for size("part.db") == 0 && ctx.Err() == nil {
			time.Sleep(100 * time.Microsecond)
		}
		cancel(why)
	}()
	if err := Copy(ctx, path, s, filepath.Join(d, "part.db")); !errors.Is(err, why) {
		t.Errorf("%v", err)
	}
	if part, whole := size("part.db"), size("whole.db"); whole < 100<<20 || part >= whole {
		t.Errorf("%d bytes of %d were copied", part, whole)
	}
}
