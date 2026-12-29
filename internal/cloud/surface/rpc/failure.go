package rpc

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
)

// later is the hint for a trouble that can pass.
func later() *cloudv1beta1.Hint {
	return &cloudv1beta1.Hint{RetryAfterMs: guard.RetryAfter.Milliseconds()}
}

// busyFor is the hint for a caller who waited for their turn already. The SDK asks again by
// itself after a short hint.
const busyFor = 5 * time.Second

func wrongField(name string) error {
	return cloud.Failure(cloud.Invalid, name+" is missing or has the wrong form", &cloudv1beta1.Hint{Field: name})
}

// refuse writes what the guard decided in the form of the contract.
func refuse(w http.ResponseWriter, status int) {
	if status == http.StatusUnauthorized {
		binding.WriteError(w, cloud.Failure(cloud.NotSignedIn, "sign in again", nil))
		return
	}
	binding.WriteError(w, unavailable())
}

func unavailable() error {
	return cloud.Failure(cloud.Unavailable, "not available now, try again later", later())
}

// failure says no in the words of the contract. An error that is not listed goes to
// Trouble, and the caller hears only that it can work later: its text could hold anything.
func (o Options) failure(err error) error {
	var field decision.FieldError
	switch {
	case errors.Is(err, decision.ErrDenied), errors.Is(err, people.ErrNoPerson):
		return cloud.Failure(cloud.Denied, "", nil)
	case errors.As(err, &field):
		return wrongField(field.Field)
	case errors.Is(err, people.ErrComputer):
		return wrongField("computer_id")
	case errors.Is(err, people.ErrProofRefused):
		return cloud.Failure(cloud.ProofRefused, "the identity provider's token or the challenge was not taken", nil)
	case errors.Is(err, errUnfinished):
		return cloud.Failure(cloud.NotSignedIn, "the sign-in could not be finished, start it again", nil)
	case errors.Is(err, people.ErrNotSignedIn):
		return cloud.Failure(cloud.NotSignedIn, "sign in again", nil)
	case errors.Is(err, people.ErrNotRemoved):
		return cloud.Failure(cloud.NotRemoved, "the person has to be removed first", nil)
	case errors.Is(err, people.ErrOtherOrder):
		return cloud.Failure(cloud.OperationReused, "this operation_id came with another request", nil)
	case errors.Is(err, projects.ErrExists), errors.Is(err, clients.ErrExists):
		return cloud.Failure(cloud.Exists, "it exists already", nil)
	case errors.Is(err, projects.ErrStillAdmin):
		return cloud.Failure(cloud.StillAdmin, "the Project Admin has to be dismissed first", nil)
	case errors.Is(err, directory.ErrLastAdmin):
		return cloud.Failure(cloud.LastPlatformAdmin, "the last Platform Admin has to stay", nil)
	case errors.Is(err, decision.ErrListChanged):
		return cloud.Failure(cloud.ListChanged, "the list has changed, start again from the first page", nil)
	case errors.Is(err, o.Full), errors.Is(err, usage.ErrNoRoom):
		return cloud.Failure(cloud.Full, "there is no room for new content", later())
	case errors.Is(err, figures.ErrBusy):
		return cloud.Failure(cloud.Unavailable, "another list of usage is being read, try again later", &cloudv1beta1.Hint{RetryAfterMs: busyFor.Milliseconds()})
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err // The binding has a code for each.
	}
	o.Trouble(err)
	return unavailable()
}
