package client

import (
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// Cloud calls the Herdsman Cloud that the person of this installation is signed in to,
// through the daemon, which keeps the session. No program gets a token.
type Cloud struct {
	// Link is the sign-in itself.
	Link daemonv1beta1.CloudLinkService
	// People is the Cloud's own service. The Cloud decides what the person may do.
	People cloudv1beta1.PeopleService
}

// DialCloud prepares the calls. It opens no connection. done frees what it holds.
//
// It is a beta, as DialCloudLink is.
func DialCloud(options Options) (cloud Cloud, done func(), err error) {
	hc, transport, err := dial(options)
	if err != nil {
		return Cloud{}, nil, err
	}
	return Cloud{
		Link:   daemonv1beta1.NewCloudLinkServiceClient(hc, base),
		People: cloudv1beta1.NewPeopleServiceClient(hc, base),
	}, transport.CloseIdleConnections, nil
}
