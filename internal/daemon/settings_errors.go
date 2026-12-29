package daemon

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/coreconfig"
	"github.com/arafathusayn/herdsman/sdk/config"
)

// The text of an error of the settings can quote what is in a file. Whoever asked may read
// that. The log and the events go further, so they get the text from here.

// settingsProblem is an error of the settings without any text of a file.
func settingsProblem(err error) error {
	if errors.Is(err, errSettingsHang) {
		return err
	}
	if limit, ok := errors.AsType[*ops.RetentionError](err); ok {
		return fmt.Errorf("retention.%s: want %s", limit.Key, limit.Want)
	}
	if unnamed, ok := errors.AsType[*repoconfig.UnnamedError](err); ok {
		return fmt.Errorf("%s has settings for single repositories, and it is not clear which are for this one; herdsman config show says why", unnamed.UserPath)
	}
	return errors.New(config.SafeError(err))
}

// viewProblem is why a view is not there, for the log and the event.
func viewProblem(err error) string {
	of, ok := errors.AsType[viewSettingsError](err)
	switch {
	case !ok:
		var failed viewError
		errors.As(err, &failed)
		return withoutPlaces(err, failed.places...).Error()
	case runtime.CodeOf(of.error) == "":
		return settingsProblem(of.error).Error()
	case of.Error() == runtime.CodeInvalidRuntimeConfig+": "+coreconfig.ErrTUIView.Error():
		return of.Error() // It is a fixed text.
	}
	return "the settings of [runtime] cannot be used; herdsman runtime doctor says why"
}

// errAway is an error that names a socket or a program of the settings, without the name.
var errAway = errors.New("a socket or a program that the settings of [runtime] name does not answer; herdsman runtime doctor shows them")

// errHerdrAway is the same for the server of Herdr, whose socket is no setting of [runtime].
var errHerdrAway = errors.New("the Herdr server does not answer; herdsman pause says why")

// namesPlace reports whether an error names one of these places, or the address of a connection.
func namesPlace(err error, places ...string) bool {
	_, connection := errors.AsType[*net.OpError](err)
	return connection || slices.ContainsFunc(places, func(place string) bool { return place != "" && strings.Contains(err.Error(), place) })
}

// withoutPlaces is an error that names none of these places, and no address of a connection.
func withoutPlaces(err error, places ...string) error {
	if namesPlace(err, places...) {
		return errAway
	}
	return err
}

// viewError is a view that failed, with the sockets and the program that it needs.
type viewError struct {
	error
	places []string
}

func (e viewError) Unwrap() error { return e.error }

// wakeProblem is why a queue was not written, for the event.
func wakeProblem(err error, socket string) error {
	safe := withoutPlaces(err, socket)
	if errors.Is(err, notice.ErrQueueNotReady) && !errors.Is(safe, notice.ErrQueueNotReady) {
		return fmt.Errorf("%w: %w", notice.ErrQueueNotReady, safe)
	}
	return safe
}

// reconcilerProblem is the line of the log about a reconciler that ended. The daemon's own
// socket is no setting.
func (c *coreRuntime) reconcilerProblem(endpoint string, err error) string {
	if endpoint == c.cfg.Socket {
		return fmt.Sprintf("herdr-core reconciler on %s: %v", endpoint, err)
	}
	return fmt.Sprintf("herdr-core reconciler on the socket of [runtime.core]: %v", withoutPlaces(err, endpoint))
}
