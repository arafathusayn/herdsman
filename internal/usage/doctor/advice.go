package doctor

import "fmt"

// TriesAgain is what a person hears who has to do nothing yet, because a refusal of a
// sign-in that is still good often passes.
const TriesAgain = "herdsman tries again by itself, normally in about an hour, while the daemon runs and usage reporting is on"

// QueueFull is what a full queue does.
const QueueFull = "While the queue is full, a new report takes the place of the oldest one that waits"

// SignInCosts says what a new sign-in of the same person deletes, when so many reports about
// their own account wait. It is empty when that is nothing, or when it is not known.
func SignInCosts(personal int64) string {
	switch {
	case personal <= 0:
		return ""
	case personal == 1:
		return "a new sign-in deletes the 1 report about your own account that waits"
	}
	return fmt.Sprintf("a new sign-in deletes the %d reports about your own account that wait at all addresses", personal)
}
