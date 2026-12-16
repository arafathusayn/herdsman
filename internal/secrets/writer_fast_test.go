package secrets

import (
	"bytes"
	"strings"
	"testing"
)

// escapeFreeText is a line of output with no escape and no control byte,
// which a scan can use as its own text.
const escapeFreeText = "2026-12-06T10:04:11Z INFO some ordinary line of output"

// A buffer with no escape and no control byte scans to itself: the view is
// the bytes, so no per-byte origin index is allocated.
func TestScanKeepsPlainTextAsItself(t *testing.T) {
	b := []byte(escapeFreeText)
	v := scan(b)
	if v.origin != nil || v.pending != -1 || v.settled != len(b) || !bytes.Equal(v.text, b) {
		t.Fatalf("plain scan = %+v", v)
	}
	mixed := []byte("a\x1b[32mb\x00c")
	v = scan(mixed)
	if v.origin == nil || string(v.text) != "abc" || len(v.origin) != 3 {
		t.Fatalf("escape scan = %+v", v)
	}
	// A line end is a control byte: a wrapped secret is still matched.
	wrapped := scan([]byte("ab\ncd"))
	if wrapped.origin == nil || string(wrapped.text) != "abcd" {
		t.Fatalf("wrapped scan = %+v", wrapped)
	}
}

// The single-scan Writer and the whole-string path agree byte for byte on
// escapes, splits, secrets at the edges and held-back tails.
func TestWriterMatchesStringOnEverySplit(t *testing.T) {
	r := NewRedactor(value)
	inputs := []string{
		escapeFreeText,
		escapeFreeText + "\n" + escapeFreeText,
		"before " + value + " after",
		value,
		value[:5] + "\x1b[1m" + value[5:] + "\x00 tail",
		"\x1b]0;" + value + "\x07 plain",
		"a" + strings.Repeat("b", 9000) + value + "c",
		"\x1b[32mgreen " + value + "\x1b[0m",
	}
	for _, in := range inputs {
		for _, parts := range [][]int{{len(in)}, {0, len(in)}, {1, len(in) - 1}, {len(in) / 2, len(in)}} {
			var buf bytes.Buffer
			w := r.Writer(&buf)
			at := 0
			for _, cut := range parts {
				cut = max(at, min(cut, len(in)))
				_, _ = w.Write([]byte(in[at:cut]))
				at = cut
			}
			_, _ = w.Write([]byte(in[at:]))
			_ = w.Close()
			if got, want := buf.String(), r.String(in); got != want {
				t.Fatalf("input %q split %v:\n got %q\nwant %q", in, parts, got, want)
			}
			if strings.Contains(buf.String(), value) {
				t.Fatalf("input %q leaked the secret as %q", in, buf.String())
			}
		}
	}
	// A stream that ends inside a secret prints its start: partial hides it.
	in := "key " + value[:8]
	var buf bytes.Buffer
	w := r.Writer(&buf)
	_, _ = w.Write([]byte(in))
	_ = w.Close()
	if got := buf.String(); got != "key "+Marker || strings.Contains(got, value[:8]) {
		t.Fatalf("truncated secret: %q", got)
	}
}

// A partial secret held across writes still comes out as one marker.
func TestWriterSingleScanKeepsTheHoldback(t *testing.T) {
	r := NewRedactor(value)
	var buf bytes.Buffer
	w := r.Writer(&buf)
	_, _ = w.Write([]byte("key " + value[:7]))
	if got := buf.String(); got != "key " {
		t.Fatalf("held before the partial secret: %q", got)
	}
	if strings.Contains(buf.String(), value[:7]) {
		t.Fatalf("a partial secret was released: %q", buf.String())
	}
	_, _ = w.Write([]byte(value[7:] + "\n"))
	_ = w.Close()
	if got := buf.String(); got != "key "+Marker+"\n" {
		t.Fatalf("got %q", got)
	}
}

// Clean plain text is passed on as it came, without building a copy, and a
// secret in a later write does not undo that.
func TestWriterPassesCleanTextUnchanged(t *testing.T) {
	r := NewRedactor(value)
	var out bytes.Buffer
	w := r.Writer(&out)
	in := []byte(strings.Repeat(escapeFreeText+"\n", 200))
	if _, err := w.Write(in); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if !bytes.Equal(out.Bytes(), in) {
		t.Fatalf("clean text changed: %d bytes in, %d out", len(in), out.Len())
	}
}
