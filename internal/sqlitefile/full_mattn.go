package sqlitefile

import (
	"errors"

	sqlite3 "github.com/mattn/go-sqlite3"
)

// IsFull reports an error that says that the disk has no space left, or that the file has
// reached its max_page_count.
func IsFull(err error) bool {
	var e sqlite3.Error
	// The -shm file has a code of its own when it cannot grow.
	return errors.As(err, &e) && (e.Code == sqlite3.ErrFull || e.ExtendedCode == sqlite3.ErrIoErrSHMSize)
}
