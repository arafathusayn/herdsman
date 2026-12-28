package secrets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"
)

// writeParts sends in through a JSON writer, cut at the given places.
func writeParts(t *testing.T, r *Redactor, in string, cuts ...int) string {
	t.Helper()
	var out bytes.Buffer
	w := r.JSON().Writer(&out)
	at := 0
	for _, cut := range append(cuts, len(in)) {
		if _, err := w.Write([]byte(in[at:cut])); err != nil {
			t.Fatal(err)
		}
		at = cut
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestJSONStaysJSON(t *testing.T) {
	for _, c := range []struct{ secret, in, want string }{
		{"1234", `{"add":1234,"ok":true}`, `{"add":"<redacted>","ok":true}`},
		{"1234", `[-51234.5e3, 7]`, `["<redacted>", 7]`},
		{"1234", `1234`, `"<redacted>"`},
		{"true", `{"add":1234,"ok":true}`, `{"add":1234,"ok":"<redacted>"}`},
		{"ul", `[null]`, `["<redacted>"]`},
		{"1234", `{"a1234b":"x1234"}`, `{"a<redacted>b":"x<redacted>"}`},
		{"n+key=secret", `{"patch":"base\n+key=secret"}`, `{"patch":"base<redacted>"}`},
		{"003cb", `{"a":"\u003cb"}`, `{"a":"<redacted>"}`},
		{"1,2", `[1,2,3]`, `["<redacted>","<redacted>",3]`},
		{"1,  2", "[\n  1,\n  2\n]\n", "[\n  \"<redacted>\",\n  \"<redacted>\"\n]\n"},
		{`"`, `{"p":"a\\","q":"\""}`, `{"p":"a<redacted>","q":"<redacted>"}`},
		{"1234", "{\"a\":1234}\n{\"b\":1234}\n", "{\"a\":\"<redacted>\"}\n{\"b\":\"<redacted>\"}\n"},
		{"1234", "event: state\ndata: {\"a\":1234}\n\n: ping\n\nevent: x\ndata: 1234\n\n",
			"event: state\ndata: {\"a\":\"<redacted>\"}\n\n: ping\n\nevent: x\ndata: \"<redacted>\"\n\n"},
		{"supersecret", "true\n", "true\n"},
		{"true-secret", "true\n", "\"<redacted>\"\n"},
	} {
		// Only a stream can end in the middle of a secret.
		if c.secret != "true-secret" {
			if got := NewRedactor(c.secret).JSON().String(c.in); got != c.want {
				t.Errorf("%q in %q:\n got %q\nwant %q", c.secret, c.in, got, c.want)
			}
		}
		for i := range len(c.in) + 1 {
			if got := writeParts(t, NewRedactor(c.secret), c.in, i); got != c.want {
				t.Errorf("%q in %q cut at %d:\n got %q\nwant %q", c.secret, c.in, i, got, c.want)
			}
		}
	}
}

// A reader of the JSON gets the same text however it was escaped.
func TestJSONFindsASecretInEveryEscape(t *testing.T) {
	for _, c := range []struct{ secret, in string }{
		{"pa/ss", `{"k":"pa\/ss"}`},
		{"pa/ss", `{"k":"pa\u002fss"}`},
		{"pa/ss", `{"k":"pa\u002Fss"}`},
		{"pa/ss", `{"k":"\u0070\u0061\u002f\u0073\u0073"}`},
		{`pa"ss`, `{"k":"pa\u0022ss"}`},
		{`"pass`, `{"k":"\u0022pass"}`},
		{"pa<ss", `{"k":"pa\u003Css"}`},
		{"pa\x1f\nss", `{"k":"pa\u001F\u000ass"}`},
		{"pa😀ss", `{"k":"pa\uD83D\ude00ss"}`},
		{"😀", `{"k":"\uD83D\ude00"}`},
	} {
		const want = `{"k":"<redacted>"}`
		if got := NewRedactor(c.secret).JSON().String(c.in); got != want {
			t.Errorf("%q in %s: %s", c.secret, c.in, got)
		}
		for i := range len(c.in) + 1 {
			for j := i; j <= len(c.in); j++ {
				if got := writeParts(t, NewRedactor(c.secret), c.in, i, j); got != want {
					t.Fatalf("%q in %s cut at %d and %d: %s", c.secret, c.in, i, j, got)
				}
			}
		}
	}
}

// Text that is not JSON is redacted as it is without --json.
func TestJSONRedactorOnOtherText(t *testing.T) {
	for _, c := range []struct{ secret, in string }{
		{"12,34", "error: 12,34 failed\n"},
		{"12]34", "12]34\n"},
		{"4111 1111", "4111 1111\n"},
		{"ab{cd}:e", "found ab{cd}:e\n{\"ok\":true}\n"},
		{"1.2.3", "1.2.3\n"},
		{"two\nlines", "two\nlines\n"},
		{"n,1", `{"a":"\qn,1"}`},
		{value, "\x1b[31m" + value[:5] + "\x1b[0m" + value[5:] + "\n"},
	} {
		r := NewRedactor(c.secret)
		want := r.String(c.in)
		if !strings.Contains(want, Marker) {
			t.Fatalf("%q is not in %q", c.secret, c.in)
		}
		if got := r.JSON().String(c.in); got != want {
			t.Errorf("%q in %q:\n got %q\nwant %q", c.secret, c.in, got, want)
		}
		for i := range len(c.in) + 1 {
			if got := writeParts(t, r, c.in, i); got != want {
				t.Errorf("%q in %q cut at %d:\n got %q\nwant %q", c.secret, c.in, i, got, want)
			}
		}
	}
}

// The end of a stream may cut a secret off, also behind an escape.
func TestJSONCloseHidesATruncatedSecret(t *testing.T) {
	for _, in := range []string{`{"k":"pa/ssw`, `{"k":"pa\/ssw`, `{"k":"pa\u002fssw`, `{"k":"pa\/ssw\`, `{"k":"pa\/ssw\u00`} {
		if got := writeParts(t, NewRedactor("pa/ssword"), in); got != `{"k":"<redacted>` {
			t.Errorf("%s: %s", in, got)
		}
	}
}

// Two secrets may share text, and a write may end where the first one does.
func TestWriterHidesOverlappingSecretsAcrossWrites(t *testing.T) {
	const in = "x abcdefghi y"
	for _, r := range []*Redactor{NewRedactor("abcdef", "defghi", "cde"), NewRedactor("abcdef", "defghi", "cde").JSON()} {
		for i := range len(in) + 1 {
			var out bytes.Buffer
			w := r.Writer(&out)
			_, _ = w.Write([]byte(in[:i]))
			_, _ = w.Write([]byte(in[i:]))
			_ = w.Close()
			if got := out.String(); got != "x "+Marker+" y" {
				t.Errorf("cut at %d: %q", i, got)
			}
		}
	}
}

// Secrets without end between them are not held back without limit.
func TestWriterDoesNotHoldARowOfSecrets(t *testing.T) {
	for _, r := range []*Redactor{NewRedactor("aa"), NewRedactor("aa").JSON()} {
		var out bytes.Buffer
		w := r.Writer(&out)
		_, _ = w.Write([]byte(`["` + strings.Repeat("a", 3*escapeLimit)))
		if !strings.Contains(out.String(), Marker) {
			t.Errorf("wrote %q", out.String())
		}
		_ = w.Close()
	}
}

// jsonMaker writes random JSON, with each character in a random form.
type jsonMaker struct {
	*rand.Rand
	secrets []string
}

func (m jsonMaker) pick(s ...string) string { return s[m.IntN(len(s))] }

func (m jsonMaker) text() string {
	s := ""
	for range m.IntN(5) {
		s += m.pick("1", "2", "n", "u", "/", `"`, `\`, ",", ":", "{", "]", " ", "\n", "é", "😀", "<", m.pick(m.secrets...))
	}
	return s
}

func (m jsonMaker) str() string {
	out := `"`
	for _, r := range m.text() {
		plain, _ := json.Marshal(string(r))
		forms := []string{string(plain[1 : len(plain)-1])}
		if r < 0x10000 {
			forms = append(forms, fmt.Sprintf(`\u%04x`, r), fmt.Sprintf(`\u%04X`, r))
		} else {
			forms = append(forms, `\ud83d\uDE00`)
		}
		if r == '/' {
			forms = append(forms, `\/`)
		}
		out += m.pick(forms...)
	}
	return out + `"`
}

func (m jsonMaker) gap() string { return m.pick("", "", "", " ", "\n  ") }

func (m jsonMaker) value(depth int) string {
	kind := m.IntN(5)
	if depth == 0 {
		kind %= 3
	}
	var parts []string
	switch kind {
	case 0:
		return m.str()
	case 1:
		return m.pick("true", "false", "null")
	case 2:
		return m.pick("0", "12", "-1.21e2", "2112", "0.12E+1")
	case 3:
		for range m.IntN(4) {
			parts = append(parts, m.gap()+m.value(depth-1)+m.gap())
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	for range m.IntN(4) {
		parts = append(parts, m.gap()+m.str()+m.gap()+":"+m.gap()+m.value(depth-1)+m.gap())
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// said lists every key, string, number and word of JSON text.
func said(t *testing.T, text string) []string {
	t.Helper()
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var all []string
	for d.More() {
		token, err := d.Token()
		if err != nil {
			t.Fatalf("%v in %q", err, text)
		}
		if _, ok := token.(json.Delim); !ok {
			all = append(all, string(flatten(fmt.Sprint(token))))
		}
	}
	return all
}

func TestJSONRedactorOnRandomText(t *testing.T) {
	m := jsonMaker{Rand: rand.New(rand.NewPCG(1, 2))}
	secrets := []string{"1", "12", "21", "112", "n", "un", "ul", "n1", "/", "1/2", `"`, `"1`, `1"`, `\`, `\n`, `\u`, "u00", "1,2", "1]", "{1", ": 1", "1\n2", "é1", "😀", "1😀/", "<1", "2/n", "/n1", "null", "2112"}
	for n := range 30000 {
		m.secrets = []string{m.pick(secrets...), m.pick(secrets...)}
		r := NewRedactor(m.secrets...)
		before := &Redactor{}
		for i, needle := range r.needles {
			if r.inJSON[i] {
				before.needles = append(before.needles, needle)
			}
		}
		in := m.value(3) + m.pick("", "\n", "\n"+m.value(1)+"\n")
		broken := m.IntN(3) == 0
		if broken {
			at := m.IntN(len(in) + 1)
			in = in[:at] + m.pick("", "x ", "]", `"`, "\n", "1", "\\", "data: ") + in[min(at+m.IntN(3), len(in)):]
		}
		cuts := []int{m.IntN(len(in) + 1), m.IntN(len(in) + 1)}
		cuts[1] = max(cuts[0], cuts[1])
		for way, got := range map[string]string{"whole": r.JSON().String(in), "parts": writeParts(t, r, in, cuts...)} {
			// Whatever was hidden before is hidden, except for lone punctuation.
			old := before.String(in)
			shown := flatten(strings.ReplaceAll(got, `"`+Marker+`"`, Marker)) // the quotes are the marker's own
			for _, needle := range before.needles {
				if strings.Trim(string(needle), "{}[]:, ") == "" || bytes.Contains(flatten(old), needle) {
					continue
				}
				if bytes.Contains(shown, needle) {
					t.Fatalf("%d %s: %q in %q %v gave %q", n, way, m.secrets, in, cuts, got)
				}
			}
			if broken {
				continue
			}
			for _, s := range said(t, got) {
				for _, secret := range m.secrets {
					if strings.Contains(s, string(flatten(secret))) {
						t.Fatalf("%d %s: %q in %q %v gave %q", n, way, m.secrets, in, cuts, got)
					}
				}
			}
			if !utf8.ValidString(got) {
				t.Fatalf("%d %s: %q in %q gave %q", n, way, m.secrets, in, got)
			}
		}
	}
}
