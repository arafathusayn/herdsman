// Package id makes and checks the ids of Herdsman Cloud. What keeps only ids, such as the
// audit and the receipts, checks them here, so that no title, name or email gets in.
package id

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
)

// ErrInvalid reports a value that is not an id.
var ErrInvalid = errors.New("not an id")

const longest = 200

// New returns a random id that starts with what it names, such as "person".
func New(what string) string { return what + "_" + strings.ToLower(rand.Text()) }

// Check says whether every value could be an id: of ours, of a task tool, or the issuer
// and subject of a person. It refuses an email and any text with a space.
func Check(values ...string) error {
	for _, v := range values {
		if v == "" || len(v) > longest || strings.ContainsFunc(v, outside) {
			// The value may be somebody's text, so it is not shown.
			return fmt.Errorf("a value of %d bytes is %w", len(v), ErrInvalid)
		}
	}
	return nil
}

func outside(r rune) bool {
	letter := 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
	return !letter && !strings.ContainsRune("_-.:/", r)
}
