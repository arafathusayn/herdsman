package cloud

import (
	"context"
	"crypto/tls"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"time"

	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const (
	tries     = 4
	firstWait = 500 * time.Millisecond
	// longestWait is the longest that a call waits by itself. When the Cloud asks for
	// more, the caller gets the failure and decides.
	longestWait = 10 * time.Second
)

// retrier sends a request again after a trouble that can pass. It sends the same bytes,
// so the operation_id stays, and a change that was made already is not made twice.
type retrier struct{ next http.RoundTripper }

func (r *retrier) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
	for try := 1; ; try++ {
		out := req.Clone(req.Context())
		if req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			out.Body = body
		}
		res, err := r.next.RoundTrip(out)
		if err == nil || try == tries || !canPass(err, worksOnce[req.URL.Path]) {
			return res, err
		}
		wait := firstWait << (try - 1)
		wait = max(RetryAfter(err), wait/2+rand.N(wait/2))
		if end, ok := req.Context().Deadline(); wait > longestWait || ok && time.Until(end) <= wait {
			return nil, err
		}
		if pause(req.Context(), wait) != nil {
			return nil, err
		}
	}
}

func pause(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// canPass says whether the same request can do better later. A request with a token that
// works once goes out again only when it is certain that it was not used: nobody was
// reached, or the Cloud itself said that nothing was done.
func canPass(err error, once bool) bool {
	var failure *rpc.Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case rpc.Unavailable:
			return !once || CodeOf(err) != ""
		case rpc.ResourceExhausted: // Without a code it is a request that is too large.
			return CodeOf(err) == TooMany
		}
		return false
	}
	var certificate *tls.CertificateVerificationError
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &certificate) {
		return false
	}
	var network *net.OpError
	return !once || errors.As(err, &network) && network.Op == "dial"
}
