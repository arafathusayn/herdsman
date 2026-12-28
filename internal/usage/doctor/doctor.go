// Package doctor looks whether usage reporting works on this machine, and says for
// each thing that is in the way what a person does next. It changes nothing.
//
// This package owns what a check is and how checks run. The package checks has them,
// one file for each, and cmd/herdsman joins them with the machine.
package doctor

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// State is how a check went.
type State string

const (
	OK      State = "ok"
	Failed  State = "failed"
	Skipped State = "skipped" // there was nothing to look at, or it could not be
)

// Finding is one line of the result. It never holds a token, a secret or an email.
//
// JSON fields: check, org and address when it is about one, state ("ok", "failed" or
// "skipped"), detail, and next, the command that a person runs next.
type Finding struct {
	Check   string `json:"check"`
	Org     string `json:"org,omitempty"`
	Address string `json:"address,omitempty"`
	State   State  `json:"state"`
	Detail  string `json:"detail"`
	Next    string `json:"next,omitempty"`
}

// Check looks at one thing. Look has at least one finding, and does not have to name
// the check in it.
type Check interface {
	Name() string
	Look(ctx context.Context) []Finding
}

// Again is the next step when only another look helps.
const Again = "herdsman usage doctor"

// Run runs the checks beside each other, and returns what they find in their order.
// One that does not end within limit has failed, and nobody waits for it.
func Run(ctx context.Context, limit time.Duration, checks ...Check) []Finding {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	results := make([]chan []Finding, len(checks))
	for i, c := range checks {
		results[i] = make(chan []Finding, 1) // So that a late one can end.
		go func() { results[i] <- c.Look(ctx) }()
	}
	// A check that keeps to ctx says itself what took so long, a moment after its end.
	late := time.NewTimer(limit + time.Second)
	defer late.Stop()
	stopped := false
	var out []Finding
	for i, c := range checks {
		var found []Finding
		if !stopped {
			select {
			case found = <-results[i]:
			case <-late.C:
				stopped = true
			}
		}
		if stopped {
			select {
			case found = <-results[i]:
			default:
				found = []Finding{{State: Failed, Detail: fmt.Sprintf("it did not end within %v", limit), Next: Again}}
			}
		}
		for _, f := range found {
			f.Check = c.Name()
			out = append(out, shown(f))
		}
	}
	return out
}

// shown makes each part of a finding one line that a terminal shows as it is. A command
// cannot be quoted for that without being another one, so it is left out.
func shown(f Finding) Finding {
	f.Org, f.Address, f.Detail = oneLine(f.Org), oneLine(f.Address), oneLine(f.Detail)
	if oneLine(f.Next) != f.Next {
		f.Next = ""
		f.Detail += "; do it by hand: a name in the settings has a character that cannot be shown, so there is no command to copy"
	}
	return f
}

func oneLine(text string) string {
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(text)
	}
	return text
}

// AnyFailed says whether something is in the way.
func AnyFailed(all []Finding) bool {
	for _, f := range all {
		if f.State == Failed {
			return true
		}
	}
	return false
}

// Command is a command line for a shell. A word is quoted only when a shell would
// read it as something else.
func Command(words ...string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w
		if w == "" || strings.ContainsFunc(w, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@,+=%", r))
		}) {
			out[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}
