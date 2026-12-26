package secrets

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// What a byte of JSON text is. The mark of a byte also says whether a unit
// starts there: a character or an escape in a string, or a whole bare value.
// A secret is replaced by whole units, so the text around it stays JSON.
const (
	notJSON  byte = iota // from an error to the end of its line
	space                // between the values
	punct                // { } [ ] , : and the quotes
	inString             // between the quotes
	bare                 // a number, true, false or null
	starts   = 0x80
	kindMask = 0x7f
)

// What a lexer expects next.
const (
	atLine       byte = iota // a value, or the label that an event stream puts before it
	atValue                  // a value
	atFirstValue             // a value or ]
	atKey                    // a key
	atFirstKey               // a key or }
	atColon
	atNext // a comma, a closing bracket or, after a whole value, a new line
	atText // more of a string
	atEscape
	atHex
	atBare // more of a bare value
	atError
)

// eventLabel comes before the JSON of a server-sent event.
const eventLabel = "data: "

// lexer marks the bytes of a stream of JSON values, each of which starts on a
// line of its own. What is not JSON is marked as such up to the end of its
// line, so a line of other text does not spoil the values after it.
type lexer struct {
	at    byte
	open  []byte // the containers around the next byte
	key   bool   // the string being read is a key
	label int    // how much of eventLabel was read
	hex   int    // how many digits an escape still needs
	unit  int    // where the unfinished escape or bare value starts, or -1
}

// mark extends marks to all of b.
func (l *lexer) mark(b, marks []byte) []byte {
	from := len(marks)
	marks = append(marks, make([]byte, len(b)-from)...)
	for i := from; i < len(b); i++ {
		if l.at == atBare && (b[i] <= ' ' || strings.IndexByte(`{}[],:"`, b[i]) >= 0) {
			l.endBare(b[:i], marks)
		}
		marks[i] = l.next(b, i)
		if l.at != atError {
			continue
		}
		l.spoil(marks[:i])
		if b[i] == '\n' {
			l.at, l.open, l.label = atLine, l.open[:0], 0
		}
	}
	return marks
}

// endBare ends an unfinished bare value at the end of b.
func (l *lexer) endBare(b, marks []byte) {
	if l.at != atBare {
		return
	}
	l.at = atNext
	if !json.Valid(b[l.unit:]) {
		l.at = atError
		l.spoil(marks[:len(b)])
	}
	l.unit = -1
}

// spoil marks the unfinished unit at the end of marks as no JSON.
func (l *lexer) spoil(marks []byte) {
	if l.unit < 0 {
		return
	}
	for i := l.unit; i < len(marks); i++ {
		marks[i] = notJSON | starts
	}
	l.unit = -1
}

// next reads byte i of b.
func (l *lexer) next(b []byte, i int) byte {
	c := b[i]
	switch l.at {
	case atText:
		switch {
		case c == '"':
			l.at = atNext
			if l.key {
				l.at = atColon
			}
			return punct | starts
		case c == '\\':
			l.at, l.unit = atEscape, i
		case c < ' ':
			return l.fail()
		}
		return inString | starts
	case atEscape:
		switch {
		case c == 'u':
			l.at, l.hex = atHex, 4
		case strings.IndexByte(`"\/bfnrt`, c) >= 0:
			l.at, l.unit = atText, -1
		default:
			return l.fail()
		}
		return inString
	case atHex:
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(c)) {
			return l.fail()
		}
		if l.hex--; l.hex == 0 {
			l.at, l.unit = atText, -1
		}
		return inString
	case atBare:
		if !mayBeBare(b[l.unit : i+1]) {
			return l.fail()
		}
		return bare
	case atError:
		return notJSON | starts
	}
	if l.label > 0 || l.at == atLine && c == eventLabel[0] {
		if c != eventLabel[l.label] {
			return l.fail()
		}
		if l.label++; l.label == len(eventLabel) {
			l.at, l.label = atValue, 0
			return space | starts
		}
		return notJSON | starts
	}
	switch c {
	case ' ', '\t', '\r', '\n':
		switch {
		case len(l.open) > 0:
		case c == '\n':
			l.at = atLine
		case l.at == atLine:
			l.at = atValue
		}
		return space | starts
	}
	return l.structure(c, i)
}

// structure reads a byte that starts a value or stands between two.
func (l *lexer) structure(c byte, i int) byte {
	switch l.at {
	case atLine, atValue, atFirstValue:
		switch {
		case c == '{':
			l.open, l.at = append(l.open, c), atFirstKey
		case c == '[':
			l.open, l.at = append(l.open, c), atFirstValue
		case c == '"':
			l.at, l.key = atText, false
		case c == ']' && l.at == atFirstValue:
			l.open, l.at = l.open[:len(l.open)-1], atNext
		case mayBeBare([]byte{c}):
			l.at, l.unit = atBare, i
			return bare | starts
		default:
			return l.fail()
		}
	case atKey, atFirstKey:
		switch {
		case c == '"':
			l.at, l.key = atText, true
		case c == '}' && l.at == atFirstKey:
			l.open, l.at = l.open[:len(l.open)-1], atNext
		default:
			return l.fail()
		}
	case atColon:
		if c != ':' {
			return l.fail()
		}
		l.at = atValue
	case atNext:
		if len(l.open) == 0 {
			return l.fail()
		}
		switch in := l.open[len(l.open)-1]; {
		case c == ',' && in == '{':
			l.at = atKey
		case c == ',':
			l.at = atValue
		case c == in+2: // the closing bracket of the same kind
			l.open = l.open[:len(l.open)-1]
		default:
			return l.fail()
		}
	}
	return punct | starts
}

func (l *lexer) fail() byte {
	l.at = atError
	return notJSON | starts
}

// mayBeBare says whether b can be the start of a bare value. A longer number
// than escapeLimit is not taken for one: it would be held back to its end.
func mayBeBare(b []byte) bool {
	switch b[0] {
	case 't', 'f', 'n':
		return strings.HasPrefix("true", string(b)) || strings.HasPrefix("false", string(b)) || strings.HasPrefix("null", string(b))
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return len(b) <= escapeLimit && strings.IndexByte("0123456789+-.eE", b[len(b)-1]) >= 0
	}
	return false
}

// decode is the view of b's strings that hold an escape, as a reader of the
// JSON gets them. A line end, which no needle holds, stands after each. The
// other strings read the same in b itself.
func decode(b, marks []byte) view {
	v := view{pending: -1, origin: []int{}}
	if bytes.IndexByte(b, '\\') < 0 {
		return v
	}
	add := func(at int, text ...byte) {
		for _, c := range text {
			if !isControl(c) {
				v.text, v.origin = append(v.text, c), append(v.origin, at)
			}
		}
	}
	for i := 0; i < len(b); {
		end := i
		for end < len(b) && marks[end]&kindMask == inString {
			end++
		}
		if bytes.IndexByte(b[i:end], '\\') < 0 {
			i = end + 1
			continue
		}
		for i < end {
			if b[i] != '\\' {
				add(i, b[i])
				i++
				continue
			}
			n, r := unescape(b[i:end], end == len(b))
			if n == 0 {
				v.pending = i
				break
			}
			text := utf8.AppendRune(nil, r)
			add(i, text[0])
			add(i+n-min(n, 6), text[1:]...) // the second half of a pair
			i += n
		}
		if end < len(b) {
			v.text, v.origin = append(v.text, '\n'), append(v.origin, end)
			v.pending = -1
		}
		i = end + 1
	}
	v.settled = len(v.text)
	return v
}

// unescape reads the escape at the start of b, two of them for a surrogate
// pair. The length is 0 when it is not finished; more says that b may go on.
func unescape(b []byte, more bool) (int, rune) {
	if len(b) < 2 {
		return 0, 0
	}
	if b[1] != 'u' {
		if i := strings.IndexByte("bfnrt", b[1]); i >= 0 {
			return 2, rune("\b\f\n\r\t"[i])
		}
		return 2, rune(b[1])
	}
	first, ok := hexRune(b)
	if !ok {
		return 0, 0
	}
	if first < 0xd800 || first > 0xdbff {
		return 6, first
	}
	if second, ok := hexRune(b[6:]); ok {
		if r := utf16.DecodeRune(first, second); r != utf8.RuneError {
			return 12, r
		}
	} else if more && (len(b) < 8 || len(b) < 12 && b[6] == '\\' && b[7] == 'u') {
		return 0, 0
	}
	return 6, utf8.RuneError
}

// hexRune reads a \u escape at the start of b.
func hexRune(b []byte) (rune, bool) {
	if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
		return 0, false
	}
	n, err := strconv.ParseUint(string(b[2:6]), 16, 16)
	return rune(n), err == nil
}

// jsonText is JSON text ready to be searched, as it is and with its escapes
// read.
type jsonText struct {
	b, marks     []byte
	raw, decoded view
}

func newJSONText(b, marks []byte) jsonText {
	return jsonText{b, marks, scan(b), decode(b, marks)}
}

// jsonSpans finds every secret as text that is not JSON would show it, and every
// one that a reader of the JSON would get. extra are further parts to hide.
func (r *Redactor) jsonSpans(t jsonText, extra ...span) []span {
	found := append(r.found(t.b, t.raw), r.plain.inView(t.decoded)...)
	found = append(found, extra...)
	for i, s := range found {
		for t.marks[s.from]&starts == 0 {
			s.from--
		}
		for s.to < len(t.b) && t.marks[s.to]&starts == 0 {
			s.to++
		}
		found[i] = s
	}
	return merge(found)
}

// jsonHold is holdFrom for JSON text; unit is where its unfinished unit
// starts, or -1.
func (r *Redactor) jsonHold(t jsonText, spans []span, unit int) int {
	cut := len(t.b)
	for _, v := range []view{t.raw, t.decoded} {
		if l := r.plain.partial(v.text[:v.settled]); l > 0 {
			cut = min(cut, v.at(v.settled-l))
		}
		if v.pending >= 0 {
			cut = min(cut, v.pending)
		}
	}
	if unit >= 0 {
		cut = min(cut, unit)
	}
	for cut < len(t.b) && t.marks[cut]&starts == 0 {
		cut--
	}
	return r.plain.beforeSpan(cut, spans, unit)
}

// tails are the ends of t that start a secret and were cut off.
func (r *Redactor) tails(t jsonText) []span {
	var found []span
	for _, v := range []view{t.raw, t.decoded} {
		if l := r.plain.partial(v.text[:v.settled]); l >= truncatedMin {
			found = append(found, span{v.at(v.settled - l), len(t.b)})
		}
	}
	return found
}

// jsonBytes returns b with every secret replaced.
func (r *Redactor) jsonBytes(b []byte) []byte {
	l := lexer{unit: -1}
	marks := l.mark(b, nil)
	l.endBare(b, marks)
	return replaceJSON(b, marks, r.jsonSpans(newJSONText(b, marks)))
}

// replaceJSON returns b with each span, in order, hidden.
func replaceJSON(b, marks []byte, spans []span) []byte {
	if len(spans) == 0 {
		return b
	}
	var out bytes.Buffer
	at := 0
	for _, s := range spans {
		out.Write(b[at:s.from])
		hideJSON(&out, b[s.from:s.to], marks[s.from:s.to])
		at = s.to
	}
	out.Write(b[at:])
	return out.Bytes()
}

// hideJSON writes the marker for what b holds in a string, the marker as a
// string for a bare value, and the punctuation of the JSON as it is. When a
// part of b is not JSON, one marker stands for all of it.
func hideJSON(out *bytes.Buffer, b, marks []byte) {
	for _, m := range marks {
		if m&kindMask == notJSON {
			out.WriteString(Marker)
			return
		}
	}
	for i := 0; i < len(b); {
		kind, from := marks[i]&kindMask, i
		for i < len(b) && marks[i]&kindMask == kind {
			i++
		}
		switch kind {
		case inString:
			out.WriteString(Marker)
		case bare:
			out.WriteString(`"` + Marker + `"`)
		default:
			out.Write(b[from:i])
		}
	}
}
