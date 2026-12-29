// Package intake is the address at which Herdsman Cloud takes usage reports. It joins the
// guard, which knows who sends, the reader of OTLP logs and the rules about usage. The
// answers are those of docs/adr/0050.
package intake

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/otlplogs"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// StoreFor gives the store as this person may write to it. A request can begin before an
// admin removes the person, so each write asks again, in the transaction that keeps the
// reports: people.Service.Confirm for the person, and the rights for usage.send. What those
// say is the error of the write.
type StoreFor func(who people.Subject) usage.ReportStore

// Route takes reports of the person of the credential. Nothing in a report can name
// another one.
func Route(store StoreFor, log *slog.Logger) guard.Route {
	in := &intake{store: store, log: log}
	return guard.Route{
		Method: http.MethodPost, Path: "/v1/logs", Rule: guard.Usage(string(access.UsageSend)), MaxBody: otlplogs.MaxBody,
		Handler: in.take,
	}
}

type intake struct {
	store  StoreFor
	log    *slog.Logger
	bodies bodies
}

func (in *intake) take(w http.ResponseWriter, r *http.Request, who people.Subject) {
	size := r.ContentLength
	if size < 0 || size > otlplogs.MaxBody { // No more than that is read.
		size = otlplogs.MaxBody
	}
	giveBack, err := in.bodies.hold(r.Context(), who.Person(), size)
	if err != nil {
		in.log.Warn("usage reports", "status", http.StatusServiceUnavailable, "why", err.Error())
		otlplogs.Later(err).Write(w)
		return
	}
	defer giveBack()
	var kept error
	answer := otlplogs.Take(r.Context(), r.Body, size, func(ctx context.Context, reports []usage.Report) (refused int, err error) {
		refused, kept = usage.NewReports(in.store(who)).Keep(ctx, who.Person(), reports)
		return refused, kept
	})
	switch {
	case errors.Is(kept, people.ErrProofRefused), errors.Is(kept, people.ErrNotSignedIn):
		guard.Refuse(w, kept)
		return
	case errors.Is(kept, access.ErrDenied):
		http.Error(w, "no access any more", http.StatusForbidden)
		return
	case errors.Is(kept, usage.ErrNoRoom):
		// The id is the Cloud's own. An admin finds the person by it, as in Reports.Rooms.
		in.log.Warn("usage reports wait: the room of a person is full", "person", who.Person())
	case answer.Err != nil:
		in.log.Warn("usage reports", "status", answer.Status, "why", answer.Err.Error())
	}
	answer.Write(w)
}
