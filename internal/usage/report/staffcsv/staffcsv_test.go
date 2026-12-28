package staffcsv

import (
	"errors"
	"fmt"
	"io"
	"runtime"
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

// commas is a row that csv.Reader would make a field of for each byte.
type commas struct{ read int64 }

func (c *commas) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ','
	}
	c.read += int64(len(p))
	return len(p), nil
}

func TestALargeRowIsRefusedBeforeItIsRead(t *testing.T) {
	for name, start := range map[string]string{"fields": "email\n", "a quote without an end": "email\nada@example.org\n\"", "a quote with lines": "email\n\"\n\"\"\n\"\"\"\"", "the first row": ""} {
		rest := &commas{}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := New(io.MultiReader(strings.NewReader(start), rest)).Emails()
		runtime.ReadMemStats(&after)
		if want := fmt.Sprintf("line %d is too large", 1+strings.Count(strings.TrimRight(start, "\""), "\n")); name != "a quote with lines" && (err == nil || !strings.Contains(err.Error(), want)) || err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("%s: %v", name, err)
		}
		if grew := after.TotalAlloc - before.TotalAlloc; rest.read > 2*maxRow || grew > 16<<20 {
			t.Errorf("%s: %d bytes were read and %d allocated", name, rest.read, grew)
		}
	}
	// Each row has the whole size for itself, with its quoted lines.
	row := "ada@example.org,\"" + strings.Repeat("a\"\"\n", (maxRow-100)/4) + "\"\n"
	if got, err := New(strings.NewReader("email,note\n" + strings.Repeat(row, 5))).Emails(); err != nil || len(got) != 5 {
		t.Errorf("%d, %v", len(got), err)
	}
}

func TestALargeFileIsRefused(t *testing.T) {
	const row = "ada@example.org\n"
	fits := "email\n" + strings.Repeat(row, (maxSize-6)/len(row))
	if _, err := New(strings.NewReader(fits)).Emails(); err != nil {
		t.Error(err)
	}
	if _, err := New(strings.NewReader(fits + row)).Emails(); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Error(err)
	}
}
