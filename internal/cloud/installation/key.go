package installation

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// maxKeyText leaves room for a line end, and is enough to see that a file is a wrong one.
const maxKeyText = 256

var (
	// ErrKey says what a receipt key looks like, and nothing of the one that was given.
	ErrKey = errors.New("a receipt key is 32 random bytes in base64, as openssl rand -base64 32 prints them")
	// ErrKeyInside says why the place is wrong.
	ErrKeyInside = errors.New("the receipt key lies in the folder of the installation; whoever has a copy of that folder could write receipts")
	// ErrNoKey reports that nothing, or two things, say where the key is.
	ErrNoKey = errors.New("say where the receipt key is: in a private file, or behind an open descriptor")
)

// FirstDescriptor is the first one that is not an ordinary stream of a process.
const FirstDescriptor = 3

// Key says where the key for receipts is. It is never the key itself. Exactly one of the
// two is used; a Descriptor of 0 is none.
type Key struct {
	File       string
	Descriptor int
}

func (k Key) read(ctx context.Context, folder string) ([]byte, error) {
	if (k.File == "") == (k.Descriptor == 0) || k.File == "" && k.Descriptor < FirstDescriptor {
		return nil, ErrNoKey
	}
	var text []byte
	var err error
	if k.File == "" {
		text, err = privatefile.ReadDescriptor(ctx, k.Descriptor, maxKeyText)
	} else {
		text, err = readOutside(k.File, folder)
	}
	if errors.Is(err, privatefile.ErrTooLong) {
		return nil, ErrKey
	}
	if err != nil {
		return nil, fmt.Errorf("the receipt key: %w", err)
	}
	return parseKey(text)
}

func readOutside(path, folder string) ([]byte, error) {
	text, err := privatefile.Read(path, maxKeyText)
	if err != nil {
		return nil, err
	}
	inside, err := privatefile.Within(path, folder)
	if err == nil && inside {
		err = ErrKeyInside
	}
	return text, err
}

func parseKey(text []byte) ([]byte, error) {
	text = bytes.TrimRight(text, "\r\n")
	key, err := base64.StdEncoding.Strict().DecodeString(string(text))
	// The decoder skips line ends, so they are looked for here.
	if err != nil || bytes.ContainsAny(text, "\r\n") || receipt.CheckKey(key) != nil {
		return nil, ErrKey
	}
	return key, nil
}
