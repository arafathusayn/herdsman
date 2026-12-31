package daemon

import (
	"errors"
	"fmt"
	"os"
)

// Ensured is what Ensure says beforehand that it will do, because no daemon runs.
type Ensured int

const (
	SaysNothing Ensured = iota // so far it only looked and waited
	Installs                   // it makes the service file, and starts the service
	Starts                     // the service file is there, and it starts the service
)

// Fact is what a command knows about something that it can have done.
type Fact int

const (
	FactNo      Fact = iota // it surely did not do it
	FactYes                 // it did it, or the service manager accepted the order for it
	FactUnknown             // it asked for it, and got no answer that tells
)

// EnsureOutcome is what Ensure did, also when it ended with an error. Each field is what was
// seen, and none is concluded from another one: a daemon that answers does not say who
// started it.
type EnsureOutcome struct {
	Announced Ensured
	File      string // the service file's place
	Made      bool   // this command put the service file there
	Enabled   Fact   // whether this command made the service start at each login
	Started   Fact   // whether this command started the service
	// Another says that the daemon that answers is not of this command, which had asked for
	// no start when it saw it.
	Another bool
	// Leftovers are the failures to remove a temporary file, of every try.
	Leftovers []error
}

// asked reports whether the service manager was asked to change something.
func (o *EnsureOutcome) asked() bool { return o.Enabled != FactNo || o.Started != FactNo }

// asAnnounced reports whether all was done that was said beforehand.
func (o *EnsureOutcome) asAnnounced() bool {
	return o.Announced == SaysNothing || o.Made == (o.Announced == Installs) && o.Enabled == FactYes && o.Started == FactYes
}

// tidy removes a temporary file. One that is gone already is fine.
func (o *EnsureOutcome) tidy(name string) {
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		o.Leftovers = append(o.Leftovers, err)
	}
}

// Words are the outcome for a person, beside the announcement and err, which Ensure returned
// with it: what this command did, unless that is just what it announced, and what it left.
func (o *EnsureOutcome) Words(err error, command func(verb string) string) (lines []string) {
	if err != nil || !o.asAnnounced() {
		lines = append(lines, o.deeds(err, command))
	}
	for _, left := range o.Leftovers {
		lines = append(lines, fmt.Sprintf("a temporary file was not removed: %v", left))
	}
	return lines
}

func (o *EnsureOutcome) deeds(err error, command func(verb string) string) string {
	var text string
	switch {
	case o.Made:
		text = fmt.Sprintf("this command made the service file %s, which stays. %s", o.File, o.service("It", err))
		if o.Another {
			text += ". Somebody else started the daemon"
		}
	case !o.asked() && o.Another:
		text = "somebody else started the daemon meanwhile, so this command installed and started nothing"
	case !o.asked():
		text = "this command installed and started nothing"
	case o.Announced == Installs:
		// What was announced as the way back would take away somebody else's file.
		text = fmt.Sprintf("somebody else made the service file %s meanwhile. %s", o.File, o.service("This command", err))
		if o.Started != FactNo {
			text += ". To stop it, run " + command("stop")
		}
	default:
		text = o.service("this command", err)
	}
	if err != nil && (o.Enabled == FactUnknown || o.Started == FactUnknown) {
		text += ". Look at it with: " + command("status")
	}
	return text
}

// service says what happened to the service, in a sentence about who, which is this command.
func (o *EnsureOutcome) service(who string, err error) string {
	if o.Enabled == FactYes && o.Started == FactYes {
		// Another command can have asked for the same first.
		return "The service manager accepted this command's request to enable and start the service"
	}
	return who + " " + o.did(err)
}

func (o *EnsureOutcome) did(err error) string {
	switch {
	case !o.asked():
		return "did not enable or start the service"
	case o.Enabled == FactUnknown && o.Started == FactNo:
		return "may have enabled the service, and did not start it"
	case o.Enabled == FactUnknown:
		return "may have enabled and started the service"
	case o.Started == FactUnknown:
		return "enabled the service, and may have started it"
	case err == nil:
		return "enabled the service, which somebody else had started"
	}
	return "enabled the service, and did not start it"
}
