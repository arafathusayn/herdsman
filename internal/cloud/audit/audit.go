// Package audit says who did what, by which rule and when. It has room for ids only, so
// that a purge never has to change it.
package audit

import (
	"fmt"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

// Entry is one thing that was done.
type Entry struct {
	Actor, Action, Object string
	// Rule names the rule that allowed it.
	Rule string
	// At is in milliseconds since 1970.
	At int64
}

// Check refuses an entry with text in it.
func (e Entry) Check() error {
	if err := id.Check(e.Actor, e.Action, e.Object, e.Rule); err != nil {
		return fmt.Errorf("the audit holds ids only: %w", err)
	}
	return nil
}
