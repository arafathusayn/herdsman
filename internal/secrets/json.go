package secrets

import (
	"bytes"
	"encoding/json"
	"slices"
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

// maxNesting is how deep JSON may go, as in encoding/json.
const maxNesting = 10000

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
		case (c == '{' || c == '[') && len(l.open) == maxNesting:
			return l.fail()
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

// decode is the view of b's strings as a reader of the JSON gets them. A line
// end, which no needle holds, stands after each. While b holds no escape they
// read the same in b itself, so then only the string that goes on from before
// is read, unless all are asked for.
func decode(before, b, marks []byte, all bool) view {
	v := view{text: bytes.Clone(before), origin: []int{}, carried: len(before), pending: -1}
	add := func(at int, c byte) {
		if !isControl(c) {
			v.text, v.origin = append(v.text, c), append(v.origin, at)
		}
	}
	all = all || bytes.IndexByte(b, '\\') >= 0
	for i := 0; i < len(b) && (all || len(before) > 0); {
		first, end := i == 0 && len(before) > 0, i
		for end < len(b) && marks[end]&kindMask == inString {
			end++
		}
		if !all && !first {
			break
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
			for k, c := range utf8.AppendRune(nil, r) {
				if n == 12 && k > 0 {
					add(i+6, c) // the second half of a pair
				} else {
					add(i, c)
				}
			}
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

// hasOther says whether a part of what marks stand for is not JSON.
func hasOther(marks []byte) bool {
	return slices.ContainsFunc(marks, func(m byte) bool { return m&kindMask == notJSON })
}

// hideJSON writes the marker for what b holds in a string, the marker as a
// string for a bare value, and the punctuation of the JSON as it is. When a
// part of b is not JSON, one marker stands for all of it.
func hideJSON(out *bytes.Buffer, b, marks []byte) {
	if hasOther(marks) {
		out.WriteString(Marker)
		return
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
