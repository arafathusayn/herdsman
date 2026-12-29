package cloud

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"strings"

	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ErrMayBeDone is in every error of a change after which nobody knows whether the Cloud did
// it. Ask with errors.Is. A client repeats a call by itself, and once one try can have
// arrived, this stays, whatever a later try is told: CodeOf gives the code of that refusal,
// and it says nothing about the first try. The same request with the same operation_id
// brings the truth, or does the change now.
//
// Without it, a change that failed was not done.
var ErrMayBeDone = errors.New("the Cloud may have done it")

// mayBeDone is an error with ErrMayBeDone in it. Its text stays.
type mayBeDone struct{ error }

func (e mayBeDone) Is(target error) bool { return target == ErrMayBeDone }
func (e mayBeDone) Unwrap() error        { return e.error }

// unsure puts ErrMayBeDone into an error when a try of the request can have arrived.
func unsure(arrived bool, err error) error {
	if err == nil || !arrived || errors.Is(err, ErrMayBeDone) {
		return err
	}
	return mayBeDone{err}
}

// canHaveArrived says whether a Cloud can have the request after this end of one try.
func canHaveArrived(err error) bool {
	if err == nil {
		return false
	}
	var failure *rpc.Error
	if errors.As(err, &failure) {
		// With a code that is known here the Cloud itself said no. A server that says in this
		// protocol that it does not have the call did not do it either. A page with a 404 is
		// no such answer: a proxy can give it after the Cloud did the call.
		_, known := binding[CodeOf(err)]
		return !known && (failure.Code != rpc.Unimplemented || failure.Guessed())
	}
	var (
		certificate *tls.CertificateVerificationError
		record      tls.RecordHeaderError
		network     *net.OpError
	)
	return !errors.As(err, &certificate) && !errors.As(err, &record) && !(errors.As(err, &network) && network.Op == "dial")
}

// longestID is the most bytes of an id.
const longestID = 200

// IsID says whether a text has the form of the ids that a Cloud gives: 1 to 200 ASCII
// letters, digits and "_-.:/". No email address has it.
func IsID(text string) bool {
	return text != "" && len(text) <= longestID && !strings.ContainsFunc(text, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("_-.:/", r))
	})
}

// checked sends one call and looks whether its answer has what it needs.
func checked[Req, Res proto.Message](ctx context.Context, call func(context.Context, Req) (Res, error), req Req) (Res, error) {
	var none Res
	_, order := any(req).(interface{ GetOperationId() string })
	if order {
		if _, err := proto.Marshal(req); err != nil {
			return none, err // It cannot go out.
		}
	}
	res, err := call(ctx, req)
	if err == nil && !isWhole(req.ProtoReflect(), res.ProtoReflect(), order) {
		err = errAnswer
	}
	if err == nil {
		return res, nil
	}
	// The http.Client puts what comes from below into a *url.Error, and there the retrier has
	// decided. Any other error is about an answer that has come.
	var below *url.Error
	return none, unsure(order && !errors.As(err, &below), err)
}

// isWhole looks for the parts that the answer to a change has to have, and at every id. What
// is changed and has an id in the request has the same one in the answer. What has a name
// comes with it.
func isWhole(req, res protoreflect.Message, order bool) bool {
	fields := res.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		if !order || f.IsList() || f.Kind() != protoreflect.MessageKind {
			continue
		}
		if !res.Has(f) {
			return false
		}
		asked, id := req.Descriptor().Fields().ByName(f.Name()+"_id"), f.Message().Fields().ByName("id")
		if name := f.Message().Fields().ByName("name"); name != nil && res.Get(f).Message().Get(name).String() == "" {
			return false
		}
		if asked != nil && id != nil && req.Get(asked).String() != res.Get(f).Message().Get(id).String() {
			return false
		}
	}
	return hasGoodIDs(res)
}

// hasGoodIDs looks at every id in a message. One alone can be empty, when the server does
// not know its clock.
func hasGoodIDs(m protoreflect.Message) bool {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		switch {
		case f.Kind() == protoreflect.MessageKind && f.IsList():
			for j := range m.Get(f).List().Len() {
				if !hasGoodIDs(m.Get(f).List().Get(j).Message()) {
					return false
				}
			}
		case f.Kind() == protoreflect.MessageKind && !f.IsMap():
			if m.Has(f) && !hasGoodIDs(m.Get(f).Message()) {
				return false
			}
		case f.Kind() == protoreflect.StringKind && !f.IsList() && (f.Name() == "id" || strings.HasSuffix(string(f.Name()), "_id")):
			if id := m.Get(f).String(); !IsID(id) && !(id == "" && f.Name() == "clock_run_id") {
				return false
			}
		}
	}
	return true
}
