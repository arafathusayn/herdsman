package cloud

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// allOrders calls f for each method of the two services that takes an operation_id, with a
// request that names something and a whole answer. A new one is among them by itself.
func allOrders(t *testing.T, f func(t *testing.T, name string, call func(*world) error, whole proto.Message)) {
	seen := 0
	for _, file := range []protoreflect.FileDescriptor{cloudv1beta1.File_herdsman_cloud_v1beta1_people_proto, cloudv1beta1.File_herdsman_cloud_v1beta1_projects_proto, cloudv1beta1.File_herdsman_cloud_v1beta1_mcp_proto} {
		service := file.Services().Get(0)
		field := strings.TrimSuffix(string(service.Name()), "Service")
		field = map[string]string{"People": "People", "Project": "Projects", "McpClient": "McpClients"}[field]
		for i := range service.Methods().Len() {
			method := service.Methods().Get(i)
			if method.Input().Fields().ByName("operation_id") == nil {
				continue
			}
			seen++
			name := string(method.Name())
			on := func(w *world) reflect.Value {
				return reflect.ValueOf(w.client).Elem().FieldByName(field).MethodByName(name)
			}
			call := func(w *world) error {
				req := reflect.New(on(w).Type().In(1).Elem())
				fill(req.Interface().(proto.Message).ProtoReflect())
				return asError(on(w).Call([]reflect.Value{reflect.ValueOf(w.Context()), req})[1])
			}
			var whole proto.Message
			in(t, func(w *world) {
				whole = reflect.New(on(w).Type().Out(0).Elem()).Interface().(proto.Message)
			})
			fill(whole.ProtoReflect())
			t.Run(name, func(t *testing.T) { f(t, name, call, whole) })
		}
	}
	if seen < 14 {
		t.Errorf("%d orders", seen)
	}
}

func asError(v reflect.Value) error { err, _ := v.Interface().(error); return err }

// fill puts something into every text and every part, and the same id everywhere.
func fill(m protoreflect.Message) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		switch f := fields.Get(i); {
		case f.IsList():
		case f.Kind() == protoreflect.MessageKind:
			fill(m.Mutable(f).Message())
		case f.Kind() == protoreflect.StringKind:
			m.Set(f, protoreflect.ValueOfString("h.example/x"))
		}
	}
}

// Once a try can have arrived, a later refusal does not hide it. This is at the wire: the
// Cloud does the order, and its answer is lost.
func TestARefusalAfterALostAnswer(t *testing.T) {
	allOrders(t, func(t *testing.T, name string, call func(*world) error, whole proto.Message) {
		for _, code := range []Code{Denied, NotSignedIn, TooMany, Unavailable, Full, Closed, Exists} {
			for _, lost := range []bool{false, true} {
				in(t, func(w *world) {
					w.instead = map[string]proto.Message{name: whole}
					w.before = func(at string) error {
						switch {
						case at != name && at != "Renew":
							return nil
						case at == name && lost && w.count(name) == 1:
							return errRead
						}
						return Failure(code, "", nil)
					}
					err := call(w)
					if CodeOf(err) != code || errors.Is(err, ErrMayBeDone) != lost {
						w.Errorf("%s, lost %t: %v, may be done: %t", code, lost, err, errors.Is(err, ErrMayBeDone))
					}
				})
			}
		}
		in(t, func(w *world) { // A later success is one.
			w.instead = map[string]proto.Message{name: whole}
			w.before = func(at string) error {
				if at == name && w.count(name) < 3 {
					return errRead
				}
				return nil
			}
			if err := call(w); err != nil {
				w.Error(err)
			}
		})
	})
}

func TestWhatCanHaveArrived(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		may  bool
	}{
		{"nobody there", errDial, false},
		{"a connection that breaks", errRead, true},
		{"a proxy that says 502", rpc.Errorf(rpc.Unavailable, "HTTP 502"), true},
		{"a proxy that says 500", rpc.Errorf(rpc.Internal, "HTTP 500"), true},
		{"a server without the call", rpc.Errorf(rpc.Unimplemented, "no such procedure"), false},
		{"a code from later", unknownCode(), true},
		{"denied", Failure(Denied, "", nil), false},
		{"another one's certificate", &tls.CertificateVerificationError{Err: errors.New("x")}, false},
		{"no TLS there", tls.RecordHeaderError{Msg: "x"}, false},
		{"given up on the way", context.Canceled, true},
	} {
		in(t, func(w *world) {
			w.before = func(string) error { return c.err }
			_, err := w.client.People.EndAccess(w.Context(), &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"})
			if err == nil || errors.Is(err, ErrMayBeDone) != c.may {
				w.Errorf("%s: %v, may be done: %t", c.name, err, !c.may)
			}
		})
	}
	// The one that arrived is the first of several, and nobody waits for the end.
	in(t, func(w *world) {
		w.before = func(string) error { return errRead }
		ctx, cancel := context.WithTimeout(w.Context(), 100*time.Millisecond)
		defer cancel()
		if _, err := w.client.People.EndAccess(ctx, &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"}); !errors.Is(err, ErrMayBeDone) {
			w.Error(err)
		}
	})
	in(t, func(w *world) { // The person gives up between two tries.
		w.before = func(string) error { return errRead }
		ctx, cancel := context.WithCancel(w.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		_, err := w.client.People.EndAccess(ctx, &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"})
		if !errors.Is(err, ErrMayBeDone) || !errors.Is(err, context.Canceled) {
			w.Error(err)
		}
	})
	// The first try is lost, the second finds the token used up, and the third is refused.
	in(t, func(w *world) {
		w.before = func(at string) error {
			switch n := w.count(at); {
			case at == "Renew":
				return nil
			case n == 1:
				return errRead
			case n == 2:
				return Failure(NotSignedIn, "", nil)
			}
			return Failure(Denied, "", nil)
		}
		_, err := w.client.People.EndAccess(w.Context(), &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"})
		if !errors.Is(err, ErrMayBeDone) || CodeOf(err) != Denied || w.count("Renew") != 1 {
			w.Errorf("%v after %v", err, w.calls)
		}
	})
	// Without a token nothing goes out, whatever happened to the renewal.
	in(t, func(w *world) {
		time.Sleep(6 * time.Minute)
		w.before = func(string) error { return errRead }
		_, err := w.client.People.EndAccess(w.Context(), &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"})
		if err == nil || errors.Is(err, ErrMayBeDone) || w.count("EndAccess") != 0 {
			w.Error(err)
		}
	})
}

// Both come with a 404 through the transport. The first is the word of a server, and the
// others can be the page of a proxy that waited too long for the Cloud.
func TestA404IsNoRefusalUnlessAServerSaysIt(t *testing.T) {
	for _, c := range []struct {
		name string
		body func(http.ResponseWriter)
		may  bool
	}{
		{"a server without the call", func(w http.ResponseWriter) {
			rpc.NewMux().ServeHTTP(w, httptest.NewRequest(http.MethodPost, rpc.BasePath+"no.Such/Call", nil))
		}, false},
		{"a page", func(w http.ResponseWriter) { http.Error(w, "<html>not found</html>", http.StatusNotFound) }, true},
		{"an empty one", func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, true},
		{"another one's JSON", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"unimplemented"}`)
		}, true},
	} {
		in(t, func(w *world) {
			page := httptest.NewRecorder()
			c.body(page)
			client := w.restart(address, tripper(func(*http.Request) (*http.Response, error) {
				res := *page.Result()
				res.Body = io.NopCloser(strings.NewReader(page.Body.String()))
				return &res, nil
			}))
			_, err := client.People.EndAccess(w.Context(), &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"})
			var failure *rpc.Error
			if !errors.As(err, &failure) || failure.Code != rpc.Unimplemented || errors.Is(err, ErrMayBeDone) != c.may {
				w.Errorf("%s: %v, may be done: %t", c.name, err, !c.may)
			}
		})
	}
}

// An answer that lacks what it has to have can come from anybody.
func TestAnOrderNeedsAWholeAnswer(t *testing.T) {
	allOrders(t, func(t *testing.T, name string, call func(*world) error, whole proto.Message) {
		answers := map[string]proto.Message{"an empty one": whole.ProtoReflect().New().Interface()}
		whole.ProtoReflect().Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			without := proto.Clone(whole)
			without.ProtoReflect().Clear(f)
			answers["without "+f.TextName()] = without
			if name := f.Message().Fields().ByName("name"); name != nil {
				bad := proto.Clone(whole)
				bad.ProtoReflect().Mutable(f).Message().Clear(name)
				answers[f.TextName()+" without a name"] = bad
			}
			if id := f.Message().Fields().ByName("id"); id != nil {
				for _, text := range []string{"", "a\x1b[2J", "two words"} {
					bad := proto.Clone(whole)
					bad.ProtoReflect().Mutable(f).Message().Set(id, protoreflect.ValueOfString(text))
					answers[f.TextName()+" with the id "+text] = bad
				}
			}
			return true
		})
		for what, answer := range answers {
			in(t, func(w *world) {
				w.instead = map[string]proto.Message{name: answer}
				if err := call(w); !errors.Is(err, ErrMayBeDone) || CodeOf(err) != "" {
					w.Errorf("%s: %v", what, err)
				}
			})
		}
		in(t, func(w *world) {
			w.instead = map[string]proto.Message{name: whole}
			if err := call(w); err != nil {
				w.Error(err)
			}
		})
	})
	in(t, func(w *world) {
		w.instead = map[string]proto.Message{
			"RenameProject": &cloudv1beta1.RenameProjectResponse{Project: &cloudv1beta1.Project{Id: "other", Name: "n"}},
			"AddRepository": &cloudv1beta1.AddRepositoryResponse{Repository: &cloudv1beta1.Repository{Id: "r", Address: "h.example/other"}, Change: &cloudv1beta1.Change{}},
		}
		if _, err := w.client.Projects.RenameProject(w.Context(), &cloudv1beta1.RenameProjectRequest{OperationId: "op_1", ProjectId: "p", Name: "n"}); !errors.Is(err, ErrMayBeDone) {
			w.Errorf("another project: %v", err)
		}
		if _, err := w.client.Projects.AddRepository(w.Context(), &cloudv1beta1.AddRepositoryRequest{OperationId: "op_1", ProjectId: "p", Address: "h.example/r"}); !errors.Is(err, ErrMayBeDone) {
			w.Errorf("another repository: %v", err)
		}
	})
	const a, b = "https://a.example/", "https://b.example/"
	for name, c := range map[string]struct {
		got  []string
		want bool
	}{
		"in the order of the Cloud": {[]string{a, b}, true}, "none": {nil, false}, "one": {[]string{a}, false}, "another": {[]string{a, "https://c.example/"}, false},
		"one more": {[]string{a, b, b}, false}, "one twice": {[]string{a, a}, false},
	} {
		in(t, func(w *world) {
			w.instead = map[string]proto.Message{"AddMcpClient": &cloudv1beta1.AddMcpClientResponse{Client: &cloudv1beta1.McpClient{Id: "c", Name: "n", RedirectUris: c.got}, Change: &cloudv1beta1.Change{}}}
			asked := []string{b, a}
			res, err := w.client.McpClients.AddMcpClient(w.Context(), &cloudv1beta1.AddMcpClientRequest{OperationId: "op_1", Name: "n", RedirectUris: asked})
			if (err == nil) != c.want || !c.want && (!errors.Is(err, ErrMayBeDone) || res != nil) || asked[0] != b {
				w.Errorf("a tool with the addresses %s: %v", name, err)
			}
		})
	}
}

// The answer breaks off after its first line, so the transport has succeeded already.
func TestAnAnswerThatBreaksOff(t *testing.T) {
	in(t, func(w *world) {
		w.client.signed.Transport = tripper(func(*http.Request) (*http.Response, error) {
			res := httptest.NewRecorder().Result()
			res.Body = io.NopCloser(io.MultiReader(strings.NewReader("\x0a"), broken{}))
			return res, nil
		})
		if _, err := w.client.People.EndAccess(w.Context(), &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "p"}); !errors.Is(err, ErrMayBeDone) {
			w.Error(err)
		}
	})
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// No list gives an id that a terminal would act on.
func TestAListNeedsGoodIDs(t *testing.T) {
	for _, id := range []string{"", "a\nb", "a\x1b[2J", "ann@example.org", "é", strings.Repeat("a", 201)} {
		in(t, func(w *world) {
			good := &cloudv1beta1.Tokens{AccessToken: "a", AccessEndsAtMs: 2000, RenewalToken: "r", SessionEndsAtMs: 3000, ServerTimeMs: 1000}
			w.instead = map[string]proto.Message{
				"ListPeople":         &cloudv1beta1.ListPeopleResponse{People: []*cloudv1beta1.Person{{Id: "good"}, {Id: id}}},
				"ListProjects":       &cloudv1beta1.ListProjectsResponse{Projects: []*cloudv1beta1.Project{{Id: id}}},
				"ListMembers":        &cloudv1beta1.ListMembersResponse{Members: []*cloudv1beta1.Member{{PersonId: id}}},
				"ListRepositories":   &cloudv1beta1.ListRepositoriesResponse{Repositories: []*cloudv1beta1.Repository{{Id: id}}},
				"ListMyRepositories": &cloudv1beta1.ListMyRepositoriesResponse{Repositories: []*cloudv1beta1.ProjectRepository{{Repository: &cloudv1beta1.Repository{Id: id}, ProjectId: "p"}}},
				"ListPeopleUsage":    &cloudv1beta1.ListPeopleUsageResponse{People: []*cloudv1beta1.PersonUsage{{PersonId: id}}},
				"ListProjectUsage":   &cloudv1beta1.ListProjectUsageResponse{Totals: []*cloudv1beta1.ProjectTotal{{ProjectId: id}}},
				"Exchange":           &cloudv1beta1.ExchangeResponse{Tokens: good, Person: &cloudv1beta1.Person{Id: id}},
				"WhoAmI":             &cloudv1beta1.WhoAmIResponse{Person: &cloudv1beta1.Person{Id: id}, ServerTimeMs: 1000, SessionEndsAtMs: 2000},
			}
			ctx := w.Context()
			_, a := w.client.People.ListPeople(ctx, &cloudv1beta1.ListPeopleRequest{})
			_, b := w.client.Projects.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{})
			_, c := w.client.Projects.ListMembers(ctx, &cloudv1beta1.ListMembersRequest{})
			_, d := w.client.Projects.ListRepositories(ctx, &cloudv1beta1.ListRepositoriesRequest{})
			_, e := w.client.Projects.ListMyRepositories(ctx, &cloudv1beta1.ListMyRepositoriesRequest{})
			_, f := w.client.WhoAmI(ctx)
			_, g := w.client.SignIn(ctx, "challenge", "proof", "computer")
			_, h := w.client.Usage.ListPeopleUsage(ctx, &cloudv1beta1.ListPeopleUsageRequest{})
			_, i := w.client.Usage.ListProjectUsage(ctx, &cloudv1beta1.ListProjectUsageRequest{})
			for i, err := range []error{a, b, c, d, e, f, g, h, i} {
				if !errors.Is(err, errAnswer) {
					w.Errorf("%q, call %d: %v", id, i, err)
				}
			}
		})
	}
	in(t, func(w *world) { // The server does not always know its clock.
		w.instead = map[string]proto.Message{"ListMyRepositories": &cloudv1beta1.ListMyRepositoriesResponse{}}
		if _, err := w.client.Projects.ListMyRepositories(w.Context(), &cloudv1beta1.ListMyRepositoriesRequest{}); err != nil {
			w.Error(err)
		}
	})
}
