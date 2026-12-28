package guard

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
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

// cloudAsks has what each call has to ask for, written down a second time, so that two
// calls cannot change places unseen: the actions, the type of thing that the first one is
// about, and the field of the request that says which one. A list without such a field
// is filtered.
var cloudAsks = map[string][3]string{
	"SessionService/WhoAmI": {"rights.read", "rights", ""},

	"PeopleService/ListPeople":          {"person.read", "person", ""},
	"PeopleService/GrantPlatformAdmin":  {"platform_admin.grant", "rights", "person_id"},
	"PeopleService/RevokePlatformAdmin": {"platform_admin.revoke", "rights", "person_id"},
	"PeopleService/EndAccess":           {"person.end_access", "person", "person_id"},
	"PeopleService/RemovePerson":        {"person.remove", "person", "person_id"},
	"PeopleService/PurgePerson":         {"person.purge", "person", "person_id"},
	"PeopleService/TakeBackPerson":      {"person.restore", "person", "person_id"},

	"ProjectService/CreateProject":       {"project.create", "project", ""},
	"ProjectService/RenameProject":       {"project.change", "project", "project_id"},
	"ProjectService/ListProjects":        {"project.read", "project", ""},
	"ProjectService/ListMembers":         {"member.read", "membership", "project_id"},
	"ProjectService/AddMember":           {"member.add", "membership", "project_id"},
	"ProjectService/RemoveMember":        {"member.remove", "membership", "project_id"},
	"ProjectService/AppointProjectAdmin": {"project_admin.appoint", "appointment", "project_id"},
	"ProjectService/DismissProjectAdmin": {"project_admin.remove", "appointment", "project_id"},
	"ProjectService/ListRepositories":    {"repository.read", "repository", "project_id"},
	"ProjectService/AddRepository":       {"repository.add", "project_repository", "project_id"},
	"ProjectService/RemoveRepository":    {"repository.remove", "project_repository", "project_id"},
	"ProjectService/ListMyRepositories":  {"repository.read", "repository", ""},

	"UsageService/ListPeopleUsage":    {"usage.read usage.total", "usage", "person_id"},
	"UsageService/ListProjectUsage":   {"usage.read usage.total", "usage", "project_id"},
	"UsageService/SendProjectRecords": {"usage.send", "usage", ""},
}

func TestEachCallOfTheCloudAsksForItsOwnRight(t *testing.T) {
	rights, calls := cloudRights(t), cloudCalls()
	for name, actions := range rpc.Actions {
		want, listed := cloudAsks[name]
		if len(actions) == 0 && !listed {
			continue
		}
		if got := strings.Join(actions, " "); got != want[0] {
			t.Errorf("%s asks for %q, want %q", name, got, want[0])
		}
		if want[2] != "" && calls[name].Input().Fields().ByName(protoreflect.Name(want[2])) == nil {
			t.Errorf("%s has no %s", name, want[2])
		}
		if rights != nil && rights[actions[0]][2] != want[1] {
			t.Errorf("%s is about a %s, want a %s", name, rights[actions[0]][2], want[1])
		}
	}
	for name := range cloudAsks {
		if _, exists := calls[name]; !exists {
			t.Errorf("%s is no call", name)
		}
	}
}

// The messages have tokens, emails and names in them, and a log is read by others.
func TestTheCloudLogsNoMessages(t *testing.T) {
	err := filepath.WalkDir(filepath.Join(repoRoot, "internal"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if within, _ := filepath.Rel(filepath.Join(repoRoot, "internal"), path); !strings.HasPrefix(within, "cloud") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		if used := logsMessages(file); used != "" {
			t.Errorf("%s has the messages of the contract and %s: hand over a cloudv1beta1.Redacted text or single ids", path, used)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for source, want := range map[string]string{
		`import ("log/slog"; m "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1")`: "log/slog",
		`import ("log"; "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1")`:        "log",
		`import "log/slog"`: "",
		`import "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"`: "",
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "", "package x; "+source, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		if got := logsMessages(file); got != want {
			t.Errorf("%s gives %q, want %q", source, got, want)
		}
	}
}

// logsMessages names the logger of a file that also has the messages of the contract.
func logsMessages(file *ast.File) string {
	messages, logger := false, ""
	for _, spec := range file.Imports {
		switch path := strings.Trim(spec.Path.Value, `"`); path {
		case "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1":
			messages = true
		case "log", "log/slog", "google.golang.org/protobuf/encoding/prototext":
			logger = path
		}
	}
	if !messages {
		return ""
	}
	return logger
}

// cloudRights reads the action, its kind, whether it leaves a receipt and what it is about
// from the table of rights.
func cloudRights(t *testing.T) map[string][3]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, "internal/cloud/access/rights.txt"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	rights := map[string][3]string{}
	for line := range strings.Lines(string(data)) {
		if fields := strings.Fields(line); len(fields) == 10 && fields[0] == "action" {
			rights[fields[1]] = [3]string{fields[2], fields[9], fields[3]}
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
			// A project record counts once by its series.
			once := method.Input().Fields().ByName("operation_id") != nil || name == "UsageService/SendProjectRecords"
			if once != (right[0] != "read") {
				t.Errorf("%s happens once when it is repeated: %v, and %s is a %s", name, once, action, right[0])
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
