package client

import (
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// DialCloudLink prepares a client of the daemon's sign-in at a Herdsman Cloud. It opens no
// connection. done frees what it holds.
//
// It is a beta, as its contract is, and can change between minor releases. So it is no
// field of Client.
func DialCloudLink(options Options) (link daemonv1beta1.CloudLinkService, done func(), err error) {
	hc, transport, err := dial(options)
	if err != nil {
		return nil, nil, err
	}
	return daemonv1beta1.NewCloudLinkServiceClient(hc, base), transport.CloseIdleConnections, nil
}
