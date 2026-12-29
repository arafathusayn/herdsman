// Package client connects to the local herdsman daemon through the SDK alone.
package client

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	suggestv1 "github.com/arafathusayn/herdsman/sdk/suggest/v1"
	tracev1 "github.com/arafathusayn/herdsman/sdk/trace/v1"
)

// base is the URL host of every call; the socket decides where it goes.
const base = "http://herdsman"

// Options says how to reach the daemon. The zero value finds it the way the
// herdsman command does.
type Options struct {
	// Socket is the daemon's socket; empty finds it from the environment.
	Socket string
	// Getenv reads the environment; nil means os.Getenv.
	Getenv func(string) string
	// Header is sent with every call.
	Header http.Header
	// CallHeader, when set, is asked for headers on every call, with that
	// call's context. It suits an identity that can change between calls. Its
	// names replace the same names in Header.
	CallHeader func(context.Context) http.Header
}

// callHeaders adds a call's own headers on the way to the socket.
type callHeaders struct {
	next   http.RoundTripper
	header func(context.Context) http.Header
}

// RoundTrip implements http.RoundTripper.
func (t *callHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	for name, values := range t.header(req.Context()) {
		out.Header[http.CanonicalHeaderKey(name)] = values
	}
	return t.next.RoundTrip(out)
}

// Client holds one service client per daemon service.
type Client struct {
	Message daemonv1.MessageService
	Ops     daemonv1.OpsService
	Ledger  daemonv1.LedgerService
	Route   daemonv1.RouteService
	Project daemonv1.ProjectService
	Suggest suggestv1.SuggestService
	Trace   tracev1.TraceService
	Task    daemonv1.TaskService
	Runtime daemonv1.RuntimeService
	Auth    daemonv1.AuthService
	Usage   daemonv1.UsageService
	Config  configv1.ConfigService

	http *http.Client
}

// SocketPath is the daemon's socket: under HERDSMAN_STATE_DIR when it is set,
// then HERDSMAN_PRIVATE_HOME, otherwise under ~/.herdsman-private.
func SocketPath(getenv func(string) string) (string, error) {
	home := getenv("HERDSMAN_STATE_DIR")
	if home == "" {
		home = getenv("HERDSMAN_PRIVATE_HOME")
	}
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(user, ".herdsman-private")
	}
	return filepath.Join(home, "run", "daemon.sock"), nil
}

// Dialer connects to the daemon's socket whatever address it is asked for, for
// an http.Transport. A socket that is missing or refuses the connection is a
// *rpc.NotRunningError; any other failure is the dial's own error.
func Dialer(socket string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "unix", socket)
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, &rpc.NotRunningError{Socket: socket, Err: err}
		}
		return conn, err
	}
}

// Dial prepares a client. It opens no connection, so a daemon that is not
// running shows up as the first call's error, a *rpc.NotRunningError.
func Dial(options Options) (*Client, error) {
	hc, transport, err := dial(options)
	if err != nil {
		return nil, err
	}
	return &Client{
		Message: daemonv1.NewMessageServiceClient(hc, base),
		Ops:     daemonv1.NewOpsServiceClient(hc, base),
		Ledger:  daemonv1.NewLedgerServiceClient(hc, base),
		Route:   daemonv1.NewRouteServiceClient(hc, base),
		Project: daemonv1.NewProjectServiceClient(hc, base),
		Suggest: suggestv1.NewSuggestServiceClient(hc, base),
		Trace:   tracev1.NewTraceServiceClient(hc, base),
		Task:    daemonv1.NewTaskServiceClient(hc, base),
		Runtime: daemonv1.NewRuntimeServiceClient(hc, base),
		Auth:    daemonv1.NewAuthServiceClient(hc, base),
		Usage:   daemonv1.NewUsageServiceClient(hc, base),
		Config:  configv1.NewConfigServiceClient(hc, base),
		http:    &http.Client{Transport: transport},
	}, nil
}

// dial makes the client that every service shares, and the transport to close.
func dial(options Options) (*http.Client, *http.Transport, error) {
	socket := options.Socket
	if socket == "" {
		getenv := options.Getenv
		if getenv == nil {
			getenv = os.Getenv
		}
		found, err := SocketPath(getenv)
		if err != nil {
			return nil, nil, err
		}
		socket = found
	}
	transport := &http.Transport{
		DialContext:        Dialer(socket),
		MaxIdleConns:       2,
		IdleConnTimeout:    30 * time.Second,
		DisableCompression: true,
	}
	var next http.RoundTripper = transport
	if options.CallHeader != nil {
		next = &callHeaders{next: transport, header: options.CallHeader}
	}
	return &http.Client{Transport: &rpc.Transport{Base: next, Header: options.Header}}, transport, nil
}

// Close frees the client's idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }
