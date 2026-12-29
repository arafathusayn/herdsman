package checks

import (
	"slices"
	"strings"
)

// troubles are the words by which this package knows what others say went wrong: the
// daemon, a sign-in provider, or an address. What comes after such words can have a value
// of the settings or of a token in it, so it is never shown. Of several that fit, the first
// one counts. Those that end in a space are shown with the number behind them.
var troubles = []string{
	// The reports to an address.
	"this account cannot be used here",
	"there is no token for the reports",
	"the reports that wait cannot be read",
	"the reports that wait are of another person than the sign-in",
	"the answer to a report cannot be noted",
	"the address cannot take reports now",
	"the address cannot be reached: it refuses the connection",
	"the address cannot be reached: its name is not known",
	"the address did not answer in time",
	"the address cannot be trusted: its certificate is not good",
	"the connection to the address failed",
	"the address left it out of a success",
	"status ",
	// The daemon's port.
	"the settings cannot be read",
	"the sign-in cannot be read",
	"the reports that wait cannot be checked",
	"the receiver cannot open its port, so nothing is reported",
	// A sign-in provider.
	"its name was not found",
	"its certificate is not trusted",
	"it did not answer in time",
	"the connection failed",
	"the provider answered ",
	"the provider's answer cannot be read",
	inDescription,
	"it has to begin with https",
	"it is not a plain address",
}

// inDescription is about an address that the provider names, and not about the one that the
// settings have for the provider.
const inDescription = "an address in the provider's description"

// Troubles returns the words that the doctor knows.
func Troubles() []string { return slices.Clone(troubles) }

// known returns the part of a text that is safe to show, or otherwise when the text says
// nothing that is known.
func known(text, otherwise string) string {
	for _, words := range troubles {
		_, rest, found := strings.Cut(text, words)
		if !found {
			continue
		}
		if !strings.HasSuffix(words, " ") {
			return words
		}
		if number := status3(rest); number != "" {
			return words + number
		}
	}
	return otherwise
}

// status3 is the HTTP status that a text begins with, or empty.
func status3(text string) string {
	digit := func(r rune) bool { return r >= '0' && r <= '9' }
	number := text[:len(text)-len(strings.TrimLeftFunc(text, digit))]
	if len(number) != 3 {
		return ""
	}
	return number
}
