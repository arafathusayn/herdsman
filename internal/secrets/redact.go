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
	inJSON  []bool // the needles that a JSON string can hold as they are
	longest int
	json    bool // for JSON text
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
				r.inJSON = append(r.inJSON, json.Valid([]byte(`"`+string(flat)+`"`)))
				r.longest = max(r.longest, len(flat))
			}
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
	j := *r
	j.json = true
	return &j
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
	var marks []byte
	if r.json {
		l := lexer{unit: -1}
		marks = l.mark(b, nil)
		l.endBare(b, marks)
	}
	t := r.read(b, marks, -1, carried{})
	return t.replace(r.spans(t), len(b))
}

type span struct{ from, to int }

// view is text as one reader gets it, such as a terminal, which does not show
// escape sequences and line ends; origin maps each byte back. The first bytes,
// carried of them, came before the source and are hidden already. pending is
// where the first unfinished escape starts, or -1, and settled is how much of
// text comes before it. Bytes after that point may yet turn out to be part of
// the escape. origin is nil when the text is the bytes themselves, index for
// index: plain text, with nothing to take out.
type view struct {
	text    []byte
	origin  []int
	carried int
	pending int
	settled int
}

// at is the source offset of the view's byte i; what was carried is before all
// of it.
func (v view) at(i int) int {
	if i -= v.carried; i < 0 || v.origin == nil {
		return max(i, 0)
	}
	return v.origin[i]
}

// before is the last n bytes of the view that come before the source's end.
func (v view) before(end, n int) []byte {
	i := len(v.text)
	for i > 0 && v.at(i-1) >= end {
		i--
	}
	return bytes.Clone(v.text[max(0, i-n):i])
}

// asIs is the view that is b itself.
func asIs(before, b []byte) view {
	v := view{text: b, carried: len(before), pending: -1}
	if len(before) > 0 {
		v.text = slices.Concat(before, b)
	}
	v.settled = len(v.text)
	return v
}

func scan(before, b []byte) view {
	if plainText(b) {
		return asIs(before, b)
	}
	v := view{text: make([]byte, 0, len(before)+len(b)), origin: make([]int, 0, len(b)), carried: len(before), pending: -1}
	v.text = append(v.text, before...)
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

// carried is the end of what each view showed before the source, all of it
// hidden: a secret may begin there.
type carried [3][]byte

// text is a part of a stream, ready to be searched.
type text struct {
	b, marks []byte // marks are set for JSON only
	unit     int    // where an unfinished unit of JSON starts, or -1
	views    []view
}

// read prepares b. A secret shows to a terminal, in the bytes themselves, as
// inside an escape sequence such as a window title, or to a reader of JSON.
func (r *Redactor) read(b, marks []byte, unit int, before carried) text {
	t := text{b, marks, unit, []view{scan(before[0], b), asIs(before[1], b)}}
	if r.json {
		t.views = append(t.views, decode(before[2], b, marks, false))
	}
	return t
}

// spans finds every secret in t, in order. extra are further parts to hide.
func (r *Redactor) spans(t text, extra ...span) []span {
	found := extra
	for i, v := range t.views {
		if i == 1 && t.views[0].origin == nil && v.carried == 0 {
			continue // the first view is the bytes too
		}
		for n, needle := range r.needles {
			for at := max(0, v.carried-len(needle)+1); ; at++ {
				next := bytes.Index(v.text[at:], needle)
				if next < 0 {
					break
				}
				at += next
				s := span{v.at(at), v.at(at+len(needle)-1) + 1}
				if r.json && i < 2 && !r.inJSON[n] && !hasOther(t.marks[s.from:s.to]) {
					continue // its quote or backslash belongs to the JSON
				}
				found = append(found, s)
			}
		}
	}
	for i, s := range found {
		found[i] = span{t.start(s.from), t.next(s.to)}
	}
	return merge(found)
}

// start is where the unit that holds byte i starts.
func (t text) start(i int) int {
	for t.marks != nil && i < len(t.b) && t.marks[i]&starts == 0 {
		i--
	}
	return i
}

// next is the first start of a unit from byte i on.
func (t text) next(i int) int {
	for t.marks != nil && i < len(t.b) && t.marks[i]&starts == 0 {
		i++
	}
	return i
}

// replace returns the first end bytes with each span, in order, hidden.
func (t text) replace(spans []span, end int) []byte {
	if len(spans) == 0 || spans[0].from >= end {
		return t.b[:end]
	}
	var out bytes.Buffer
	at := 0
	for _, s := range spans {
		s.to = min(s.to, end)
		if s.from >= end {
			break
		}
		out.Write(t.b[at:s.from])
		if t.marks == nil {
			out.WriteString(Marker)
		} else {
			hideJSON(&out, t.b[s.from:s.to], t.marks[s.from:s.to])
		}
		at = s.to
	}
	out.Write(t.b[at:end])
	return out.Bytes()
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

// holdFrom is where the part of t that later bytes could still turn into a
// secret begins. A secret that another one may begin in is held whole.
func (r *Redactor) holdFrom(t text, spans []span) int {
	cut := t.finished()
	for _, v := range t.views {
		if l := r.partial(v.text[:v.settled]); l > 0 {
			cut = min(cut, v.at(v.settled-l))
		}
	}
	cut = t.start(cut)
	for _, s := range spans {
		if cut > s.from && cut < s.to {
			return s.from
		}
	}
	return cut
}

// finished is the end of t without an unfinished escape or unit.
func (t text) finished() int {
	end := len(t.b)
	for _, v := range t.views {
		if v.pending >= 0 {
			end = min(end, v.pending)
		}
	}
	if t.unit >= 0 {
		end = min(end, t.unit)
	}
	return t.start(end)
}

// tails are the ends of t that start a secret and were cut off, also inside an
// escape that was cut off. What such an escape goes on with is not known, so
// before one the shortest start counts.
func (r *Redactor) tails(t text) []span {
	var found []span
	for _, v := range t.views {
		if l := r.partial(v.text[:v.settled]); l >= truncatedMin || l > 0 && v.pending >= 0 {
			found = append(found, span{v.at(v.settled - l), len(t.b)})
		}
		if l := r.partial(v.text); l >= truncatedMin {
			found = append(found, span{v.at(len(v.text) - l), len(t.b)})
		}
	}
	return found
}

// Writer redacts a stream. A secret may be split across writes, so the end of
// the data is held back while it could still become one. Close releases it.
type Writer struct {
	mu     sync.Mutex
	r      *Redactor
	to     io.Writer
	buf    []byte
	limit  int // the most bytes to hold back
	before carried
	lex    lexer  // for JSON: how far it was read
	marks  []byte // and what each byte of buf is
	closed bool
}

// Writer returns a stream that redacts into w.
func (r *Redactor) Writer(w io.Writer) *Writer {
	out := &Writer{r: r, to: w, lex: lexer{unit: -1}}
	if r != nil {
		out.limit = 2 * (escapeLimit + r.longest)
	}
	return out
}

// Under is the stream w redacts into. It is only for a program that needs the
// terminal itself; what is written there is not redacted.
func (w *Writer) Under() io.Writer { return w.to }

// Write takes all of p unless the destination fails.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if !w.r.Active() {
		return w.to.Write(p)
	}
	if !w.r.json && len(w.buf) == 0 && len(w.before[1]) == 0 && plainText(p) && !w.r.any(p) && w.r.partial(p) == 0 {
		// Nothing held, nothing to map and nothing that could start a
		// secret: the bytes go on as they are.
		if _, err := w.to.Write(p); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	if w.r.json {
		w.marks = w.lex.mark(w.buf, w.marks)
	}
	t := w.r.read(w.buf, w.marks, w.lex.unit, w.before)
	spans := w.r.spans(t)
	cut := w.r.holdFrom(t, spans)
	if end := t.finished(); len(w.buf)-cut > w.limit && end > cut {
		// Too much to hold: it is hidden, secret or not, and only what it
		// ends with is kept, to know the rest of a secret by.
		if w.r.json {
			t.views[2] = decode(w.before[2], w.buf, w.marks, true)
		}
		for i, v := range t.views {
			w.before[i] = v.before(end, w.r.longest-1)
		}
		spans = merge(append(spans, span{cut, end}))
		cut = end
	} else if cut > 0 {
		w.before = carried{}
	}
	if cut == 0 {
		return len(p), nil
	}
	_, err := w.to.Write(t.replace(spans, cut))
	w.buf = bytes.Clone(w.buf[cut:])
	if w.r.json {
		w.marks = bytes.Clone(w.marks[cut:])
	}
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
	w.lex.endBare(w.buf, w.marks)
	t := w.r.read(w.buf, w.marks, -1, w.before)
	out := t.replace(w.r.spans(t, w.r.tails(t)...), len(w.buf))
	w.buf, w.marks = nil, nil
	_, err := w.to.Write(out)
	return err
}

// exitWait is how long CloseForExit waits for a reader.
const exitWait = time.Second

// CloseForExit closes the redacting streams among outputs, for a process that
// a signal is about to end: what they hold back would be lost. drain, if any,
// waits for what is still on its way to one of them. A reader that takes
// nothing holds the exit up for a second at most, all in all.
func CloseForExit(drain func(io.Writer), outputs ...io.Writer) {
	var closing sync.WaitGroup
	for _, output := range outputs {
		if w, ok := output.(*Writer); ok {
			closing.Go(func() {
				if drain != nil {
					drain(w)
				}
				_ = w.Close()
			})
		}
	}
	done := make(chan struct{})
	go func() { closing.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(exitWait):
	}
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
