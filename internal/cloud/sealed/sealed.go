// Package sealed encrypts a stream of any length, so that a reader notices when a part of
// it was changed, moved, left out or cut off.
//
// The stream begins with a line that names the format and a random salt. From both and the
// key comes a key of this stream alone. Then follow chunks of 64 KiB, each sealed with
// AES-256-GCM. The nonce of a chunk is its number and whether it is the last one.
package sealed

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// ErrBroken reports a stream that is not whole, or not for this key.
var ErrBroken = errors.New("the sealed data was changed or cut off, or the key is another one")

const (
	// KeySize is the size of a key.
	KeySize  = 32
	format   = "herdsman sealed stream 1\n"
	saltSize = 32
	chunk    = 64 << 10
	tagSize  = 16
)

// CheckKey refuses a key of a wrong size.
func CheckKey(key []byte) error {
	if len(key) != KeySize {
		return fmt.Errorf("the key has %d bytes, want %d", len(key), KeySize)
	}
	return nil
}

func aead(key, salt []byte) (cipher.AEAD, error) {
	if err := CheckKey(key); err != nil {
		return nil, err
	}
	own, err := hkdf.Key(sha256.New, key, salt, format, KeySize)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(own)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(number uint64, last bool) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[3:11], number)
	if last {
		n[11] = 1
	}
	return n
}

type writer struct {
	to     io.Writer
	aead   cipher.AEAD
	number uint64
	buf    []byte
	err    error
}

// NewWriter seals what is written to it. Only Close ends the stream: without it, a reader
// takes the stream for cut off.
func NewWriter(to io.Writer, key []byte) (io.WriteCloser, error) {
	salt := make([]byte, saltSize)
	_, _ = rand.Read(salt) // never fails
	a, err := aead(key, salt)
	if err != nil {
		return nil, err
	}
	if _, err := to.Write(append([]byte(format), salt...)); err != nil {
		return nil, err
	}
	return &writer{to: to, aead: a, buf: make([]byte, 0, chunk+tagSize)}, nil
}

func (w *writer) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 && w.err == nil {
		// A full chunk waits here until it is known not to be the last one.
		if len(w.buf) == chunk {
			w.seal(false)
			continue
		}
		part := p[:min(len(p), chunk-len(w.buf))]
		w.buf, p, n = append(w.buf, part...), p[len(part):], n+len(part)
	}
	return n, w.err
}

func (w *writer) Close() error {
	if w.err != nil {
		return w.err
	}
	w.seal(true)
	err := w.err
	if err == nil {
		w.err = errors.New("the sealed stream has ended")
	}
	return err
}

func (w *writer) seal(last bool) {
	_, w.err = w.to.Write(w.aead.Seal(w.buf[:0], nonce(w.number, last), w.buf, nil))
	w.buf = w.buf[:0]
	w.number++
}

type reader struct {
	from   io.Reader
	aead   cipher.AEAD
	number uint64
	// next is a chunk and the first byte behind it, which says that it is not the last.
	next, buf []byte
	open      []byte
	err       error
}

// NewReader opens what NewWriter sealed. It gives out only bytes that it has checked, but
// only io.EOF says that nothing is missing at the end.
func NewReader(from io.Reader, key []byte) (io.Reader, error) {
	head := make([]byte, len(format)+saltSize)
	if _, err := io.ReadFull(from, head); err != nil {
		return nil, brokenIfShort(err)
	}
	if !bytes.HasPrefix(head, []byte(format)) {
		return nil, ErrBroken
	}
	a, err := aead(key, head[len(format):])
	if err != nil {
		return nil, err
	}
	return &reader{from: from, aead: a, buf: make([]byte, chunk+tagSize+1)}, nil
}

func (r *reader) Read(p []byte) (int, error) {
	for len(r.open) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		r.err = r.fill()
	}
	n := copy(p, r.open)
	r.open = r.open[n:]
	return n, nil
}

// fill opens the next chunk. It returns io.EOF together with the last one.
func (r *reader) fill() error {
	kept := copy(r.buf, r.next)
	n, err := io.ReadFull(r.from, r.buf[kept:])
	n += kept
	last := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if err != nil && !last {
		return err
	}
	sealed, behind := r.buf[:n], []byte(nil)
	if !last {
		// The opened text takes the place of the chunk, and does not reach this byte.
		sealed, behind = r.buf[:n-1], r.buf[n-1:n]
	}
	r.open, err = r.aead.Open(sealed[:0], nonce(r.number, last), sealed, nil)
	if err != nil {
		r.open = nil
		return ErrBroken
	}
	r.number++
	r.next = behind
	if last {
		return io.EOF
	}
	return nil
}

func brokenIfShort(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrBroken
	}
	return err
}
