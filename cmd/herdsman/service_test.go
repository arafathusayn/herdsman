package main

import (
	"errors"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	suggestv1 "github.com/arafathusayn/herdsman/sdk/suggest/v1"
	tracev1 "github.com/arafathusayn/herdsman/sdk/trace/v1"
)

// The verbs' tests call the real services in this process.
func init() {
	// No test asks the person's own daemon who is signed in.
	dialAuth = func() (daemonv1.AuthService, func(), error) { return nil, nil, errors.New("no daemon in a test") }
	dialCloudLink = func() (daemonv1beta1.CloudLinkService, func(), error) {
		return nil, nil, errors.New("no daemon in a test")
	}
	dialCloud = func() (client.Cloud, func(), error) { return client.Cloud{}, nil, errors.New("no daemon in a test") }
	dialSuggest = func() (suggestv1.SuggestService, func(), error) {
		return daemon.NewSuggestService(), func() {}, nil
	}
	dialTrace = func() (tracev1.TraceService, func(), error) {
		return daemon.NewTraceService(false), func() {}, nil
	}
}
