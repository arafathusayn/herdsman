package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/internal/receiptfile"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// alone is a team on a computer with one volume.
func alone(t *testing.T) *Store {
	t.Helper()
	path := t.TempDir()
	_, err := Init(t.Context(), path, options(t), DefinitionsOnly, at(1))
	must(t, err)
	s := openAt(t, path, options(t))
	members(t, s)
	return s
}

func newArchive(t *testing.T, s *Store) *receiptfile.Archive {
	t.Helper()
	a, err := receiptfile.Create(t.TempDir(), t.TempDir(), s.installation, receiptKey)
	must(t, err)
	return a
}

func mustBe(t *testing.T, s *Store, how Recovery, last, safe int64) {
	t.Helper()
	st, err := s.Status(t.Context())
	if err != nil || st.Recovery != how || st.Last != last || st.Safe != safe {
		t.Errorf("%+v, %v, want %s with %d of %d", st, err, how, safe, last)
	}
}

func TestInitAsksHowToRecover(t *testing.T) {
	for _, how := range []Recovery{"", "maybe"} {
		if _, err := Init(t.Context(), t.TempDir(), options(t), how, at(1)); err == nil || !strings.Contains(err.Error(), "say how") {
			t.Errorf("%q: %v", how, err)
		}
	}
	s := team(t)
	st, err := s.Status(t.Context())
	if err != nil || st.Installation != s.installation || st.Epoch == "" || !st.Since.Equal(at(1)) {
		t.Errorf("%+v, %v", st, err)
	}
	mustBe(t, s, FromArchive, 3, 0)
	must(t, receipt.Deliver(t.Context(), s.Ledger(), newArchive(t, s)))
	mustBe(t, s, FromArchive, 3, 3)
}

func TestNothingIsSafeWithoutAnArchive(t *testing.T) {
	s := alone(t)
	a := newArchive(t, s)
	if err := receipt.Deliver(t.Context(), s.Ledger(), a); !errors.Is(err, ErrNoArchive) {
		t.Errorf("Deliver: %v", err)
	}
	if head, err := a.Head(t.Context()); err != nil || head.Number != 0 {
		t.Errorf("the archive has %d receipts, %v", head.Number, err)
	}
	if err := s.Ledger().Safe(t.Context(), 1); !errors.Is(err, ErrNoArchive) {
		t.Errorf("Safe: %v", err)
	}
	if res := do(t, s, "link.end", 4, "kind", "member_of", "from", "ada", "to", "orchard"); res.Safe {
		t.Error("a change is called safe")
	}
	path := string(s.folder)
	must(t, s.Close())
	mustBe(t, openAt(t, path, options(t)), DefinitionsOnly, 4, 0)
}

// busy is an archive during whose first answer somebody makes another change.
type busy struct {
	receipt.Archive
	once func()
}

func (b *busy) Head(ctx context.Context) (receipt.Head, error) {
	h, err := b.Archive.Head(ctx)
	if b.once != nil {
		b.once()
		b.once = nil
	}
	return h, err
}

func TestAnArchiveCanBeAddedLater(t *testing.T) {
	s := alone(t)
	for n := range batch { // more than one batch
		do(t, s, "person.remove", 4, "person", "ada", "issuer", "i", "subject", fmt.Sprint(n))
	}
	a := newArchive(t, s)
	gone := errors.New("the disk is away")
	if err := s.UseArchive(t.Context(), refusing{a, gone}); !errors.Is(err, gone) {
		t.Errorf("a failing archive: %v", err)
	}
	mustBe(t, s, DefinitionsOnly, batch+3, 0)
	must(t, s.UseArchive(t.Context(), &busy{Archive: a, once: func() {
		do(t, s, "link.end", 5, "kind", "member_of", "from", "bob", "to", "orchard")
	}}))
	mustBe(t, s, FromArchive, batch+4, batch+4)
	rs, err := a.After(t.Context(), 0)
	must(t, err)
	if end, err := receipt.Check(receiptKey, s.installation, receipt.Head{}, rs); err != nil || end.Number != batch+4 {
		t.Errorf("the archive ends at %d, %v", end.Number, err)
	}
	// From here on it is like any other.
	do(t, s, "person.remove", 6, "person", "bob", "issuer", "i", "subject", "bob")
	must(t, receipt.Deliver(t.Context(), s.Ledger(), a))
	mustBe(t, s, FromArchive, batch+5, batch+5)
}

type refusing struct {
	receipt.Archive
	err error
}

func (r refusing) Append(context.Context, []receipt.Receipt) error { return r.err }

func TestAnArchiveThatKnowsMoreIsNotAdded(t *testing.T) {
	s, stranger := alone(t), alone(t)
	a := newArchive(t, s)
	rs := func(s *Store) (rs []receipt.Receipt) {
		must(t, s.Read(t.Context(), func(v View) (err error) { rs, err = v.receipts("ORDER BY number"); return err }))
		return rs
	}
	own := rs(s)
	more, err := receipt.Seal(receiptKey, s.installation, own[2].Head(), changeOf("link.end", 9, "kind", "member_of", "from", "bob", "to", "orchard"))
	must(t, err)
	must(t, a.Append(t.Context(), append(own, more)))
	before := dump(t, s.w)
	for name, archive := range map[string]receipt.Archive{"it has receipt 4": a, "of another installation": newArchive(t, stranger)} {
		if err := s.UseArchive(t.Context(), archive); !errors.Is(err, receipt.ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if dump(t, s.w) != before {
		t.Error("a refused archive changed something")
	}
}

// Two archives would each look whole, and one of them would lack a removal.
func TestAnInstallationKeepsItsArchive(t *testing.T) {
	s := alone(t)
	must(t, s.UseArchive(t.Context(), newArchive(t, s)))
	other := newArchive(t, s)
	if err := s.UseArchive(t.Context(), other); !errors.Is(err, ErrHasArchive) {
		t.Errorf("UseArchive: %v", err)
	}
	do(t, s, "link.end", 4, "kind", "member_of", "from", "ada", "to", "orchard")
	if err := receipt.Deliver(t.Context(), s.Ledger(), other); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("Deliver: %v", err)
	}
	if head, err := other.Head(t.Context()); err != nil || head.Number != 0 {
		t.Errorf("the other one has %d receipts, %v", head.Number, err)
	}
}

func TestAStoppedUseOfAnArchiveChangesNothing(t *testing.T) {
	s := alone(t)
	a := newArchive(t, s)
	if steps := stopEverywhere(t, s, func() error { return s.UseArchive(t.Context(), a) }); steps < 5 {
		t.Errorf("only %d steps", steps)
	}
	mustBe(t, s, FromArchive, 3, 3)
}

func TestDefinitionsNameNoPeople(t *testing.T) {
	for _, s := range []*Store{team(t), alone(t)} {
		must(t, s.Write(t.Context(), func(tx Tx) error {
			_, err := tx.c.Exec("INSERT INTO project(id, name, budget) VALUES ('orchard', 'The Orchard', 'a secret plan'), ('ada', 'Ada L.', 'x'), ('nobody', 'No Node', 'x')")
			return err
		}))
		do(t, s, "link.add", 3, "link", "i1", "kind", "includes", "from", "orchard", "to", "api")
		do(t, s, "link.add", 3, "link", "i2", "kind", "tracks", "from", "orchard", "to", "api")
		do(t, s, "link.end", 4, "kind", "tracks", "from", "orchard", "to", "api")
		before := dump(t, s.w)
		var out bytes.Buffer
		must(t, s.Definitions(t.Context(), &out))
		for _, want := range []string{"orchard", "The Orchard", "api", "includes"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("no %s in %s", want, out.String())
			}
		}
		for _, not := range []string{"ada", "bob", "member_of", "tracks", "secret plan", "clickup", "Ada L.", "No Node"} {
			if strings.Contains(out.String(), not) {
				t.Errorf("%s in %s", not, out.String())
			}
		}
		if !json.Valid(out.Bytes()) || dump(t, s.w) != before {
			t.Error("not JSON, or the export changed the installation")
		}
	}
}
