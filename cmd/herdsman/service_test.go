package main

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	suggestv1 "github.com/arafathusayn/herdsman/sdk/suggest/v1"
	tracev1 "github.com/arafathusayn/herdsman/sdk/trace/v1"
)

// testOwnDaemon lets a process of a test sign in through a daemon. Its test gives it a home
// and service managers of its own.
const testOwnDaemon = "HERDSMAN_TEST_OWN_DAEMON"

// The verbs' tests call the real services in this process.
func init() {
	// No test asks the person's own daemon who is signed in.
	dialAuth = func() (daemonv1.AuthService, func(), error) { return nil, nil, errors.New("no daemon in a test") }
	if os.Getenv(testOwnDaemon) == "" {
		helloDaemon = func(context.Context) error { return errors.New("no daemon in a test") }
		upPreview = func() error { return daemonAdvice().Unasked() } // Without the service manager.
		ensureDaemon = func(context.Context, io.Writer) error { return errors.New("no daemon in a test") }
		dialCloudLink = func() (daemonv1beta1.CloudLinkService, func(), error) {
			return nil, nil, errors.New("no daemon in a test")
		}
	}
	dialCloud = func() (client.Cloud, func(), error) { return client.Cloud{}, nil, errors.New("no daemon in a test") }
	dialSuggest = func() (suggestv1.SuggestService, func(), error) {
		return daemon.NewSuggestService(), func() {}, nil
	}
	dialTrace = func() (tracev1.TraceService, func(), error) {
		return daemon.NewTraceService(false), func() {}, nil
	}
}
