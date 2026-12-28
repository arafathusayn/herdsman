package approvals

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
)

// Ask puts question to the person at the terminal and reports whether they
// typed yes. The caller has checked that both ends are a terminal.
func Ask(in io.Reader, out io.Writer, question string) (bool, error) {
	if _, err := fmt.Fprint(out, question+"Type yes to approve: "); err != nil {
		return false, err
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return strings.TrimSpace(line) == "yes", nil
}

// Shown is a text as the question shows it: whole, with its further lines
// indented. One that holds what a terminal would not show, or would act on, is
// quoted, so that it cannot hide a part of itself.
func Shown(text string) string {
	for _, r := range text {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			return strconv.Quote(text)
		}
	}
	return strings.ReplaceAll(text, "\n", "\n    ")
}
