package staffcsv

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestEmails(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
	}{
		"plain":            {"email\nada@example.org\nbo@example.org\n", "ada@example.org bo@example.org"},
		"a BOM and CRLF":   {"\ufeffEmail,name\r\nada@example.org,Ada\r\nbo@example.org,Bo\r\n", "ada@example.org bo@example.org"},
		"a BOM and quotes": {"\ufeff\"email\"\n\" ada@example.org \"\n", "ada@example.org"},
		"quoted fields":    {"name, EMAIL \n\"Love\"\"lace\"\", Ada\nof two lines\",ada@example.org\n", "ada@example.org"},
		"rows of any size": {"name,email\nAda,ada@example.org,x,y\n\n,\nBo,bo@example.org", "ada@example.org bo@example.org"},
	} {
		got, err := New(strings.NewReader(c.in)).Emails()
		if err != nil || !slices.Equal(got, strings.Fields(c.want)) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestABadListIsRefusedWithoutItsText(t *testing.T) {
	for name, c := range map[string]struct{ in, says string }{
		"empty":        {"", "empty"},
		"no rows":      {"email\n", "nobody"},
		"no column":    {"mallory;email\nmallory;x\n", "no column named email"},
		"two columns":  {"email,Email\nmallory,mallory\n", "more than one"},
		"no address":   {"name,email\nAda,ada@example.org\nmallory,\n", "line 3 has no email"},
		"a short row":  {"name,email\nmallory\n", "line 2 has no email"},
		"a lone quote": {"name,email\nmallory \"x\",a\n", "line 2 is not good CSV"},
		"no end":       {"name,email\n\"mallory,a\n", "line 2 is not good CSV"},
	} {
		got, err := New(strings.NewReader(c.in)).Emails()
		if err == nil || got != nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "mallory") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	broken := errors.New("broken")
	if _, err := New(iotest.ErrReader(broken)).Emails(); !errors.Is(err, broken) {
		t.Error(err)
	}
}

// endless is a quoted field that never ends.
type endless struct{ read int64 }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	e.read += int64(len(p))
	return len(p), nil
}

func TestAnEndlessFieldEnds(t *testing.T) {
	rest := &endless{}
	if _, err := New(io.MultiReader(strings.NewReader("email\n\""), rest)).Emails(); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Error(err)
	}
	if rest.read > 2*maxSize {
		t.Errorf("%d bytes were read", rest.read)
	}
}
