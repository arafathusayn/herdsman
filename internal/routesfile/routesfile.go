// Package routesfile is what every producer and reader of the daemon's
// routes.json agrees on: how its bytes look and how many there may be. The
// daemon writes and reads the file, an import writes it, and the offline
// readers read it.
package routesfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

const (
	// MaxWrite is the longest file that is written, with its final newline: a
	// version up to 1.0.0-rc.5 reads no more, and does not start without it.
	MaxWrite = 1 << 20
	// MaxRead is the longest file that is read. It is larger, so that an
	// account whose file has already become too long still starts, and
	// somebody can remove routes from it.
	MaxRead = 4 << 20
)

// TooLongError is a file that would have more bytes than it may.
type TooLongError struct{ Size, Limit int }

func (e *TooLongError) Error() string {
	return fmt.Sprintf("the list of routes (routes.json) would have %d bytes, and at most %d are allowed", e.Size, e.Limit)
}

// Encode is the whole content of the file for v: compact JSON, without HTML
// escaping, and a newline. More than limit bytes are a TooLongError.
func Encode(v any, limit int) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if b.Len() > limit {
		return nil, &TooLongError{Size: b.Len(), Limit: limit}
	}
	return b.Bytes(), nil
}

// Read reads at most MaxRead bytes of the file at path, and refuses a longer one.
func Read(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxRead+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxRead {
		return nil, fmt.Errorf("%s has more than %d bytes", path, MaxRead)
	}
	return b, nil
}
