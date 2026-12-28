// Package receiptfile keeps the receipts in a file, and its end in a second one, the
// witness. It does not look where the two lie. The package filearchive does, and is the
// only way to them for a program: Go lets nothing outside internal/cloud import this one.
//
// A copy of a chain that ends too early looks whole. So the witness holds the last
// receipt, and the number that the file system gives the receipts' file. An archive that
// ends before its witness, goes on behind it, or was put back as another file, gives no
// answer. Before receipts are written, the witness gets the end that they will have. So
// only an append that was stopped can leave the file ahead of it.
//
// When both files were overwritten in place with copies of one moment, nothing here can
// notice it.
package receiptfile

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// ErrNotCurrent reports an archive that cannot show that it has the last receipt.
var ErrNotCurrent = errors.New("the receipt archive cannot show that it is up to date")

// Archive is a receipt.Archive in a file.
type Archive struct {
	file, witness string
	installation  string
	key           []byte
	// turn is held together with the lock of the file. It guards known.
	turn  chan struct{}
	known known
	sync  func(*os.File) error // tests let it fail
}

// known is what the file held when this Archive left it, so that it need not be read again
// while nobody else changes it.
type known struct {
	inode uint64
	size  int64
	mtime time.Time
	macs  [][]byte
}

// testimony is the content of the witness.
type testimony struct {
	// File is the inode of the receipts' file.
	File uint64       `json:"file"`
	Last receipt.Head `json:"last"`
	// Next is the end that an append is about to reach.
	Next *receipt.Head `json:"next,omitempty"`
}

// Open names the archive of one installation in two folders. The key has to be the one
// that all its receipts were made with.
func Open(folder, witnessFolder, installation string, key []byte) (*Archive, error) {
	if err := receipt.CheckKey(key); err != nil {
		return nil, err
	}
	return &Archive{
		file: filepath.Join(folder, "receipts.jsonl"), witness: filepath.Join(witnessFolder, "last-receipt.json"),
		installation: installation, key: bytes.Clone(key), turn: make(chan struct{}, 1), sync: (*os.File).Sync,
	}, nil
}

// Create makes an empty archive. One that was not finished is finished: it has no witness
// and no receipt yet.
func Create(folder, witnessFolder, installation string, key []byte) (*Archive, error) {
	a, err := Open(folder, witnessFolder, installation, key)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(a.file, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("%s: %w", a.file, err)
	}
	if _, err := os.Lstat(a.witness); !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", a.witness, errors.Join(err, os.ErrExist))
	}
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() != 0 {
		return nil, fmt.Errorf("%s: %w", a.file, os.ErrExist)
	}
	if err := errors.Join(a.sync(f), syncFolder(folder)); err != nil {
		return nil, err
	}
	return a, a.testify(testimony{File: inode(st)})
}

// Head implements receipt.Archive.
func (a *Archive) Head(ctx context.Context) (h receipt.Head, err error) {
	err = a.Hold(ctx, func(held receipt.Archive) error { h, err = held.Head(ctx); return err })
	return h, err
}

// After implements receipt.Archive.
func (a *Archive) After(ctx context.Context, number int64) (rs []receipt.Receipt, err error) {
	err = a.Hold(ctx, func(held receipt.Archive) error { rs, err = held.After(ctx, number); return err })
	return rs, err
}

// Append implements receipt.Archive.
func (a *Archive) Append(ctx context.Context, rs []receipt.Receipt) error {
	return a.Hold(ctx, func(held receipt.Archive) error { return held.Append(ctx, rs) })
}

// Hold runs fn while nobody else, in this process or another, can use the archive. fn uses
// only the archive that it is given.
func (a *Archive) Hold(ctx context.Context, fn func(receipt.Archive) error) error {
	select {
	case a.turn <- struct{}{}:
		defer func() { <-a.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	f, err := os.OpenFile(a.file, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lock(ctx, f); err != nil {
		return err
	}
	h := &held{a: a, f: f}
	if err := h.load(); err != nil {
		return err
	}
	return fn(h)
}

func lock(ctx context.Context, f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil || !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// held is an archive under its lock.
type held struct {
	a *Archive
	f *os.File
	known
}

// load reads the archive and compares it with its witness. When an append was stopped, it
// ends it: what was written whole stays.
func (h *held) load() error {
	st, err := h.f.Stat()
	if err != nil {
		return err
	}
	h.known = h.a.known
	if h.inode != inode(st) || h.size != st.Size() || !h.mtime.Equal(st.ModTime()) {
		h.known = known{inode: inode(st)}
		if err := h.read(func(r receipt.Receipt, line int) {
			h.macs = append(h.macs, r.MAC)
			h.size += int64(line)
		}); err != nil {
			return err
		}
	}
	body, err := os.ReadFile(h.a.witness)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotCurrent, err)
	}
	var w testimony
	if err := json.Unmarshal(body, &w); err != nil {
		return fmt.Errorf("%w: the witness cannot be read: %w", ErrNotCurrent, err)
	}
	if w.File != h.inode {
		return fmt.Errorf("%w: the file is not the one that its witness knows, and a copy proves nothing", ErrNotCurrent)
	}
	end := int64(len(h.macs))
	if w.Last.Number < 0 || end < w.Last.Number || !h.head(w.Last.Number).Equal(w.Last) {
		return fmt.Errorf("%w: it ends at %d, and its witness saw another number %d", ErrNotCurrent, end, w.Last.Number)
	}
	if w.Next == nil {
		if end > w.Last.Number || h.size < st.Size() {
			return fmt.Errorf("%w: it goes on behind number %d, the last one that its witness saw", ErrNotCurrent, w.Last.Number)
		}
		return h.remember()
	}
	if end > w.Next.Number || end == w.Next.Number && !h.head(end).Equal(*w.Next) {
		return fmt.Errorf("%w: its witness expected another number %d", ErrNotCurrent, w.Next.Number)
	}
	// The lines may be in memory only, so they go to the disk before the witness says so.
	if err := errors.Join(h.f.Truncate(h.size), h.a.sync(h.f)); err != nil {
		return err
	}
	return h.settle()
}

func (h *held) head(number int64) receipt.Head {
	if number < 1 {
		return receipt.Head{}
	}
	return receipt.Head{Number: number, MAC: h.macs[number-1]}
}

func (h *held) last() receipt.Head { return h.head(int64(len(h.macs))) }

// settle tells the witness that the file is on the disk as it is.
func (h *held) settle() error {
	if err := h.a.testify(testimony{File: h.inode, Last: h.last()}); err != nil {
		return err
	}
	return h.remember()
}

func (h *held) remember() error {
	st, err := h.f.Stat()
	if err != nil {
		return err
	}
	h.mtime = st.ModTime()
	h.a.known = h.known
	return nil
}

// read gives fn each receipt with the length of its line, once it knows that it is whole
// and in its place. The rest behind the last whole line is left out.
func (h *held) read(fn func(r receipt.Receipt, line int)) error {
	if _, err := h.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	var end receipt.Head
	for lines := bufio.NewReader(h.f); ; {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var r receipt.Receipt
		if err := json.Unmarshal(line, &r); err != nil {
			return fmt.Errorf("%w: after number %d: %w", receipt.ErrBroken, end.Number, err)
		}
		if end, err = receipt.Check(h.a.key, h.a.installation, end, []receipt.Receipt{r}); err != nil {
			return err
		}
		fn(r, len(line))
	}
}

func (h *held) Head(context.Context) (receipt.Head, error) { return h.last(), nil }

func (h *held) After(_ context.Context, number int64) ([]receipt.Receipt, error) {
	if number < 0 || number > h.last().Number {
		return nil, fmt.Errorf("%w: it ends at %d", ErrNotCurrent, h.last().Number)
	}
	var rs []receipt.Receipt
	err := h.read(func(r receipt.Receipt, _ int) {
		if r.Number > number {
			rs = append(rs, r)
		}
	})
	return rs, err
}

func (h *held) Append(_ context.Context, rs []receipt.Receipt) error {
	if len(rs) == 0 {
		return nil
	}
	before := receipt.Head{Number: rs[0].Number - 1, MAC: rs[0].Before}
	if _, err := receipt.Check(h.a.key, h.a.installation, before, rs); err != nil {
		return err
	}
	for len(rs) > 0 && rs[0].Number <= h.last().Number {
		if rs[0].Number < 1 || !h.head(rs[0].Number).Equal(rs[0].Head()) {
			return fmt.Errorf("%w: the archive has another number %d", receipt.ErrBroken, rs[0].Number)
		}
		rs = rs[1:]
	}
	if len(rs) == 0 {
		return nil // load has seen them on the disk
	}
	if !rs[0].Follows(h.last()) {
		return fmt.Errorf("%w: the archive ends at %d, and %d does not follow it", receipt.ErrBroken, h.last().Number, rs[0].Number)
	}
	var lines bytes.Buffer
	for _, r := range rs {
		if err := json.NewEncoder(&lines).Encode(r); err != nil {
			return err
		}
	}
	next := rs[len(rs)-1].Head()
	if err := h.a.testify(testimony{File: h.inode, Last: h.last(), Next: &next}); err != nil {
		return err
	}
	_, err := h.f.WriteAt(lines.Bytes(), h.size)
	if err := errors.Join(err, h.a.sync(h.f)); err != nil {
		return err
	}
	for _, r := range rs {
		h.macs = append(h.macs, r.MAC)
	}
	h.size += int64(lines.Len())
	return h.settle()
}

// testify writes the witness, whole or not at all.
func (a *Archive) testify(w testimony) error {
	body, err := json.Marshal(w)
	if err != nil {
		return err
	}
	folder := filepath.Dir(a.witness)
	f, err := os.CreateTemp(folder, ".last-receipt-*")
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), a.witness)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return syncFolder(folder)
}

func inode(st os.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return s.Ino
	}
	return 0
}

func syncFolder(folder string) error {
	d, err := os.Open(folder)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
