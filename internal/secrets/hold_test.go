package secrets

import (
	"bytes"
	"strings"
	"testing"
)

// stream writes parts through a writer of r, and returns what came out and
// the most bytes that were held back after a write.
func stream(t *testing.T, r *Redactor, parts ...string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	w, held := r.Writer(&out), 0
	for _, p := range parts {
		if _, err := w.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
		held = max(held, len(w.buf)+len(w.marks))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String(), held
}

// bothWriters runs a test for plain text and for JSON.
func bothWriters(t *testing.T, r *Redactor, test func(t *testing.T, r *Redactor)) {
	t.Run("text", func(t *testing.T) { test(t, r) })
	t.Run("json", func(t *testing.T) { test(t, r.JSON()) })
}

func TestCloseHidesATruncatedSecretInAnUnfinishedTitle(t *testing.T) {
	bothWriters(t, NewRedactor("supersecretvalue"), func(t *testing.T, r *Redactor) {
		for _, escape := range []string{"\x1b]0;", "\x1bP", "\x1b[", "\x1b", "\x1b]0;x\x1b"} {
			if got, _ := stream(t, r, "last words "+escape+"supersecretvalu"); strings.Contains(got, "supe") || !strings.HasPrefix(got, "last words ") {
				t.Errorf("%q: %q", escape, got)
			}
		}
	})
}

func TestTheHeldBytesAreBounded(t *testing.T) {
	const parts = 20000
	for name, c := range map[string]struct{ start, more, end string }{
		"escapes in JSON": {`{"k":"super`, `\n`, `secret"}`},
		"color resets":    {"super", "\x1b[0m", "secret\n"},
		"a title":         {"super\x1b]0;", "x", "\x07secret\n"},
		"line ends":       {"super", "\n", "secret\n"},
	} {
		t.Run(name, func(t *testing.T) {
			bothWriters(t, NewRedactor("supersecret"), func(t *testing.T, r *Redactor) {
				if name == "escapes in JSON" && strings.HasSuffix(t.Name(), "/text") {
					t.Skip("the escapes are text here")
				}
				in := append([]string{c.start}, strings.Split(strings.Repeat(c.more+"\xff", parts), "\xff")...)
				got, held := stream(t, r, append(in, c.end)...)
				if held > 2*2*(escapeLimit+r.longest) { // a mark for each byte of JSON
					t.Errorf("held %d bytes", held)
				}
				if name != "a title" && (strings.Contains(got, "super") || strings.Contains(got, "secret")) {
					t.Errorf("half of the secret came out")
				}
			})
		})
	}
	t.Run("open brackets", func(t *testing.T) {
		w := NewRedactor("supersecret").JSON().Writer(&bytes.Buffer{})
		for range 100 {
			_, _ = w.Write(bytes.Repeat([]byte("["), 1000))
		}
		if len(w.lex.open) > maxNesting {
			t.Errorf("%d brackets are kept", len(w.lex.open))
		}
	})
}

func TestALongOverlapHidesTheNextSecret(t *testing.T) {
	bothWriters(t, NewRedactor("abab", "bThisIsTheLongerSecret"), func(t *testing.T, r *Redactor) {
		got, _ := stream(t, r, `{"k":"`, strings.Repeat("ab", 8192), `ThisIsTheLongerSecret"}`)
		if strings.ReplaceAll(got, Marker, "") != `{"k":""}` {
			t.Errorf("got %q", got)
		}
	})
}

func TestJSONWriterHidesAnyLiteralSecretInOtherText(t *testing.T) {
	for _, secret := range []string{`pa"ssword`, `pa\ssword`, `"password`, `password"`} {
		in := "error: " + secret + " \n"
		for i := range len(in) + 1 {
			if got, _ := stream(t, NewRedactor(secret).JSON(), in[:i], in[i:]); got != "error: "+Marker+" \n" {
				t.Errorf("%s cut at %d: %q", secret, i, got)
			}
		}
	}
}
