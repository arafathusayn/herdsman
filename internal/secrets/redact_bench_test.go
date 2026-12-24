package secrets

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrpin"
)

// benchSecret is a fake value, not a key. It is long enough to be matched
// whole and carried in several forms; its 32-byte length and 's' first byte
// keep the benchmark comparable with the earlier runs.
const benchSecret = "stub-bench-value-not-a-real-key0"

// benchStateBody is a JSON state response of about n bytes, one line as
// json.Marshal writes it, with many short pane texts and the secret at the
// end: the bytes the response writer redacts for a state event of /api/stream.
func benchStateBody(n int, secret string) []byte {
	const field = `{"pane_id":"w1:p1","status":"working","text":"running the route checks"},`
	var b strings.Builder
	b.Grow(n + 128)
	b.WriteString(`{"herdr":{"version":"` + herdrpin.Version() + `"},"snapshot":{"panes":[`)
	for b.Len()+len(field)+len(secret)+64 < n {
		b.WriteString(field)
	}
	b.WriteString(`{"pane_id":"w1:p2","status":"idle","text":"`)
	b.WriteString(secret)
	b.WriteString(`"}]},"routes":[],"error":""}`)
	return []byte(b.String())
}

// benchPanesBody is about n bytes of ANSI pane text with no secret: an SGR
// color on every line and a cursor move after it, as a read with
// format=ansi returns before the pane handler redacts it.
func benchPanesBody(n int) []byte {
	const line = "\x1b[32magent line of output\x1b[0m\r\n\x1b[1;1H"
	var b strings.Builder
	b.Grow(n + len(line))
	for b.Len() < n {
		b.WriteString(line)
	}
	return []byte(b.String())
}

// The response writer redacts a state body with one Writer per response; the
// body is one line of JSON with the secret at its end, as a state event is.
func BenchmarkRedactStateBody(b *testing.B) {
	body := benchStateBody(109<<10, benchSecret)
	r := NewRedactor(benchSecret).JSON()
	var out bytes.Buffer
	w := r.Writer(&out)
	if _, err := w.Write(body); err != nil {
		b.Fatal(err)
	}
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte(benchSecret)) {
		b.Fatal("the redacted state body still carries the benchmark secret")
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		w := r.Writer(io.Discard)
		if _, err := w.Write(body); err != nil {
			b.Fatal(err)
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

// The pane handler redacts a read with String; this is 102 KiB of colored
// ANSI text that holds no secret, so only the scan runs.
func BenchmarkRedactPaneNoSecret(b *testing.B) {
	text := string(benchPanesBody(102 << 10))
	r := NewRedactor(benchSecret)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if got := r.String(text); len(got) != len(text) {
			b.Fatalf("redacted %d bytes of %d, want the text unchanged", len(got), len(text))
		}
	}
}

// A clean single-line body with no secret and no possible start of one goes
// straight to the destination: this is the shape of a small JSON answer that
// carries no secret at all.
func BenchmarkWriterCleanLine(b *testing.B) {
	line := []byte(strings.Repeat("a fairly plain line with no secret in it ", 700)[:25<<10])
	r := NewRedactor(benchSecret)
	var out bytes.Buffer
	w := r.Writer(&out)
	if _, err := w.Write(line); err != nil {
		b.Fatal(err)
	}
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), line) {
		b.Fatal("a clean line changed on its way through the writer")
	}
	b.SetBytes(int64(len(line)))
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		w := r.Writer(io.Discard)
		if _, err := w.Write(line); err != nil {
			b.Fatal(err)
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
