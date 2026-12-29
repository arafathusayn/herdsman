package sealed

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"testing"
	"testing/iotest"
)

var key = bytes.Repeat([]byte{5}, KeySize)

func text(n int) []byte {
	b := make([]byte, n)
	r := rand.New(rand.NewPCG(1, uint64(n)))
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func seal(t *testing.T, plain []byte, piece int) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out, key)
	if err != nil {
		t.Fatal(err)
	}
	for p := plain; len(p) > 0; {
		n := min(piece, len(p))
		if m, err := w.Write(p[:n]); err != nil || m != n {
			t.Fatal(m, err)
		}
		p = p[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte{1}); err == nil {
		t.Fatal("a write after the end")
	}
	return out.Bytes()
}

func open(sealed []byte, k []byte) ([]byte, error) {
	r, err := NewReader(bytes.NewReader(sealed), k)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestWhatIsSealedComesBack(t *testing.T) {
	for _, size := range []int{0, 1, chunk - 1, chunk, chunk + 1, 3 * chunk, 3*chunk + 17} {
		plain := text(size)
		for _, piece := range []int{1000, chunk, 1 << 20} {
			sealed := seal(t, plain, piece)
			if got, err := open(sealed, key); err != nil || !bytes.Equal(got, plain) {
				t.Errorf("%d bytes in pieces of %d: %d back, %v", size, piece, len(got), err)
			}
			if size > 100 && bytes.Contains(sealed, plain[:100]) {
				t.Error("the text can be read")
			}
		}
	}
	r, err := NewReader(iotest.OneByteReader(bytes.NewReader(seal(t, text(chunk+5), 999))), key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(iotest.OneByteReader(r)); err != nil || !bytes.Equal(got, text(chunk+5)) {
		t.Errorf("byte by byte: %v", err)
	}
	if bytes.Equal(seal(t, text(9), 9), seal(t, text(9), 9)) {
		t.Error("two streams use one key")
	}
}

func TestADamagedStreamIsRefused(t *testing.T) {
	const head, size = len(format) + saltSize, chunk + tagSize
	whole := seal(t, text(3*chunk+100), chunk)
	other := seal(t, text(3*chunk+100), chunk)
	part := func(i int) []byte { return whole[head+i*size : min(head+(i+1)*size, len(whole))] }
	join := func(parts ...[]byte) []byte { return bytes.Join(append([][]byte{whole[:head]}, parts...), nil) }
	for name, bad := range map[string][]byte{
		"empty":                            nil,
		"only its head":                    whole[:head],
		"cut in its head":                  whole[:head-1],
		"cut at a chunk":                   join(part(0), part(1), part(2)),
		"cut in a chunk":                   whole[:head+size+10],
		"the last byte cut":                whole[:len(whole)-1],
		"a chunk left out":                 join(part(0), part(2), part(3)),
		"two chunks changed":               join(part(1), part(0), part(2), part(3)),
		"a middle chunk of another stream": join(part(0), other[head+size:head+2*size], part(2), part(3)),
		"a chunk twice":                    join(part(0), part(0), part(1), part(2), part(3)),
		"the end twice":                    join(part(0), part(1), part(2), part(3), part(3)),
		"more behind the end":              append(bytes.Clone(whole), 0),
		"the start of another":             append(bytes.Clone(seal(t, text(9), 9)[:head]), whole[head:]...),
		"another format":                   append([]byte("H"), whole[1:]...),
	} {
		if _, err := open(bad, key); !errors.Is(err, ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for at := 0; at < len(whole); at += 4099 {
		bad := bytes.Clone(whole)
		bad[at] ^= 1
		if _, err := open(bad, key); !errors.Is(err, ErrBroken) {
			t.Errorf("byte %d changed: %v", at, err)
		}
	}
	if _, err := open(whole, bytes.Repeat([]byte{6}, KeySize)); !errors.Is(err, ErrBroken) {
		t.Errorf("another key: %v", err)
	}
	if _, err := open(whole, key[1:]); err == nil || errors.Is(err, ErrBroken) {
		t.Errorf("a short key: %v", err)
	}
	gone := errors.New("the disk is away")
	if r, err := NewReader(io.MultiReader(bytes.NewReader(whole[:head+9]), iotest.ErrReader(gone)), key); err != nil {
		t.Error(err)
	} else if _, err := io.ReadAll(r); !errors.Is(err, gone) {
		t.Errorf("a failing disk: %v", err)
	}
}

func TestAFailedWriteIsReported(t *testing.T) {
	var out bytes.Buffer
	w, err := NewWriter(&failing{to: &out, room: 200}, key)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Write(text(3 * chunk))
	if err == nil || w.Close() == nil {
		t.Errorf("%v", err)
	}
}

type failing struct {
	to   io.Writer
	room int
}

func (f *failing) Write(p []byte) (int, error) {
	if f.room -= len(p); f.room < 0 {
		return 0, errors.New("no room")
	}
	return f.to.Write(p)
}
