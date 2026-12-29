package daemon

import (
	"errors"
	"fmt"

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
		return err.Error()
	case runtime.CodeOf(of.error) == "":
		return settingsProblem(of.error).Error()
	case of.Error() == runtime.CodeInvalidRuntimeConfig+": "+coreconfig.ErrTUIView.Error():
		return of.Error() // It is a fixed text.
	}
	return "the settings of [runtime] cannot be used; herdsman runtime doctor says why"
}
