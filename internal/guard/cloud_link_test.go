package guard

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// The rules for the sign-in at a Cloud know the SDK, and nothing of the provider's
// protocol, the keychain, the note's file or the daemon.
func TestTheCloudLinkImportsNoneOfItsAdapters(t *testing.T) {
	importsOnly(t, "cloudlink", "sdk/cloud", "sdk/cloud/v1beta1", "sdk/rpc")
}

// Two owners of a session would use up each other's tokens. So one package calls a Cloud,
// and only the daemon has that.
func TestOnlyTheDaemonCallsACloud(t *testing.T) {
	calls := 0
	for _, root := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, root), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			folder := filepath.ToSlash(filepath.Dir(file))
			if strings.HasPrefix(folder, "internal/cloudlink") {
				return nil
			}
			imports, err := fileImports(repoRoot, file)
			if err != nil {
				return err
			}
			if slices.Contains(imports, rootModule+"/internal/cloudlink") {
				if calls++; folder != "internal/daemon" {
					t.Errorf("%s has the sign-in at a Cloud; ask the daemon with sdk/client", file)
				}
			}
			if slices.Contains(imports, rootModule+"/internal/cloudlink/cloudlinktest") {
				t.Errorf("%s has the Cloud of the tests", file)
			}
			// The server's side needs the failures of the SDK, and no client.
			if slices.Contains(imports, rootModule+"/sdk/cloud") && !strings.HasPrefix(folder, "internal/cloud/") {
				t.Errorf("%s calls a Cloud by itself; ask the daemon", file)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls == 0 {
		t.Error("nobody has the sign-in at a Cloud, so this test looks at nothing")
	}
}

// The daemon's beta is compared with the other beta, and never becomes a promise by
// accident. Its answers have no secret in them.
func TestTheCloudLinkIsABetaWithoutSecrets(t *testing.T) {
	file := daemonv1beta1.File_herdsman_daemon_v1beta1_cloud_link_proto
	read := func(name string) *descriptorpb.FileDescriptorProto {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(repoRoot, "proto", name))
		if err != nil {
			t.Fatal(err)
		}
		var set descriptorpb.FileDescriptorSet
		if err := proto.Unmarshal(raw, &set); err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(set.GetFile(), func(f *descriptorpb.FileDescriptorProto) bool { return f.GetName() == file.Path() }); i >= 0 {
			return set.GetFile()[i]
		}
		return nil
	}
	if got := read("beta.binpb"); !proto.Equal(got, protodesc.ToFileDescriptorProto(file)) {
		t.Error("proto/beta.binpb has another contract: run make proto-beta when that is meant")
	}
	if read("baseline.binpb") != nil {
		t.Error("the stable baseline has the beta, which could then not change any more")
	}
	secret := func(m protoreflect.MessageDescriptor) (found []string) {
		var look func(protoreflect.MessageDescriptor)
		look = func(m protoreflect.MessageDescriptor) {
			for i := range m.Fields().Len() {
				f := m.Fields().Get(i)
				if name := string(f.Name()); f.Kind() != protoreflect.BoolKind && (strings.Contains(name, "token") || strings.Contains(name, "secret") || strings.Contains(name, "challenge")) {
					found = append(found, name)
				}
				if f.Message() != nil {
					look(f.Message())
				}
			}
		}
		look(m)
		return found
	}
	methods := file.Services().Get(0).Methods()
	for i := range methods.Len() {
		if found := secret(methods.Get(i).Output()); len(found) > 0 {
			t.Errorf("the answer of %s has %q", methods.Get(i).Name(), found)
		}
	}
	if found := secret(methods.ByName("FinishLogin").Input()); !slices.Equal(found, []string{"client_secret"}) {
		t.Errorf("a sign-in is finished with %q", found)
	}
}
