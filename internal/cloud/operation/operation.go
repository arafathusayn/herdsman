// Package operation lets a computer send a command again when it did not hear the answer.
// The second one changes nothing and finds the ids of the first result.
package operation

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

// ErrReused reports an operation id that came again with another request.
var ErrReused = errors.New("this operation id was used for another request")

// Operation is one command of a person's computer.
type Operation struct {
	Person, Computer, ID string
	// Digest is that of the whole request.
	Digest []byte
}

// New names the command that request holds.
func New(person, computer, operation string, request []byte) (Operation, error) {
	digest := sha256.Sum256(request)
	o := Operation{Person: person, Computer: computer, ID: operation, Digest: digest[:]}
	return o, o.check()
}

func (o Operation) check() error {
	if len(o.Digest) != sha256.Size {
		return fmt.Errorf("the digest of an operation has %d bytes, want %d", len(o.Digest), sha256.Size)
	}
	return id.Check(o.Person, o.Computer, o.ID)
}

// Log keeps operations in the transaction that does them.
type Log interface {
	// Operation returns the results of o, and no digest for a new one. The digest is that of
	// o when the request is the same, and another one when it is not.
	Operation(o Operation) (digest []byte, results []string, err error)
	KeepOperation(o Operation, results []string) error
}

// Once does what o asks for unless it was done before. Both ways it returns the ids of
// the result, and never a stored text: the caller may no longer be allowed to see it.
func Once(log Log, o Operation, do func() ([]string, error)) (results []string, repeated bool, err error) {
	if err := o.check(); err != nil {
		return nil, false, err
	}
	digest, results, err := log.Operation(o)
	if err != nil {
		return nil, false, err
	}
	if digest != nil {
		if !bytes.Equal(digest, o.Digest) {
			return nil, false, ErrReused
		}
		return results, true, nil
	}
	if results, err = do(); err != nil {
		return nil, false, err
	}
	if err := id.Check(results...); err != nil {
		return nil, false, err
	}
	return results, false, log.KeepOperation(o, results)
}
