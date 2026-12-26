package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"
)

// Marker replaces a secret.
const Marker = "<redacted>"

// escapeLimit is how far an escape sequence is looked for. Past it the bytes
// count as text, so a stream cannot make a Writer hold data without limit.
const escapeLimit = 4096

// truncatedMin is how much of a secret's beginning, left at the end of a
// stream, is hidden. Below it the tail is far more likely to be ordinary text.
const truncatedMin = 4

// Redactor replaces known secrets in text. It is immutable and a nil Redactor
// changes nothing.
type Redactor struct {
	needles [][]byte
	longest int
	json    *Redactor
	plain   *Redactor // set on the JSON redactor only: the one it was made from
}

// NewRedactor prepares the secrets in the forms text commonly carries them.
func NewRedactor(secrets ...string) *Redactor {
	r := &Redactor{}
	for _, s := range secrets {
		if len(flatten(s)) == 0 {
			continue
		}
		for _, form := range forms(s) {
			flat := flatten(form)
			if len(flat) > 0 && !slices.ContainsFunc(r.needles, func(n []byte) bool { return bytes.Equal(n, flat) }) {
				r.needles = append(r.needles, flat)
				r.longest = max(r.longest, len(flat))
			}
		}
	}
	r.json = &Redactor{plain: r}
	for _, n := range r.needles {
		if json.Valid([]byte(`"` + string(n) + `"`)) {
			r.json.needles = append(r.json.needles, n)
			r.json.longest = max(r.json.longest, len(n))
		}
	}
	return r
}

// JSON is a redactor for text known to be JSON. A secret's raw form may hold a
// quote, which in JSON text could only be a delimiter, so forms that cannot
// occur inside a JSON string are looked for only in what a string says. JSON
// stays JSON: a number or a word that holds a secret becomes the string
// "<redacted>", and the punctuation between the values is never replaced.
// Other text is redacted as String does it.
func (r *Redactor) JSON() *Redactor {
	if r == nil {
		return nil
	}
	return r.json
}

// flatten drops control characters: a terminal may break a value anywhere and
// a program may interleave them, so they carry no meaning for matching.
func flatten(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := range len(s) {
		if !isControl(s[i]) {
			out = append(out, s[i])
		}
	}
	return out
}

func isControl(c byte) bool { return c < 0x20 || c == 0x7f }

func forms(s string) []string {
	var html, plain bytes.Buffer
	_ = json.NewEncoder(&html).Encode(s)
	e := json.NewEncoder(&plain)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	return []string{
		s,
		unquote(html.Bytes()),
		unquote(plain.Bytes()),
		url.QueryEscape(s),
		url.PathEscape(s),
		base64.StdEncoding.EncodeToString([]byte(s)),
		base64.URLEncoding.EncodeToString([]byte(s)),
	}
}

// unquote removes the encoder's newline and exactly its two enclosing quotes;
// any quote next to them belongs to the value.
func unquote(encoded []byte) string {
	return string(encoded[1 : len(bytes.TrimSuffix(encoded, []byte("\n")))-1])
}

// Active says whether there is anything to replace.
func (r *Redactor) Active() bool { return r != nil && len(r.needles) > 0 }

// String returns s with every secret replaced.
func (r *Redactor) String(s string) string {
	if !r.Active() {
		return s
	}
	return string(r.bytes([]byte(s)))
}

func (r *Redactor) bytes(b []byte) []byte {
	if r.plain != nil {
		return r.jsonBytes(b)
	}
	spans := r.spans(b, scan(b))
	if len(spans) == 0 {
		// No secret: the bytes are already the answer.
		return b
	}
	return replace(b, spans)
}

// upTo leaves out the spans that start at end or later.
func upTo(spans []span, end int) []span {
	i := slices.IndexFunc(spans, func(s span) bool { return s.from >= end })
	if i < 0 {
		return spans
	}
	return spans[:i]
}

// replace returns b with each span, in order, as the marker.
func replace(b []byte, spans []span) []byte {
	var out bytes.Buffer
	at := 0
	for _, s := range spans {
		out.Write(b[at:s.from])
		out.WriteString(Marker)
		at = s.to
	}
	out.Write(b[at:])
	return out.Bytes()
}

type span struct{ from, to int }

// view is text with its escape sequences and line ends taken out; origin maps
// each byte back. pending is where the first unfinished escape starts, or -1,
// and settled is how much of text comes before it. Bytes after that point may
// yet turn out to be part of the escape. origin is nil when the text is the
// bytes themselves, index for index: plain text, with nothing to take out.
type view struct {
	text    []byte
	origin  []int
	pending int
	settled int
}

// at is the source offset of the view's byte i.
func (v view) at(i int) int {
	if v.origin == nil {
		return i
	}
	return v.origin[i]
}

func scan(b []byte) view {
	if plainText(b) {
		return view{text: b, pending: -1, settled: len(b)}
	}
	v := view{text: make([]byte, 0, len(b)), origin: make([]int, 0, len(b)), pending: -1}
	for i := 0; i < len(b); {
		switch c := b[i]; {
		case c == 0x1b:
			n := escapeLen(b[i:])
			if n == 0 {
				if len(b)-i < escapeLimit && v.pending < 0 {
					v.pending, v.settled = i, len(v.text)
				}
				n = 1
			}
			i += n
		case isControl(c):
			i++
		default:
			v.text = append(v.text, c)
			v.origin = append(v.origin, i)
			i++
		}
	}
	if v.pending < 0 {
		v.settled = len(v.text)
	}
	return v
}

// plainText says whether b holds no byte a scan would take out: no escape
// and no control character, so the view needs no per-byte map.
func plainText(b []byte) bool {
	for i := range b {
		if b[i] == 0x1b || isControl(b[i]) {
			return false
		}
	}
	return true
}

// escapeLen measures the terminal escape at the start of b, 0 when it is not
// finished within the limit.
func escapeLen(b []byte) int {
	if len(b) < 2 {
		return 0
	}
	limit := min(len(b), escapeLimit)
	switch b[1] {
	case '[':
		for i := 2; i < limit; i++ {
			if b[i] >= 0x40 && b[i] <= 0x7e {
				return i + 1
			}
		}
		return 0
	case ']', 'P', 'X', '^', '_':
		for i := 2; i < limit; i++ {
			if b[i] == 0x07 {
				return i + 1
			}
			if b[i] == 0x1b && i+1 < limit && b[i+1] == '\\' {
				return i + 2
			}
		}
		return 0
	}
	// Any number of intermediate bytes, then one final byte, as in ESC ( B.
	for i := 1; i < limit; i++ {
		switch c := b[i]; {
		case c >= 0x20 && c <= 0x2f:
		case c >= 0x30 && c <= 0x7e:
			return i + 1
		default:
			return 1
		}
	}
	return 0
}

// spans finds every secret in b, in order.
func (r *Redactor) spans(b []byte, v view) []span { return merge(r.found(b, v)) }

// found finds every secret, both through the view and in the raw bytes, which
// is where a value inside an escape sequence such as a window title shows.
func (r *Redactor) found(b []byte, v view) []span {
	return append(r.inView(v), r.inView(view{text: b})...)
}

func (r *Redactor) inView(v view) []span {
	var found []span
	for _, n := range r.needles {
		for at := 0; ; {
			i := bytes.Index(v.text[at:], n)
			if i < 0 {
				break
			}
			start := at + i
			found = append(found, span{v.at(start), v.at(start+len(n)-1) + 1})
			at = start + 1
		}
	}
	return found
}

// merge sorts spans and joins those that touch.
func merge(found []span) []span {
	slices.SortFunc(found, func(a, c span) int { return a.from - c.from })
	var merged []span
	for _, s := range found {
		if last := len(merged) - 1; last >= 0 && s.from <= merged[last].to {
			merged[last].to = max(merged[last].to, s.to)
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

// any says whether b holds a secret whole.
func (r *Redactor) any(b []byte) bool {
	return slices.ContainsFunc(r.needles, func(n []byte) bool { return bytes.Contains(b, n) })
}

// partial is the length of the longest end of text that starts some secret
// without completing it.
func (r *Redactor) partial(text []byte) int {
	for l := min(r.longest-1, len(text)); l > 0; l-- {
		tail := text[len(text)-l:]
		if slices.ContainsFunc(r.needles, func(n []byte) bool { return len(n) > l && bytes.HasPrefix(n, tail) }) {
			return l
		}
	}
	return 0
}

// holdFrom is where the part of b that later bytes could still turn into a
// secret begins: spans are the secrets found in b through v.
func (r *Redactor) holdFrom(b []byte, v view, spans []span) int {
	cut := len(b)
	if l := r.partial(v.text[:v.settled]); l > 0 {
		cut = v.at(v.settled - l)
	}
	if v.pending >= 0 {
		cut = min(cut, v.pending)
	}
	return r.beforeSpan(cut, spans, -1)
}

// beforeSpan moves a cut that falls inside a secret to its start: another one
// that begins in it may go on in later bytes. Where secrets follow each other
// without end the cut goes behind them instead, unless an unfinished unit
// starts before that.
func (r *Redactor) beforeSpan(cut int, spans []span, unit int) int {
	for _, s := range spans {
		if cut <= s.from || cut >= s.to {
			continue
		}
		if s.to-s.from > r.longest+escapeLimit && (unit < 0 || s.to <= unit) {
			return s.to
		}
		return s.from
	}
	return cut
}

// Writer redacts a stream. A secret may be split across writes, so the end of
// the data is held back while it could still become one. Close releases it.
type Writer struct {
	mu  sync.Mutex
	r   *Redactor
	to  io.Writer
	buf []byte
	// For JSON: how far it was read, and what each byte of buf is.
	lex    lexer
	marks  []byte
	closed bool
}

// Writer returns a stream that redacts into w.
func (r *Redactor) Writer(w io.Writer) *Writer { return &Writer{r: r, to: w, lex: lexer{unit: -1}} }

// Under is the stream w redacts into. It is only for a program that needs the
// terminal itself; what is written there is not redacted.
func (w *Writer) Under() io.Writer { return w.to }

// Write takes all of p unless the destination fails.
//
// It scans the whole buffer once: the spans are computed there and passed
// to holdFrom, which finds where it can stop from them. The work that
// dominated a response, mapping every byte back through the escapes, is
// done once.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if !w.r.Active() {
		return w.to.Write(p)
	}
	if w.r.plain != nil {
		return w.writeJSON(p)
	}
	if len(w.buf) == 0 && plainText(p) && !w.r.any(p) && w.r.partial(p) == 0 {
		// Nothing held, nothing to map and nothing that could start a
		// secret: the bytes go on as they are.
		if _, err := w.to.Write(p); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	v := scan(w.buf)
	spans := w.r.spans(w.buf, v)
	cut := w.r.holdFrom(w.buf, v, spans)
	if cut == 0 {
		return len(p), nil
	}
	// Only the spans that end by the cut are served: a secret the cut falls
	// inside stays in the buffer whole for the next write.
	_, err := w.to.Write(replace(w.buf[:cut], upTo(spans, cut)))
	w.buf = append(w.buf[:0], w.buf[cut:]...)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *Writer) writeJSON(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	w.marks = w.lex.mark(w.buf, w.marks)
	t := newJSONText(w.buf, w.marks)
	spans := w.r.jsonSpans(t)
	cut := w.r.jsonHold(t, spans, w.lex.unit)
	if cut == 0 {
		return len(p), nil
	}
	_, err := w.to.Write(replaceJSON(w.buf[:cut], w.marks[:cut], upTo(spans, cut)))
	w.buf = append(w.buf[:0], w.buf[cut:]...)
	w.marks = append(w.marks[:0], w.marks[cut:]...)
	if w.lex.unit >= 0 {
		w.lex.unit -= cut
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close releases what is held. A long enough start of a secret, cut off by
// the end of the stream, is replaced rather than shown. Nothing can be written
// after it: that could be the rest of the secret.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if len(w.buf) == 0 {
		return nil
	}
	var out []byte
	switch {
	case w.r.plain != nil:
		w.lex.endBare(w.buf, w.marks)
		t := newJSONText(w.buf, w.marks)
		out = replaceJSON(w.buf, w.marks, w.r.jsonSpans(t, w.r.tails(t)...))
	case w.r.partial(settledText(w.buf)) >= truncatedMin:
		out = []byte(Marker)
	default:
		out = w.r.bytes(w.buf)
	}
	w.buf, w.marks = nil, nil
	_, err := w.to.Write(out)
	return err
}

// exitWait is how long CloseForExit waits for a reader.
const exitWait = time.Second

// CloseForExit closes the redacting streams among outputs, for a process that
// a signal is about to end: what they hold back would be lost. A reader that
// takes nothing holds the exit up for a second at most.
func CloseForExit(outputs ...io.Writer) {
	var closing sync.WaitGroup
	for _, output := range outputs {
		if w, ok := output.(*Writer); ok {
			closing.Go(func() { _ = w.Close() })
		}
	}
	done := make(chan struct{})
	go func() { closing.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(exitWait):
	}
}

func settledText(b []byte) []byte {
	v := scan(b)
	return v.text[:v.settled]
}

// PerCall redacts each write on its own, for a destination such as a logger
// that sends one whole line per call and must not have its end delayed.
func (r *Redactor) PerCall(w io.Writer) io.Writer {
	if !r.Active() {
		return w
	}
	return perCall{r, w}
}

type perCall struct {
	r  *Redactor
	to io.Writer
}

func (p perCall) Write(b []byte) (int, error) {
	if _, err := p.to.Write(p.r.bytes(b)); err != nil {
		return 0, err
	}
	return len(b), nil
}
