//go:build !darwin && !linux

package gitrefs

import "time"

// bornAt knows nothing: no such call is wired up on this platform.
func bornAt(string) time.Time { return time.Time{} }
