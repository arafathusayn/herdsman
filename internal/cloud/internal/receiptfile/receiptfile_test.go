package receiptfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

var key = bytes.Repeat([]byte{3}, receipt.KeySize)

func chain(t *testing.T, n int) []receipt.Receipt {
	t.Helper()
	var rs []receipt.Receipt
	var last receipt.Head
	for range n {
		r, err := receipt.Seal(key, "cloud_1", last, receipt.Change{Action: "link.end", Actor: "root", Rule: "r", IDs: map[string]string{"from": "ada"}})
		must(t, err)
		rs, last = append(rs, r), r.Head()
	}
	return rs
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newArchive(t *testing.T, rs []receipt.Receipt) *Archive {
	t.Helper()
	a, err := Create(t.TempDir(), t.TempDir(), "cloud_1", key)
	must(t, err)
	must(t, a.Append(t.Context(), rs))
	return a
}

// again is the archive as another process has it.
func (a *Archive) again() *Archive {
	return &Archive{file: a.file, witness: a.witness, installation: a.installation, key: a.key, turn: make(chan struct{}, 1), sync: (*os.File).Sync}
}

func ends(t *testing.T, a *Archive, want receipt.Head) {
	t.Helper()
	for name, one := range map[string]*Archive{"this": a, "another": a.again()} {
		if head, err := one.Head(t.Context()); err != nil || !head.Equal(want) {
			t.Errorf("%s handle: ends at %d, %v, want %d", name, head.Number, err, want.Number)
		}
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func TestTheArchiveKeepsOneChain(t *testing.T) {
	rs := chain(t, 5)
	a := newArchive(t, rs[:3])
	must(t, a.Append(t.Context(), rs[1:2]))
	must(t, a.Append(t.Context(), rs[1:4])) // two that are there, and one more
	other, err := receipt.Seal(key, "cloud_1", rs[0].Head(), receipt.Change{Action: "link.add", Actor: "root", Rule: "r"})
	must(t, err)
	stranger, err := receipt.Seal(key, "cloud_2", rs[3].Head(), receipt.Change{Action: "link.add", Actor: "root", Rule: "r"})
	must(t, err)
	newKey, err := receipt.Seal(bytes.Repeat([]byte{4}, receipt.KeySize), "cloud_1", rs[3].Head(), receipt.Change{Action: "link.add", Actor: "root", Rule: "r"})
	must(t, err)
	damaged := rs[1]
	damaged.Action = "link.add"
	for name, bad := range map[string][]receipt.Receipt{
		"another number 2": {other}, "another installation": {stranger}, "another key": {newKey},
		"a damaged one that is there": {damaged}, "number 0": {{}}, "a gap": {rs[4], rs[3]},
	} {
		if err := a.Append(t.Context(), bad); !errors.Is(err, receipt.ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ends(t, a, rs[3].Head())
	short := newArchive(t, rs[:2])
	if err := short.Append(t.Context(), rs[3:]); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("a gap: %v", err)
	}
	later, err := a.After(t.Context(), 1)
	must(t, err)
	if end, err := receipt.Check(key, "cloud_1", rs[0].Head(), later); err != nil || !end.Equal(rs[3].Head()) {
		t.Errorf("after 1: %+v, %v", end, err)
	}
	if _, err := a.After(t.Context(), 5); !errors.Is(err, ErrNotCurrent) {
		t.Errorf("after more than there is: %v", err)
	}
}

func TestTheArchiveKeepsItsKey(t *testing.T) {
	own := bytes.Clone(key)
	a, err := Create(t.TempDir(), t.TempDir(), "cloud_1", own)
	must(t, err)
	clear(own)
	must(t, a.Append(t.Context(), chain(t, 1)))
	other := a.again()
	other.key = bytes.Repeat([]byte{4}, receipt.KeySize)
	if _, err := other.Head(t.Context()); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("another key: %v", err)
	}
	other = a.again()
	other.installation = "cloud_2"
	if _, err := other.Head(t.Context()); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("another installation: %v", err)
	}
	if _, err := Open("a", "b", "c", key[1:]); err == nil {
		t.Error("a short key was taken")
	}
}

// Every way in is refused, not only Head.
func refused(t *testing.T, name string, a *Archive, rs []receipt.Receipt, want error) {
	t.Helper()
	for _, one := range []*Archive{a, a.again()} {
		_, head := one.Head(t.Context())
		_, after := one.After(t.Context(), 40)
		for what, err := range map[string]error{"Head": head, "After": after, "Append": one.Append(t.Context(), rs)} {
			if !errors.Is(err, want) {
				t.Errorf("%s: %s: %v", name, what, err)
			}
		}
	}
}

func TestAnOldCopyIsNotCurrent(t *testing.T) {
	rs := chain(t, 43)
	a := newArchive(t, rs[:40])
	witness40 := read(t, a.witness)
	must(t, a.Append(t.Context(), rs[40:41]))
	at41 := read(t, a.file)
	must(t, a.Append(t.Context(), rs[41:42]))
	at42, witness42 := read(t, a.file), read(t, a.witness)
	put := func(file, witness []byte) {
		must(t, os.WriteFile(a.file, file, 0o600))
		must(t, os.WriteFile(a.witness, witness, 0o600))
	}
	for name, c := range map[string]struct {
		file, witness []byte
		want          error
	}{
		"ends at 41":                      {at41, witness42, ErrNotCurrent},
		"ends at 41, its witness at 40":   {at41, witness40, ErrNotCurrent},
		"empty":                           {nil, witness42, ErrNotCurrent},
		"cut":                             {at42[:len(at42)-1], witness42, ErrNotCurrent},
		"goes on behind":                  {append(bytes.Clone(at42), "{"...), witness42, ErrNotCurrent},
		"a changed receipt":               {bytes.Replace(at42, []byte(`"from":"ada"`), []byte(`"from":"eve"`), 1), witness42, receipt.ErrBroken},
		"without its start":               {at42[bytes.IndexByte(at42, '\n')+1:], witness42, receipt.ErrBroken},
		"a witness that cannot be read":   {at42, nil, ErrNotCurrent},
		"a witness of another file":       {at42, bytes.Replace(witness42, []byte(`"file":`), []byte(`"file":1`), 1), ErrNotCurrent},
		"a witness that expected another": {at42, bytes.Replace(witness40, []byte(`}}`), []byte(`},"next":{"number":42,"mac":"AAAA"}}`), 1), ErrNotCurrent},
	} {
		put(c.file, c.witness)
		refused(t, name, a, rs[42:], c.want)
	}
	put(at42, witness42)
	ends(t, a, rs[41].Head())

	// Both put back from one moment, the receipts as a new file: the witness knows it.
	must(t, os.Remove(a.file))
	put(at41, bytes.Replace(witness42, []byte(`"number":42`), []byte(`"number":41`), 1))
	refused(t, "a copy of the pair", a, rs[42:], ErrNotCurrent)
	must(t, os.Remove(a.witness))
	refused(t, "no witness", a, rs[42:], ErrNotCurrent)
}

// An append can stop anywhere behind the witness's word that it comes.
func TestAStoppedAppendIsEnded(t *testing.T) {
	rs := chain(t, 4)
	var lines []byte
	for _, r := range rs[1:3] {
		line, err := json.Marshal(r)
		must(t, err)
		lines = append(append(lines, line...), '\n')
	}
	one := bytes.IndexByte(lines, '\n') + 1
	next := rs[2].Head()
	for cut := 0; cut <= len(lines); cut += 1 + min(60, max(0, len(lines)-cut-1)) {
		a := newArchive(t, rs[:1])
		st, err := os.Stat(a.file)
		must(t, err)
		must(t, a.testify(testimony{File: inode(st), Last: rs[0].Head(), Next: &next}))
		f, err := os.OpenFile(a.file, os.O_APPEND|os.O_WRONLY, 0)
		must(t, err)
		_, err = f.Write(lines[:cut])
		must(t, errors.Join(err, f.Close()))
		want := 0
		if cut >= one {
			want++
		}
		if cut == len(lines) {
			want++
		}
		ends(t, a, rs[want].Head())
		must(t, a.Append(t.Context(), rs[1:]))
		ends(t, a, rs[3].Head())
	}
}

// The line can be read again, and is not on the disk. The witness must not say that it is.
func TestAFailedSyncIsNeverSafe(t *testing.T) {
	rs := chain(t, 3)
	a := newArchive(t, rs[:1])
	gone, syncs := errors.New("the disk is away"), 0
	a.sync = func(*os.File) error { syncs++; return gone }
	for try := range 3 {
		if err := a.Append(t.Context(), rs[1:2]); !errors.Is(err, gone) {
			t.Errorf("try %d: %v", try, err)
		}
		if !bytes.Contains(read(t, a.witness), []byte(`"last":{"number":1,`)) {
			t.Fatalf("try %d: the witness says %s", try, read(t, a.witness))
		}
	}
	if syncs != 3 || !bytes.Contains(read(t, a.file), []byte(`"number":2,`)) {
		t.Fatalf("%d syncs, or the line is not there, so this shows nothing", syncs)
	}
	a.sync = (*os.File).Sync
	must(t, a.Append(t.Context(), rs[1:3]))
	ends(t, a, rs[2].Head())
}

// Each handle is as good as a process of its own: the lock is that of the open file.
func TestManyDeliverAtOnce(t *testing.T) {
	rs := chain(t, 60)
	a := newArchive(t, rs[:1])
	var wg sync.WaitGroup
	for i := range 4 {
		one := a
		if i > 1 {
			one = a.again()
		}
		wg.Go(func() {
			for n := 1; n < len(rs); n += i + 1 {
				if err := one.Append(t.Context(), rs[1:n+1]); err != nil {
					t.Errorf("up to %d: %v", n+1, err)
				}
			}
		})
	}
	wg.Wait()
	must(t, a.Append(t.Context(), rs))
	ends(t, a, rs[59].Head())
	if left, _ := os.ReadDir(filepath.Dir(a.witness)); len(left) > 1 {
		t.Errorf("files stay beside the witness: %v", left)
	}
}

func TestHoldKeepsOthersOut(t *testing.T) {
	rs := chain(t, 2)
	a := newArchive(t, rs[:1])
	must(t, a.Hold(t.Context(), func(held receipt.Archive) error {
		for _, one := range []*Archive{a, a.again()} {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if err := one.Append(ctx, rs[1:]); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("somebody else: %v", err)
			}
		}
		return held.Append(t.Context(), rs[1:])
	}))
	ends(t, a, rs[1].Head())
}

// A long chain is read once, not once for each batch.
func TestDeliveryDoesNotReadTheArchiveAgain(t *testing.T) {
	rs := chain(t, 30)
	a := newArchive(t, rs[:10])
	whole := a.known.size
	// What is known is trusted while the file has the same size and time. So a line that
	// changes without either shows whether it was read.
	st, err := os.Stat(a.file)
	must(t, err)
	body := bytes.Replace(read(t, a.file), []byte(`"from":"ada"`), []byte(`"from":"eve"`), 1)
	must(t, os.WriteFile(a.file, body, 0o600))
	must(t, os.Chtimes(a.file, st.ModTime(), st.ModTime()))
	for i := 10; i < 30; i += 5 {
		must(t, a.Append(t.Context(), rs[i:i+5]))
	}
	if a.known.size <= whole || len(a.known.macs) != 30 {
		t.Errorf("%+v", a.known)
	}
	if _, err := a.again().Head(t.Context()); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("somebody who has to read it: %v", err)
	}
}

func TestCreateTakesNoArchiveThatIsThere(t *testing.T) {
	receipts, witness := t.TempDir(), t.TempDir()
	a, err := Create(receipts, witness, "cloud_1", key)
	must(t, err)
	if _, err := Create(receipts, witness, "cloud_1", key); !errors.Is(err, os.ErrExist) {
		t.Errorf("over an empty one: %v", err)
	}
	must(t, a.Append(t.Context(), chain(t, 1)))
	for _, places := range [][2]string{{receipts, witness}, {receipts, t.TempDir()}, {t.TempDir(), witness}} {
		if _, err := Create(places[0], places[1], "cloud_1", key); !errors.Is(err, os.ErrExist) {
			t.Errorf("%v: %v", places, err)
		}
	}
}

// A process that was killed while it wrote the witness has left its file.
func TestAnUnfinishedWitnessIsInNobodysWay(t *testing.T) {
	rs := chain(t, 2)
	a := newArchive(t, rs[:1])
	for _, name := range []string{".last-receipt", ".last-receipt-1", "last-receipt.json.part"} {
		must(t, os.WriteFile(filepath.Join(filepath.Dir(a.witness), name), []byte("{"), 0o400))
	}
	must(t, a.Append(t.Context(), rs[1:]))
	ends(t, a, rs[1].Head())
}

// The process is stopped, or a disk is full, between the two files.
func TestAHalfMadeArchiveIsMadeAgain(t *testing.T) {
	receipts, witness := t.TempDir(), t.TempDir()
	must(t, os.Chmod(witness, 0o500))
	if _, err := Create(receipts, witness, "cloud_1", key); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("a witness was written: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(receipts, "receipts.jsonl")); err != nil {
		t.Fatalf("nothing is left, so this shows nothing: %v", err)
	}
	half, err := Open(receipts, witness, "cloud_1", key)
	must(t, err)
	if _, err := half.Head(t.Context()); !errors.Is(err, ErrNotCurrent) {
		t.Errorf("half an archive answers: %v", err)
	}
	must(t, os.Chmod(witness, 0o700))
	a, err := Create(receipts, witness, "cloud_1", key)
	must(t, err)
	rs := chain(t, 2)
	must(t, a.Append(t.Context(), rs))
	// With receipts it is no half one any more, also when the witness is lost.
	must(t, os.Remove(a.witness))
	if _, err := Create(receipts, witness, "cloud_1", key); !errors.Is(err, os.ErrExist) {
		t.Errorf("over receipts without a witness: %v", err)
	}
	if !bytes.Contains(read(t, a.file), []byte(`"number":2,`)) {
		t.Error("the receipts are gone")
	}
}
