package main

import (
	"context"
	"time"

	"github.com/arafathusayn/herdsman/sdk/client"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// signInWait is how long a start can wait for the lines about the sign-ins. They
// need the settings and an answer of this machine, which takes milliseconds.
const signInWait = 500 * time.Millisecond

// dialAuth reaches the daemon through the SDK; tests replace it.
var dialAuth = func() (daemonv1.AuthService, func(), error) {
	sdk, err := client.Dial(client.Options{})
	if err != nil {
		return nil, nil, err
	}
	return sdk.Auth, sdk.Close, nil
}

// missingSignIns has a line for each organisation whose usage is not recorded,
// because nobody is signed in for it. Without usage reporting it asks nobody, and
// a daemon that gives no answer in time is no reason for a line.
func missingSignIns() []string {
	ctx, cancel := context.WithTimeout(context.Background(), signInWait)
	defer cancel()
	found := make(chan []string, 1)
	dial := dialAuth // The question can outlive this call.
	go func() { found <- askSignIns(ctx, dial) }()
	select {
	case lines := <-found:
		return lines
	case <-ctx.Done():
		return nil // Even a file can hang, on a network folder for one.
	}
}

func askSignIns(ctx context.Context, dial func() (daemonv1.AuthService, func(), error)) []string {
	settings, err := config.Load(config.Options{})
	if err != nil { // The commands that need the settings report it.
		return nil
	}
	if usage := settings.Config.GetUsage(); !usage.GetEnabled() || len(usage.GetOrgs()) == 0 {
		return nil
	}
	service, closeIt, err := dial()
	if err != nil {
		return nil
	}
	defer closeIt()
	got, err := service.Status(ctx, &daemonv1.AuthServiceStatusRequest{})
	if err != nil {
		return nil
	}
	var lines []string
	for _, s := range got.GetSignIns() {
		why := map[string]string{"signed_out": "nobody is signed in", "ended": "the sign-in has ended"}[s.GetState()]
		if why != "" {
			lines = append(lines, "usage for "+s.GetOrg()+" is not recorded, because "+why+"; run: herdsman auth login --org "+s.GetOrg())
		}
	}
	return lines
}
