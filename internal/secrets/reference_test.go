package secrets

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The reference redacts a whole text at once, byte by byte and with nothing
// shared with the writer but the forms of the secrets.

// piece is a part of a text that is hidden whole: a byte of plain text, or a
// unit of JSON.
type piece struct {
	src    string
	says   string // what a reader of the JSON gets; its string is number in
	in     int
	kind   byte
	hidden bool
}

// at is a byte that a view shows, and the piece it comes from.
type at struct {
	c     byte
	piece int
}

func shown(text []at) []byte {
	out := make([]byte, len(text))
	for i, a := range text {
		out[i] = a.c
	}
	return out
}

func hide(pieces []piece, from, to int) {
	for i := from; i <= to; i++ {
		pieces[i].hidden = true
	}
}

// search hides each secret in a view and, if least is set, at its end the
// start of one that is at least so long.
func search(r *Redactor, pieces []piece, text []at, least int, raw bool) {
	b := shown(text)
	for n, needle := range r.needles {
		for i := range b {
			if !bytes.HasPrefix(b[i:], needle) {
				continue
			}
			from, to := text[i].piece, text[i+len(needle)-1].piece
			other := slices.ContainsFunc(pieces[from:to+1], func(p piece) bool { return p.kind == 'o' })
			if !raw || r.inJSON[n] || other {
				hide(pieces, from, to)
			}
		}
		for i := range b {
			if least > 0 && len(b)-i >= least && len(b)-i < len(needle) && bytes.HasPrefix(needle, b[i:]) {
				hide(pieces, text[i].piece, len(pieces)-1)
			}
		}
	}
}

var (
	wholeEscape = regexp.MustCompile(`(?s)^\x1b(\[[^@-~]*[@-~]|[\]PX^_].*?(\x07|\x1b\\)|[ -/]+[0-~]|[0-OQ-WYZ\\` + "`" + `a-~])`)
	openEscape  = regexp.MustCompile(`(?s)^\x1b([ -/]*|\[[^@-~]*|[\]PX^_].*)$`)
)

// terminal is the text without its escapes, up to the first open one if
// settled is set.
func terminal(in string, settled bool) (out []at, least int) {
	for i := 0; i < len(in); i++ {
		if in[i] == 0x1b {
			if settled && !wholeEscape.MatchString(in[i:]) && openEscape.MatchString(in[i:]) {
				return out, 1
			}
			i += max(0, len(wholeEscape.FindString(in[i:]))-1)
		} else if in[i] >= ' ' && in[i] != 0x7f {
			out = append(out, at{in[i], i})
		}
	}
	return out, truncatedMin
}

func referenceText(r *Redactor, in string) string {
	pieces, all := make([]piece, len(in)), make([]at, len(in))
	for i := range len(in) {
		pieces[i], all[i] = piece{src: in[i : i+1], kind: 'o'}, at{in[i], i}
	}
	search(r, pieces, all, truncatedMin, true)
	for _, settled := range []bool{false, true} {
		text, least := terminal(in, settled)
		search(r, pieces, text, least, true)
	}
	return render(pieces, false)
}

var jsonUnit = regexp.MustCompile(`(?s)^(\\u[0-9a-fA-F]{4}|\\[^u]|\\(u[0-9a-fA-F]{0,3})?$|.)`)
var jsonOpen = regexp.MustCompile(`^\\(u[0-9a-fA-F]{0,3})?$`)
var jsonBare = regexp.MustCompile(`^[^\s{}\[\],:"]+`)

// referenceJSON takes JSON that may be cut off.
func referenceJSON(r *Redactor, in string) string {
	var pieces []piece
	str, open := 0, false
	for rest := in; rest != ""; {
		p := piece{src: rest[:1], kind: 'p'}
		switch {
		case rest[0] == '"':
			open = !open
			str++
		case open:
			p = piece{src: jsonUnit.FindString(rest), kind: 's', in: str}
			p.says = p.src
			if p.src[0] == '\\' {
				p.says = ""
				_ = json.Unmarshal([]byte(`"`+p.src+`"`), &p.says)
			}
			if last := len(pieces) - 1; len(p.src) == 6 && strings.HasPrefix(strings.ToLower(p.src), `\ude`) {
				pieces[last].says = "\xf0" // both halves of the one emoji in the tests
				p.says = "\x9f\x98\x80"
			}
		case jsonBare.MatchString(rest):
			p = piece{src: jsonBare.FindString(rest), kind: 'b'}
			if !json.Valid([]byte(p.src)) {
				p.kind = 'o'
			}
		}
		pieces, rest = append(pieces, p), rest[len(p.src):]
	}
	least := truncatedMin
	if last := len(pieces) - 1; open && jsonOpen.MatchString(pieces[last].src) {
		least = 1
		last--
		if strings.EqualFold(pieces[last].src, `\ud83d`) {
			pieces[last].says = ""
		}
	} else if open && strings.EqualFold(pieces[last].src, `\ud83d`) {
		least, pieces[last].says = 1, ""
	}
	var raw, says []at
	for i, p := range pieces {
		for _, c := range []byte(p.src) {
			if !isControl(c) {
				raw = append(raw, at{c, i})
			}
		}
	}
	search(r, pieces, raw, truncatedMin, true)
	for n := range str + 1 {
		says = nil
		for i, p := range pieces {
			for _, c := range []byte(p.says) {
				if p.kind == 's' && p.in == n && !isControl(c) {
					says = append(says, at{c, i})
				}
			}
		}
		if !open || n != str {
			search(r, pieces, says, 0, false)
		} else {
			search(r, pieces, says, least, false)
		}
	}
	return render(pieces, true)
}

func render(pieces []piece, values bool) string {
	out := ""
	for i := 0; i < len(pieces); {
		first := i
		for i < len(pieces) && pieces[i].hidden == pieces[first].hidden {
			i++
		}
		other := slices.ContainsFunc(pieces[first:i], func(p piece) bool { return p.kind == 'o' })
		switch {
		case !pieces[first].hidden || !other:
			for _, p := range pieces[first:i] {
				if p.hidden && p.kind != 'p' {
					out += Marker
				} else {
					out += p.src
				}
			}
		default:
			out += Marker
		}
	}
	return tidy(out, values)
}

// tidy makes one marker of several and, in JSON, takes the quotes off one that
// stands for a value.
func tidy(s string, values bool) string {
	for old := ""; s != old; {
		old = s
		s = strings.ReplaceAll(s, Marker+Marker, Marker)
		if values {
			s = strings.ReplaceAll(s, `"`+Marker+`"`, Marker)
		}
	}
	return s
}

// partOf says whether b shows nothing that a does not show, in order. The
// quotes of JSON are left out, as a marker can bring its own.
func partOf(a, b string, values bool) bool {
	a, b = strings.ReplaceAll(a, Marker, ""), strings.ReplaceAll(b, Marker, "")
	if values {
		a, b = strings.ReplaceAll(a, `"`, ""), strings.ReplaceAll(b, `"`, "")
	}
	for i := range len(b) {
		next := strings.IndexByte(a, b[i])
		if next < 0 {
			return false
		}
		a = a[next+1:]
	}
	return true
}

// check compares the writer with want for every split of in, and with little
// room to hold bytes back. A split inside a terminal escape may hide some more.
func check(t *testing.T, r *Redactor, in, want string, values bool) {
	t.Helper()
	send := func(limit int, parts ...string) string {
		var out bytes.Buffer
		w := r.Writer(&out)
		if limit > 0 {
			w.limit = limit
		}
		for _, p := range parts {
			_, _ = w.Write([]byte(p))
		}
		_ = w.Close()
		return out.String()
	}
	same := func(got string) bool {
		return got == want || strings.Contains(in, "\x1b") && partOf(want, got, values)
	}
	if got := tidy(send(0, in), values); got != want {
		t.Fatalf("%q in %q:\n got %q\nwant %q", r.needles, in, got, want)
	}
	for i := range len(in) + 1 {
		if got := tidy(send(0, in[:i], in[i:]), values); !same(got) {
			t.Fatalf("%q in %q cut at %d:\n got %q\nwant %q", r.needles, in, i, got, want)
		}
	}
	bytewise := strings.Split(in, "")
	if got := tidy(send(0, bytewise...), values); !same(got) {
		t.Fatalf("%q in %q by bytes:\n got %q\nwant %q", r.needles, in, got, want)
	}
	for _, limit := range []int{1, 3, 9} {
		got := send(limit, bytewise...)
		if !partOf(want, got, values) {
			t.Fatalf("%q in %q, limit %d:\n got %q\nwant %q", r.needles, in, limit, got, want)
		}
		if r.json && json.Valid([]byte(in)) && !json.Valid([]byte(got)) {
			t.Fatalf("%q in %q, limit %d: not JSON: %q", r.needles, in, limit, got)
		}
	}
}

func TestWriterLikeTheReference(t *testing.T) {
	m := jsonMaker{Rand: rand.New(rand.NewPCG(3, 4))}
	secrets := []string{"abab", "babc1", "1212", "21,34", `ab"cd`, `ab\n1`, `"ab12`, "ab/ab/1", "0;abab", "]0;ab", "a\nb21", "12]1", "1😀ab2", "cd\x1b[ab", "2211", `\u00`, "[12", "m"}
	for range 1500 {
		m.secrets = []string{m.pick(secrets...), m.pick(secrets...)}
		r := NewRedactor(m.secrets...)
		in := ""
		for range 1 + m.IntN(8) {
			s := m.pick(m.secrets...)
			from := m.IntN(len(s))
			in += m.pick(s, s[:from], s[from:], s[from:], m.pick("\x1b[0m", "\x1b]0;", "\x1bP", "\x1b\\", "\x1b(", "\x1b", "\x07", "\x01", "\n", "[", "{", `"`, `\`, `\u0061`, ",", "1", "b"))
		}
		if !strings.HasPrefix(in, "\xf0") { // a split emoji is no text
			in = strings.ToValidUTF8(in, "")
		}
		check(t, r, in, referenceText(r, in), false)
		// No line of this is JSON, so it is the same text to both.
		in = "x" + strings.ReplaceAll(in, "\n", "\nx")
		check(t, r.JSON(), in, referenceText(r, in), false)

		in = m.value(2)
		if m.IntN(2) == 0 {
			in = in[:m.IntN(len(in)+1)]
		}
		check(t, r.JSON(), in, referenceJSON(r, in), true)
	}
}
