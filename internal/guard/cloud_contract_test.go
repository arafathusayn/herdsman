package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

var cloudContract = []protoreflect.FileDescriptor{
	cloudv1beta1.File_herdsman_cloud_v1beta1_common_proto,
	cloudv1beta1.File_herdsman_cloud_v1beta1_discovery_proto,
	cloudv1beta1.File_herdsman_cloud_v1beta1_session_proto,
	cloudv1beta1.File_herdsman_cloud_v1beta1_people_proto,
	cloudv1beta1.File_herdsman_cloud_v1beta1_projects_proto,
	cloudv1beta1.File_herdsman_cloud_v1beta1_usage_proto,
}

func cloudCalls() map[string]protoreflect.MethodDescriptor {
	calls := map[string]protoreflect.MethodDescriptor{}
	for _, file := range cloudContract {
		for i := range file.Services().Len() {
			service := file.Services().Get(i)
			for j := range service.Methods().Len() {
				method := service.Methods().Get(j)
				calls[string(service.Name())+"/"+string(method.Name())] = method
			}
		}
	}
	return calls
}

func TestEveryCallOfTheCloudNamesItsRight(t *testing.T) {
	sources, err := filepath.Glob(filepath.Join(repoRoot, "proto/herdsman/cloud/v1beta1/*.proto"))
	if err != nil || len(sources) != len(cloudContract) {
		t.Fatalf("%d sources, and %d of them are looked at: %v", len(sources), len(cloudContract), err)
	}
	calls := cloudCalls()
	for name := range calls {
		if _, listed := rpc.Actions[name]; !listed {
			t.Errorf("%s has no entry in the table of actions", name)
		}
	}
	for name, actions := range rpc.Actions {
		method, exists := calls[name]
		if !exists {
			t.Errorf("the table has %s, and the contract does not", name)
			continue
		}
		open := method.Parent().Name() == "DiscoveryService" || method.Parent().Name() == "SessionService" && method.Name() != "WhoAmI"
		if open != (len(actions) == 0) {
			t.Errorf("%s asks for %q", name, actions)
		}
	}
}

// cloudRights reads the action, its kind and whether it leaves a receipt from the table
// of rights.
func cloudRights(t *testing.T) map[string][2]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "internal/cloud/access/rights.txt"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	rights := map[string][2]string{}
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) == 10 && fields[0] == "action" {
			rights[fields[1]] = [2]string{fields[2], fields[9]}
		}
	}
	if len(rights) == 0 {
		t.Fatal("no action was found in the table of rights")
	}
	return rights
}

func TestTheRightsOfTheCloudsCallsExist(t *testing.T) {
	rights := cloudRights(t)
	if rights == nil {
		t.Skip("the table of rights is not in this repository yet")
	}
	calls := cloudCalls()
	for name, actions := range rpc.Actions {
		method := calls[name]
		for i, action := range actions {
			right, exists := rights[action]
			if !exists {
				t.Errorf("%s asks for %s, which is no action", name, action)
				continue
			}
			if i > 0 {
				if right[0] != "read" {
					t.Errorf("%s can also do %s; a change is a call of its own", name, action)
				}
				continue
			}
			if writes := method.Input().Fields().ByName("operation_id") != nil; writes != (right[0] != "read") {
				t.Errorf("%s has an operation_id: %v, and %s is a %s", name, writes, action, right[0])
			}
			if changes := method.Output().Fields().ByName("change") != nil; changes != (right[1] == "receipt") {
				t.Errorf("%s says whether the change is safe: %v, and %s leaves %q", name, changes, action, right[1])
			}
		}
	}
}

// What the last run of make proto-beta did not see, proto-check does not protect.
func TestTheBetaBaselineIsTheCloudsContract(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot, "proto/beta.binpb"))
	if err != nil {
		t.Fatal(err)
	}
	var baseline descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(data, &baseline); err != nil {
		t.Fatal(err)
	}
	for _, file := range cloudContract {
		now := protodesc.ToFileDescriptorProto(file)
		at := slices.IndexFunc(baseline.GetFile(), func(f *descriptorpb.FileDescriptorProto) bool { return f.GetName() == file.Path() })
		if at < 0 {
			t.Errorf("proto/beta.binpb lacks %s: run make proto-beta", file.Path())
		} else if !proto.Equal(baseline.GetFile()[at], now) {
			t.Errorf("proto/beta.binpb has another %s: run make proto-beta when that is meant", file.Path())
		}
	}
}
