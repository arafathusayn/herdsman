// Package staffcsv reads the staff list of an organisation from a CSV file.
package staffcsv

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	column  = "email"
	maxSize = 4 << 20
	// maxRow is the size of one row with its quoted lines. csv.Reader needs up to 40
	// times as much memory for a row as the row has bytes, and a quote that never ends
	// would make a row of the whole file.
	maxRow = 64 << 10
)

// List is a report.Staff.
type List struct{ from io.Reader }

// New returns the list in a CSV file, whose first row names the columns.
func New(from io.Reader) List { return List{from} }

// Emails implements report.Staff. An error says where in the file the problem is, and
// nothing of what is there.
func (l List) Emails() ([]string, error) {
	limited := &io.LimitedReader{R: l.from, N: maxSize + 1}
	text := bufio.NewReader(&rows{from: limited, line: 1, start: 1})
	if mark, _ := text.Peek(3); string(mark) == "\ufeff" {
		_, _ = text.Discard(3)
	}
	table := csv.NewReader(text)
	table.FieldsPerRecord = -1
	table.ReuseRecord = true
	at, emails := -1, []string(nil)
	for {
		row, err := table.Read()
		switch {
		case limited.N <= 0:
			return nil, errors.New("it is too large for a staff list")
		case errors.Is(err, io.EOF) && at < 0:
			return nil, errors.New("it is empty")
		case errors.Is(err, io.EOF) && len(emails) == 0:
			return nil, errors.New("it has nobody in it")
		case errors.Is(err, io.EOF):
			return emails, nil
		case err != nil:
			return nil, unreadable(err)
		case at < 0:
			if at, err = find(row); err != nil {
				return nil, err
			}
			continue
		}
		email := ""
		if at < len(row) {
			email = strings.TrimSpace(row[at])
		}
		if email == "" {
			if strings.TrimSpace(strings.Join(row, "")) == "" {
				continue
			}
			line, _ := table.FieldPos(0)
			return nil, fmt.Errorf("line %d has no email address", line)
		}
		emails = append(emails, email)
	}
}

// rows passes a CSV file on, and fails when a row is too large. It ends a row where
// csv.Reader does: at the end of a line that is not inside quotes. Two quotes that
// stand for one leave a field and enter it again.
type rows struct {
	from        io.Reader
	quoted      bool
	size        int
	line, start int // where it is, and where the row began
	err         error
}

func (r *rows) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.from.Read(p)
	for _, b := range p[:n] {
		r.size++
		switch b {
		case '"':
			r.quoted = !r.quoted
		case '\n':
			r.line++
			if !r.quoted {
				r.size, r.start = 0, r.line
			}
		}
		if r.size > maxRow {
			r.err = fmt.Errorf("the row at line %d is too large", r.start)
			return 0, r.err
		}
	}
	return n, err
}

// find returns the place of the one column with the email addresses.
func find(names []string) (int, error) {
	at := -1
	for i, name := range names {
		if !strings.EqualFold(strings.TrimSpace(name), column) {
			continue
		}
		if at >= 0 {
			return -1, errors.New("it has more than one column named email")
		}
		at = i
	}
	if at < 0 {
		return -1, errors.New("its first line has no column named email; commas separate the columns")
	}
	return at, nil
}

func unreadable(err error) error {
	if bad, ok := errors.AsType[*csv.ParseError](err); ok {
		return fmt.Errorf("line %d is not good CSV: %w", bad.Line, bad.Err)
	}
	return err
}
