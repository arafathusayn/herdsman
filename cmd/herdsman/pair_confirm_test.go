package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/client"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const (
	tuiPairHalt  = "the pair is left pending: confirm the identities on the terminal; run: x; then: herdsman up harbor --continue"
	corePairHalt = "the pair is left pending: confirm the execution identities (c1); run herdsman resume harbor from a terminal"
)

// pairRoutes is a route halted at a manual pair until a call carries the
// confirmed checksum.
type pairRoutes struct {
	daemonv1.RouteService
	reason    string
	confirmed string
}

func (r *pairRoutes) Get(context.Context, *daemonv1.RouteServiceGetRequest) (*daemonv1.RouteServiceGetResponse, error) {
	start := &daemonv1.RouteStart{Route: &corev1.RouteId{Value: "harbor"}, State: "stopped", Reason: r.reason, Pair: &daemonv1.PairStatus{Checksum: "c1"}}
	if r.confirmed == "c1" {
		start.State, start.Reason, start.Pair.Approved = "done", "", true
	}
	return &daemonv1.RouteServiceGetResponse{Start: start}, nil
}

func (r *pairRoutes) Up(_ context.Context, q *daemonv1.UpRequest) (*daemonv1.UpResponse, error) {
	r.confirmed = q.GetCaller().GetConfirmedChecksum()
	return &daemonv1.UpResponse{}, nil
}

func (r *pairRoutes) Resume(_ context.Context, q *daemonv1.RouteServiceResumeRequest) (*daemonv1.RouteServiceResumeResponse, error) {
	r.confirmed = q.GetCaller().GetConfirmedChecksum()
	return &daemonv1.RouteServiceResumeResponse{Result: &daemonv1.RouteControl{State: "done"}}, nil
}

func answerPair(t *testing.T, yes bool, err error) *int {
	t.Helper()
	old, asked := confirmPair, 0
	t.Cleanup(func() { confirmPair = old })
	confirmPair = func(*daemonv1.RouteStart) (bool, error) { asked++; return yes, err }
	return &asked
}

// The start was journaled with a manual pair; a later call does not have to say
// so again.
func TestAContinuedStartAsksForItsManualPair(t *testing.T) {
	for _, reason := range []string{tuiPairHalt, corePairHalt} {
		asked := answerPair(t, true, nil)
		routes := &pairRoutes{reason: reason}
		req := &daemonv1.UpRequest{Route: &corev1.RouteId{Value: "harbor"}, Continue: true, Caller: &daemonv1.UpCaller{}}
		var stdout, stderr bytes.Buffer
		if _, code := upFollow(context.Background(), &client.Client{Route: routes}, req, &stdout, &stderr); code != 0 || *asked != 1 || routes.confirmed != "c1" {
			t.Errorf("%s: code %d, asked %d, confirmed %q: %s", reason, code, *asked, routes.confirmed, &stderr)
		}
	}
	asked := answerPair(t, true, nil)
	routes := &pairRoutes{reason: "the pair is left pending: no caller is known to attest"}
	req := &daemonv1.UpRequest{Route: &corev1.RouteId{Value: "harbor"}, PairManual: true, Caller: &daemonv1.UpCaller{}}
	if _, code := upFollow(context.Background(), &client.Client{Route: routes}, req, &bytes.Buffer{}, &bytes.Buffer{}); code == 0 || *asked != 0 {
		t.Errorf("another halt asked for the pair: code %d, asked %d", code, *asked)
	}
}

func TestAResumeAsksForItsManualPairOnBothBackends(t *testing.T) {
	halted := func(reason string) *daemonv1.RouteControl {
		return &daemonv1.RouteControl{State: "stopped", Reason: reason}
	}
	id := &corev1.RouteId{Value: "harbor"}
	for _, reason := range []string{tuiPairHalt, corePairHalt} {
		if !asksForPair(halted(reason).GetReason()) {
			t.Errorf("not a question for a person: %s", reason)
		}
	}
	routes := &pairRoutes{reason: tuiPairHalt}
	sdk := &client.Client{Route: routes}
	answerPair(t, true, nil)
	if res, err := resumeConfirmed(context.Background(), resumeVerb, sdk, id, "/r", controlFlags{}, halted(tuiPairHalt)); err != nil || res.GetState() != "done" || routes.confirmed != "c1" {
		t.Errorf("yes: %v %v, confirmed %q", res, err, routes.confirmed)
	}
	routes.confirmed = ""
	answerPair(t, false, nil)
	if res, err := resumeConfirmed(context.Background(), resumeVerb, sdk, id, "/r", controlFlags{}, halted(tuiPairHalt)); err != nil || res.GetState() != "stopped" || routes.confirmed != "" {
		t.Errorf("no: %v %v, confirmed %q", res, err, routes.confirmed)
	}
	answerPair(t, false, errors.New("no terminal"))
	if _, err := resumeConfirmed(context.Background(), resumeVerb, sdk, id, "/r", controlFlags{}, halted(tuiPairHalt)); err == nil {
		t.Error("a resume without a terminal hid why it did not ask")
	}
}
