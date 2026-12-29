// Package keyfile reads the master key from where the owner of a server put it: a private
// file away from the data, or a descriptor that the caller opened. There is no way to give
// it in an argument, in the environment or in a setting, because others can read those.
package keyfile

import (
	"context"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

// maxText leaves room for a line end, and is enough to see that a file is a wrong one.
const maxText = 256

var (
	// ErrNotPrivate says what the file has to be.
	ErrNotPrivate = errors.New("the file with the master key has to be a regular file and no link, belong to this user or to root, and be closed to everybody else (chmod 600)")
	// ErrBesideData says why the place is wrong.
	ErrBesideData = errors.New("the master key lies in the folder of the data; a copy of that folder would open every key in it")
	// ErrUnread hides the reason, which could name a file.
	ErrUnread = errors.New("the master key cannot be read")
)

// Read reads the master key from a file outside the folder of the data.
func Read(path, data string) (vault.MasterKey, error) {
	text, err := privatefile.Read(path, maxText)
	if err != nil {
		return parse(nil, err)
	}
	beside, err := privatefile.Within(path, data)
	if err != nil {
		return vault.MasterKey{}, ErrUnread
	}
	if beside {
		return vault.MasterKey{}, ErrBesideData
	}
	return parse(text, nil)
}

// ReadDescriptor reads the master key from an open descriptor to its end, and closes it.
// It gives up when ctx is done, or when the end does not come.
func ReadDescriptor(ctx context.Context, fd int) (vault.MasterKey, error) {
	return parse(privatefile.ReadDescriptor(ctx, fd, maxText))
}

func parse(text []byte, err error) (vault.MasterKey, error) {
	switch {
	case errors.Is(err, privatefile.ErrNotPrivate):
		return vault.MasterKey{}, ErrNotPrivate
	case errors.Is(err, privatefile.ErrTooLong):
		return vault.MasterKey{}, vault.ErrMasterKey
	case err != nil:
		return vault.MasterKey{}, ErrUnread
	}
	return vault.ParseMasterKey(text)
}
