package main

import (
	"net/http"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/googleid"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/systemclock"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// cloudOutside is what a server of the Cloud takes from outside the process: the time and
// the keys of Google. A test builds the program with another version of this file. There
// is no setting for it, because whoever could name other keys could sign in as anybody.
func cloudOutside() (people.Clock, googleid.Fetch, error) {
	clock, err := systemclock.New()
	return clock, googleid.Published(http.Client{}), err
}

// cloudGoogle is the way to Google for the codes of sign-ins in a browser.
func cloudGoogle() http.Client { return http.Client{} }
