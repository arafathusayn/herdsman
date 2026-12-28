package sqlite

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

func addText(t *testing.T, s *Store, n, size int) error {
	t.Helper()
	return s.Write(t.Context(), func(tx Tx) error {
		_, err := tx.c.Exec("INSERT INTO comment(tool, native, author, body) VALUES ('linear', ?, 'bob', hex(randomblob(?)))", fmt.Sprint(n), size/2)
		return err
	})
}

// fill adds comments until there is no room for a small one.
func fill(t *testing.T, s *Store) {
	t.Helper()
	n := 0
	for _, size := range []int{1 << 20, 64 << 10, 200} {
		for {
			n++
			if err := addText(t, s, n, size); errors.Is(err, ErrFull) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			if n > 5000 {
				t.Fatal("it never gets full")
			}
		}
	}
}

func restrictOnFull(t *testing.T, s *Store) {
	t.Helper()
	do(t, s, "link.end", 4, "kind", "member_of", "from", "bob", "to", "orchard")
	do(t, s, "person.remove", 5, "person", "ada", "issuer", "i", "subject", "s")
	if got := who(t, s, at(6)); got != "" {
		t.Errorf("still in: %s", got)
	}
}

// The person did not hear the answer, and asks again when nothing more fits.
func TestARepeatIsAnsweredWithoutRoom(t *testing.T) {
	full := realFull(t)
	s := team(t)
	grant := changeOf("link.add", 3, "link", "l9", "kind", "includes", "from", "orchard", "to", "api")
	first, err := try(t, s, grant)
	must(t, err)
	limit, spare, w := s.limit, s.spare, s.w
	for name, noRoom := range map[string]func(){
		"at the limit":      func() { s.limit = s.spare },
		"without a reserve": func() { s.spare = 1 << 60 },
		"on a full disk": func() {
			s.w = fullUntilReserveIsGone{Conn: w, reserve: s.folder.reserve(), err: full, writesOnly: true}
		},
	} {
		s.limit, s.spare, s.w = limit, spare, w
		noRoom()
		if again, err := try(t, s, grant); err != nil || !again.Repeated || again.Number != first.Number {
			t.Errorf("%s: %+v, %v", name, again, err)
		}
		if err := addText(t, s, 7, 10); !errors.Is(err, ErrFull) {
			t.Errorf("%s: new content: %v", name, err)
		}
	}
	s.limit, s.spare, s.w = limit, spare, w
}

func TestTheReserveIsThereFromInitOnAndNotTriedInVain(t *testing.T) {
	path := newFolder(t, options(t))
	f := folder(path)
	if st, err := os.Lstat(f.reserve()); err != nil || st.Size() != smallestReserve {
		t.Fatalf("behind Init: %v", err)
	}
	// More than the disk has: known before the first byte.
	if err := f.fillReserve(1 << 60); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("%v", err)
	}
	if st, err := os.Lstat(f.reserve()); err != nil || st.Size() != smallestReserve {
		t.Errorf("a try in vain touched the reserve: %v", err)
	}
}

func TestAFileAtItsLimitStillTakesARemoval(t *testing.T) {
	o := options(t)
	o.Limit = 3 * smallestReserve
	s := team(t)
	path := string(s.folder)
	must(t, s.Close())
	s = openAt(t, path, o)
	fill(t, s)
	if st, err := os.Stat(folder(path).db()); err != nil || st.Size() > o.Limit-o.Reserve || st.Size() < o.Limit-o.Reserve-1<<20 {
		t.Errorf("new content fills %d bytes of %d without %d (%v)", st.Size(), o.Limit, o.Reserve, err)
	}
	big := func(size int64) error {
		return s.write(t.Context(), true, func(tx changeTx) error {
			_, err := tx.c.Exec("INSERT INTO fact(person, model) VALUES ('ada', hex(zeroblob(?)))", size/2)
			return err
		})
	}
	if err := big(o.Reserve / 2); err != nil {
		t.Errorf("a restriction in the reserve: %v", err)
	}
	if err := big(o.Reserve); !errors.Is(err, ErrFull) {
		t.Errorf("a restriction above the limit: %v", err)
	}
	restrictOnFull(t, s)
	do(t, s, "person.purge", 6, "person", "bob")
	if err := addText(t, s, 9000, 1<<20); err != nil {
		t.Errorf("a purge made no room: %v", err)
	}
	if st, err := os.Stat(folder(path).db()); err != nil || st.Size() > o.Limit {
		t.Errorf("%v, %v", st.Size(), err)
	}
}

// fullUntilReserveIsGone is a disk that has no room but that of the reserve.
type fullUntilReserveIsGone struct {
	sqlitefile.Conn
	reserve string
	err     error
	// writesOnly lets a transaction through that changes nothing.
	writesOnly bool
}

func (f fullUntilReserveIsGone) Tx(fn func(sqlitefile.Conn) error) error {
	return f.Conn.Tx(func(c sqlitefile.Conn) error {
		before, err := changes(c)
		if err != nil {
			return err
		}
		if err := fn(c); err != nil {
			return err
		}
		if after, err := changes(c); err != nil || f.writesOnly && after == before {
			return err
		}
		if _, err := os.Lstat(f.reserve); err == nil {
			return f.err
		}
		return nil
	})
}

func realFull(t *testing.T) error {
	t.Helper()
	s := team(t)
	_, err := s.w.Exec("PRAGMA max_page_count = 1")
	must(t, err)
	_, err = s.w.Exec("INSERT INTO fact(person, model) VALUES ('bob', hex(zeroblob(1000000)))")
	if !sqlitefile.IsFull(err) {
		t.Fatalf("not full: %v", err)
	}
	return err
}

func TestTheReserveIsForRestrictionsOnly(t *testing.T) {
	full := realFull(t)
	s := team(t)
	s.w = fullUntilReserveIsGone{Conn: s.w, reserve: s.folder.reserve(), err: full}
	if err := addText(t, s, 1, 100); !errors.Is(err, ErrFull) {
		t.Errorf("new content: %v", err)
	}
	if st, err := os.Lstat(s.folder.reserve()); err != nil || st.Size() != s.spare {
		t.Fatalf("new content used the reserve: %v", err)
	}
	restrictOnFull(t, s)
	if err := addText(t, s, 2, 100); !errors.Is(err, ErrFull) {
		t.Errorf("new content: %v", err)
	}
	if st, err := os.Lstat(s.folder.reserve()); err != nil || st.Size() != s.spare {
		t.Errorf("the reserve does not come back: %v", err)
	}
}

// TestAFullDiskStillTakesARemoval needs a small disk of its own, which it fills to the
// last byte. HERDSMAN_SMALL_DISK names its folder.
func TestAFullDiskStillTakesARemoval(t *testing.T) {
	disk := os.Getenv("HERDSMAN_SMALL_DISK")
	if disk == "" {
		t.Skip("HERDSMAN_SMALL_DISK names no disk to fill")
	}
	path, err := os.MkdirTemp(disk, "cloud")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(path) })
	o := options(t)
	_, err = Init(t.Context(), path, o, FromArchive, at(1))
	must(t, err)
	s := openAt(t, path, o)
	members(t, s)
	fillDisk(t, filepath.Join(path, "..", "filler"))
	if err := addText(t, s, 1, 4<<20); !errors.Is(err, ErrFull) {
		t.Fatalf("the disk is not full: %v", err)
	}
	restrictOnFull(t, s)
	if _, err := os.Lstat(s.folder.reserve()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the removal did not need the reserve, so this shows nothing: %v", err)
	}
	// New content gets in only behind a whole reserve.
	err = addText(t, s, 2, 100)
	if st, statErr := os.Lstat(s.folder.reserve()); err == nil && (statErr != nil || st.Size() != s.spare) || err != nil && !errors.Is(err, ErrFull) {
		t.Errorf("new content: %v, the reserve: %v", err, statErr)
	}
	must(t, s.Close())
	s = openAt(t, path, o)
	if got := who(t, s, at(6)); got != "" {
		t.Errorf("after a new start: %s", got)
	}
	_ = dump(t, s.w)
}

func fillDisk(t *testing.T, name string) {
	t.Helper()
	f, err := os.Create(name)
	must(t, err)
	t.Cleanup(func() { _ = f.Close(); _ = os.Remove(name) })
	for size := 1 << 20; size >= 1; size /= 2 {
		b := make([]byte, size)
		_, _ = rand.Read(b)
		for {
			if _, err := f.Write(b); err != nil {
				break
			}
		}
		_ = f.Sync()
	}
}
