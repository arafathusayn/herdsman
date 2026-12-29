package cloud

import (
	"errors"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Code says what went wrong. It is the code of the herdsman.core.v1.Error that comes with
// each failure of a Cloud. Its spelling does not change, and new ones can come.
type Code string

const (
	// Denied is the answer for something that does not exist and for something that the
	// caller may not have. The two are never told apart.
	Denied Code = "denied"
	// NotSignedIn means that the person has to sign in again, whatever the reason.
	NotSignedIn Code = "not_signed_in"
	// ProofRefused means that the identity provider's token was not taken. A renewal token
	// that came with it stays good.
	ProofRefused Code = "proof_refused"
	// Invalid is a request that can never be right. The hint names the field.
	Invalid Code = "invalid"
	// Exists is a name or a repository that is taken already.
	Exists Code = "exists"
	// OperationReused is an operation_id that came before with another request.
	OperationReused Code = "operation_reused"
	// LastPlatformAdmin refuses what would leave the Cloud without one.
	LastPlatformAdmin Code = "last_platform_admin"
	// StillAdmin refuses to take a Project Admin out of the project before the role is gone.
	StillAdmin Code = "still_admin"
	// NotRemoved refuses to purge or take back a person who was not removed.
	NotRemoved Code = "not_removed"
	// ListChanged means that a page_token does not count any more. The list starts again.
	ListChanged Code = "list_changed"
	// TooMany means that the caller asks too often.
	TooMany Code = "too_many"
	// Full means that there is no room for new content. What takes rights or data away
	// still works.
	Full Code = "full"
	// Closed means that the Cloud was restored from a copy and is not open yet.
	Closed Code = "closed"
	// Unavailable is a trouble that can pass. Nothing was done.
	Unavailable Code = "unavailable"
	// Unimplemented means that this Cloud does not have the call. It can be an older one, or
	// have that part switched off. Nothing was done.
	Unimplemented Code = "unimplemented"
)

// binding is the code of the RPC binding that a failure goes out with.
var binding = map[Code]rpc.Code{
	Denied:            rpc.PermissionDenied,
	NotSignedIn:       rpc.Unauthenticated,
	ProofRefused:      rpc.Unauthenticated,
	Invalid:           rpc.InvalidArgument,
	Exists:            rpc.AlreadyExists,
	OperationReused:   rpc.FailedPrecondition,
	LastPlatformAdmin: rpc.FailedPrecondition,
	StillAdmin:        rpc.FailedPrecondition,
	NotRemoved:        rpc.FailedPrecondition,
	ListChanged:       rpc.Aborted,
	TooMany:           rpc.ResourceExhausted,
	Full:              rpc.Unavailable,
	Closed:            rpc.Unavailable,
	Unavailable:       rpc.Unavailable,
	Unimplemented:     rpc.Unimplemented,
}

// Codes gives every code, for a server or a test that has to know them all.
func Codes() map[Code]rpc.Code {
	all := make(map[Code]rpc.Code, len(binding))
	for code, on := range binding {
		all[code] = on
	}
	return all
}

// Failure is how a server says no. hint can be nil. Denied goes out with the same words and
// without a hint each time, so that nobody can tell what is behind it.
func Failure(code Code, message string, hint *cloudv1beta1.Hint) *rpc.Error {
	if code == Denied {
		message, hint = "it does not exist, or it is not yours", nil
	}
	on, known := binding[code]
	if !known {
		on = rpc.Unknown
	}
	failure := rpc.Errorf(on, "%s", message)
	// Neither message has a field that cannot be encoded, except for a text that is no
	// UTF-8, and then the code of the binding still goes out.
	_ = failure.AddDetail(&corev1.Error{Code: string(code), Message: message})
	if hint != nil {
		_ = failure.AddDetail(hint)
	}
	return failure
}

// CodeOf is what the Cloud said about a failed call. It is empty when the failure is not
// from a Cloud: no connection, a proxy, or a context that ended.
func CodeOf(err error) Code {
	var failure *rpc.Error
	var detail corev1.Error
	if errors.As(err, &failure) && failure.Detail(&detail) {
		return Code(detail.GetCode())
	}
	return ""
}

// RetryAfter is how long the Cloud asked to wait, or 0.
func RetryAfter(err error) time.Duration {
	var failure *rpc.Error
	var hint cloudv1beta1.Hint
	if errors.As(err, &failure) && failure.Detail(&hint) {
		return time.Duration(min(max(hint.GetRetryAfterMs(), 0), int64(24*time.Hour/time.Millisecond))) * time.Millisecond
	}
	return 0
}
