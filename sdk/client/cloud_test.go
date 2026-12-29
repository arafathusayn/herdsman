package client

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

type tripper func(*http.Request) (*http.Response, error)

func (f tripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type closing struct {
	io.Reader
	closed *bool
}

func (c closing) Close() error { *c.closed = true; return nil }

// Two first calls at once go out without a name, and somebody else signs in between them.
// Only the calls of one sign-in get an answer.
func TestOneCloudIsForOneSignIn(t *testing.T) {
	asked, second := make(chan string, 2), make(chan struct{})
	closed := false
	o := &oneSignIn{next: tripper(func(req *http.Request) (*http.Response, error) {
		who := req.URL.Host
		asked <- req.Header.Get(daemonv1beta1.HeaderCloudSignIn)
		if who == "ann" {
			<-second
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{daemonv1beta1.HeaderCloudSignIn: {who}}, Body: closing{strings.NewReader(""), &closed}}, nil
	})}
	send := func(who string) error {
		req, err := http.NewRequest(http.MethodPost, "http://"+who+"/", nil)
		if err != nil {
			return err
		}
		_, err = o.RoundTrip(req)
		return err
	}
	late := make(chan error)
	go func() { late <- send("ann") }()
	if name := <-asked; name != "" {
		t.Errorf("the first call names %q", name)
	}
	if err := send("bob"); err != nil || closed {
		t.Fatal(err, closed)
	}
	close(second)
	err := <-late
	if failure, ok := errors.AsType[*rpc.Error](err); !ok || failure.Code != rpc.FailedPrecondition || !closed {
		t.Errorf("%v, closed: %t", err, closed)
	}
	<-asked
	if err := send("bob"); err != nil || <-asked != "bob" {
		t.Error(err)
	}
}
