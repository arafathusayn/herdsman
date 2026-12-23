package sys

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ExchangeNames swaps what two existing paths of one volume name, in one step.
// Where the system or the filesystem has no such call the error is
// errors.ErrUnsupported, and nothing changed.
func ExchangeNames(a, b string) error {
	return renameError("exchange", a, b, exchangeNames(a, b))
}

// RenameNew renames from to a path that does not exist. When it does, the
// error is fs.ErrExist and nothing changed. It reports errors.ErrUnsupported
// as ExchangeNames does.
func RenameNew(from, to string) error {
	return renameError("rename", from, to, renameNew(from, to))
}

func renameError(op, from, to string, err error) error {
	if err == nil {
		return nil
	}
	// Linux answers EINVAL for a filesystem that lacks the flag.
	if errors.Is(err, syscall.EINVAL) {
		err = fmt.Errorf("%w: %w", errors.ErrUnsupported, err)
	}
	return &os.LinkError{Op: op, Old: from, New: to, Err: err}
}
