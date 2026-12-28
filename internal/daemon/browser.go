package daemon

import (
	"context"
	"net/http"
	"slices"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	suggestv1 "github.com/arafathusayn/herdsman/sdk/suggest/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// browserMethods is all that a paired browser can call: what the web app needs. A
// method that is not here is closed to browsers, a new one included. Whoever adds
// one makes sure that it cannot start a program, change a setting or decide
// something that a person decides at a terminal.
var browserMethods = map[string]bool{
	rpc.Path(daemonv1.ProjectServiceName, "List"):   true,
	rpc.Path(daemonv1.ProjectServiceName, "Create"): true,

	rpc.Path(daemonv1.TaskServiceName, "List"):   true,
	rpc.Path(daemonv1.TaskServiceName, "Create"): true,
	rpc.Path(daemonv1.TaskServiceName, "Update"): true,

	rpc.Path(daemonv1.RouteServiceName, "List"): true,
	rpc.Path(daemonv1.RouteServiceName, "Up"):   true, // A dry run only; Up sees to it.

	rpc.Path(daemonv1.RuntimeServiceName, "ListExecutions"): true,
	rpc.Path(daemonv1.RuntimeServiceName, "Show"):           true,
	rpc.Path(daemonv1.RuntimeServiceName, "Submit"):         true, // Has its own check of the person.

	rpc.Path(daemonv1.LedgerServiceName, "Resources"): true,

	rpc.Path(suggestv1.SuggestServiceName, "Search"): true,
	rpc.Path(suggestv1.SuggestServiceName, "Get"):    true,
	rpc.Path(suggestv1.SuggestServiceName, "Add"):    true,
}

// refuseBrowser says why a paired browser may not make this call.
func refuseBrowser(r *http.Request) error {
	if !fromBrowser(r.Context()) || browserMethods[r.URL.Path] {
		return nil
	}
	return rpc.Errorf(rpc.PermissionDenied, "a browser cannot do this; use the herdsman command at a terminal of this machine")
}

// browserFields refuses a browser's request that sets another field than these. It
// is for a method of which the web app needs only a part.
func browserFields(ctx context.Context, req proto.Message, names ...protoreflect.Name) error {
	if !fromBrowser(ctx) {
		return nil
	}
	var other protoreflect.Name
	req.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if !slices.Contains(names, field.Name()) {
			other = field.Name()
		}
		return other == ""
	})
	if other != "" {
		return rpc.Errorf(rpc.PermissionDenied, "a browser cannot set %s; use the herdsman command at a terminal of this machine", other)
	}
	return nil
}
