package rpc

import "errors"

// NotRunning is what a person is told when no daemon listens.
const NotRunning = "the daemon is not running; start it with: herdsman daemon start"

// NotRunningError is a call that was never sent: the daemon's socket does not
// exist or refused the connection. A daemon that fails once a call is on its way
// gives another error.
type NotRunningError struct {
	// Socket is the path that was tried.
	Socket string
	// Err is the failed dial, a *net.OpError.
	Err error
}

func (e *NotRunningError) Error() string { return NotRunning + " (socket " + e.Socket + ")" }

func (e *NotRunningError) Unwrap() error { return e.Err }

// CallError is the error of http.Client.Do as a caller should see it. The method
// and the URL that http.Client puts in front say nothing about a daemon that is
// not running, so a *NotRunningError comes out alone; any other error is
// unchanged.
func CallError(err error) error {
	var down *NotRunningError
	if errors.As(err, &down) {
		return down
	}
	return err
}
