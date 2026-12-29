package cloudlink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Services is what a signed-in person can ask of their Cloud. The sign-in itself is not in
// it, and nothing here gives a token.
type Services struct {
	People   cloudv1beta1.PeopleService
	Projects cloudv1beta1.ProjectService
}

// Ask sends one call to the Cloud as whoever is signed in at this moment. of picks the
// service, and call is a method of it. The Cloud decides whether the person may do it.
// Without a sign-in it opens no connection.
//
// The call is about that sign-in alone. When it does not count any more at the end, the
// call is stopped and its answer is given to nobody, because somebody else can be signed in
// by then. For the same reason it is not sent again.
//
// name is what the caller knows that sign-in by, from the call before, or empty for the
// first call. When another one counts by now, the call does not go out. An order needs a
// name, so nobody gives one without having seen as whom. as is the name for the next call,
// or empty when the call was for nobody.
//
// An error has the code of the Cloud and none of its words. An error without a code of the
// Cloud, and one that says that nobody is signed in, can come after the Cloud has done what
// it was asked. rpc.FailedPrecondition without a code says that nothing went out.
func Ask[Service, Req, Res any](ctx context.Context, l *Link, name string, of func(Services) Service, call func(Service, context.Context, Req) (Res, error), req Req) (res Res, as string, err error) {
	var none Res
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	lg, _, err := l.signedIn(ctx)
	if err != nil {
		return none, "", err
	}
	_, order := any(req).(interface{ GetOperationId() string })
	switch {
	case lg == nil && name != "":
		return none, "", rpc.Errorf(rpc.FailedPrecondition, "the sign-in has ended meanwhile; nothing more was done")
	case lg == nil:
		return none, "", failed(cloud.NotSignedIn, words[cloud.NotSignedIn], nil)
	case name != "" && name != nameOf(lg):
		return none, "", rpc.Errorf(rpc.FailedPrecondition, "another sign-in has taken the place of this one meanwhile; nothing more was done")
	case order && name == "":
		return none, nameOf(lg), rpc.Errorf(rpc.FailedPrecondition, "a change has to name the sign-in that it is for; read something first")
	}
	defer context.AfterFunc(lg.ctx, cancel)()
	res, err = call(of(Services{People: lg.client.People, Projects: lg.client.Projects}), ctx, req)
	if !l.counts(lg) {
		return none, "", failed(cloud.NotSignedIn, "the sign-in that this was asked with has ended", nil)
	}
	if err != nil {
		return none, nameOf(lg), inOurWords(err)
	}
	return res, nameOf(lg), nil
}

// nameOf is what others know a sign-in by. The id itself is a part of the name of an item
// in the keychain, and stays here.
func nameOf(lg *login) string {
	sum := sha256.Sum256([]byte("the name of a sign-in " + lg.id))
	return hex.EncodeToString(sum[:16])
}

var words = map[cloud.Code]string{
	cloud.Denied:            "it does not exist at the Cloud, or you may not do this",
	cloud.NotSignedIn:       "nobody is signed in to a Cloud, or the sign-in has ended",
	cloud.ProofRefused:      "the Cloud did not take the proof of who this is",
	cloud.Invalid:           "the Cloud says that the request can never be right",
	cloud.Exists:            "it exists already",
	cloud.OperationReused:   "this operation id came before with another request",
	cloud.LastPlatformAdmin: "this is the last admin of the Cloud, and one has to stay",
	cloud.StillAdmin:        "this person is still an admin of the project",
	cloud.NotRemoved:        "this person has not been removed",
	cloud.ListChanged:       "the list has changed in between",
	cloud.TooMany:           "the Cloud was asked too often; nothing was done",
	cloud.Full:              "the Cloud has no room for anything new; nothing was done",
	cloud.Closed:            "the Cloud was restored from a copy and is not open yet; nothing was done",
	cloud.Unavailable:       "the Cloud cannot work right now; nothing was done",
}

// inOurWords keeps what a Cloud or a proxy wrote away from terminals and logs.
func inOurWords(err error) error {
	code := cloud.CodeOf(err)
	if text := words[code]; text != "" {
		var hint *cloudv1beta1.Hint
		if after := cloud.RetryAfter(err); after > 0 {
			hint = &cloudv1beta1.Hint{RetryAfterMs: after.Milliseconds()}
		}
		return failed(code, text, hint)
	}
	var failure *rpc.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return rpc.Errorf(rpc.DeadlineExceeded, "the Cloud did not answer in time")
	case errors.Is(err, context.Canceled):
		return rpc.Errorf(rpc.Canceled, "the call was stopped")
	case errors.As(err, &failure) && failure.Code == rpc.Unimplemented:
		return rpc.Errorf(rpc.Unimplemented, "this Cloud cannot do that; its herdsman may be older")
	case errors.As(err, &failure):
		return rpc.Errorf(rpc.Unknown, "the answer was not one that this herdsman knows")
	}
	return rpc.Errorf(rpc.Unavailable, "%s", said(err))
}

func failed(code cloud.Code, text string, hint *cloudv1beta1.Hint) error {
	failure := cloud.Failure(code, text, hint)
	failure.Message = text // Failure has words of its own for one code.
	return failure
}
