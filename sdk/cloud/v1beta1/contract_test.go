package cloudv1beta1

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

var update = flag.Bool("update", false, "write the golden files")

func files() (all []protoreflect.FileDescriptor) {
	protoregistry.GlobalFiles.RangeFilesByPackage("herdsman.cloud.v1beta1", func(file protoreflect.FileDescriptor) bool {
		all = append(all, file)
		return true
	})
	slices.SortFunc(all, func(a, b protoreflect.FileDescriptor) int { return strings.Compare(a.Path(), b.Path()) })
	return all
}

func messages() (all []protoreflect.MessageDescriptor) {
	for _, file := range files() {
		for i := range file.Messages().Len() {
			all = append(all, file.Messages().Get(i))
		}
	}
	return all
}

func fields(m protoreflect.MessageDescriptor) (all []protoreflect.FieldDescriptor) {
	for i := range m.Fields().Len() {
		all = append(all, m.Fields().Get(i))
	}
	return all
}

func secret(field protoreflect.FieldDescriptor) bool {
	return field.Options().(*descriptorpb.FieldOptions).GetDebugRedact()
}

func TestSecretsAndEmailsAreMarked(t *testing.T) {
	var marked []string
	for _, m := range messages() {
		for _, field := range fields(m) {
			name := string(field.Name())
			if secret(field) {
				marked = append(marked, string(m.Name())+"."+name)
			}
			looks := strings.Contains(name, "token") && !strings.HasSuffix(name, "page_token") && name != "tokens"
			for _, word := range []string{"challenge", "secret", "password", "key", "credential", "nonce", "email"} {
				looks = looks || strings.Contains(name, word)
			}
			if looks && !secret(field) {
				t.Errorf("%s looks like a secret or an email address and is not marked", field.FullName())
			}
		}
	}
	want := []string{
		"Member.email",
		"BeginSignInResponse.challenge", "BeginSignInResponse.client_secret", "ExchangeRequest.challenge", "ExchangeRequest.id_token",
		"RenewRequest.renewal_token", "ExtendRequest.renewal_token", "ExtendRequest.id_token",
		"Tokens.access_token", "Tokens.renewal_token", "SignOutRequest.renewal_token", "Person.email",
	}
	if !slices.Equal(marked, want) {
		t.Errorf("marked are %q, want %q", marked, want)
	}
}

func TestTheRulesOfTheContract(t *testing.T) {
	for _, m := range messages() {
		for _, field := range fields(m) {
			name := string(field.Name())
			switch field.Kind() {
			case protoreflect.FloatKind, protoreflect.DoubleKind:
				if field.FullName() != "herdsman.cloud.v1beta1.LimitReading.used_percent" {
					t.Errorf("%s has a floating point", field.FullName())
				}
			}
			if (strings.Contains(name, "time") || strings.HasSuffix(name, "_at") || strings.Contains(name, "since")) && (field.Kind() != protoreflect.Int64Kind || !strings.HasSuffix(name, "_ms")) {
				t.Errorf("%s is a time in another form than milliseconds", field.FullName())
			}
			if field.IsMap() {
				t.Errorf("%s is a map, which has no order and which Redacted does not look into", field.FullName())
			}
			if name == "operation_id" && (field.Number() != 1 || field.Kind() != protoreflect.StringKind) {
				t.Errorf("%s is not a string at number 1", field.FullName())
			}
		}
	}
	for _, file := range files() {
		for i := range file.Services().Len() {
			service := file.Services().Get(i)
			for j := range service.Methods().Len() {
				method := service.Methods().Get(j)
				in, out := method.Input().Fields(), method.Output().Fields()
				reads := strings.HasPrefix(string(method.Name()), "List")
				if paged := in.ByName("page_size") != nil && in.ByName("page_token") != nil && out.ByName("next_page_token") != nil; paged != reads {
					t.Errorf("%s has pages: %v", method.FullName(), paged)
				}
				// A project record counts once by its series.
				free := reads || service.Name() == "DiscoveryService" || service.Name() == "SessionService" || method.Name() == "SendProjectRecords"
				if (in.ByName("operation_id") != nil) == free {
					t.Errorf("%s: operation_id", method.FullName())
				}
			}
		}
	}
}

// fill gives each field a value that shows its number.
func fill(m protoreflect.Message, text string) {
	for _, field := range fields(m.Descriptor()) {
		one := func(value func() protoreflect.Value) {
			if field.IsList() {
				m.Mutable(field).List().Append(value())
			} else {
				m.Set(field, value())
			}
		}
		number := int64(field.Number())
		switch field.Kind() {
		case protoreflect.MessageKind:
			if field.IsList() {
				element := m.Mutable(field).List().AppendMutable()
				fill(element.Message(), text)
			} else {
				fill(m.Mutable(field).Message(), text)
			}
		case protoreflect.StringKind:
			one(func() protoreflect.Value { return protoreflect.ValueOfString(fmt.Sprint(text, number)) })
		case protoreflect.BoolKind:
			one(func() protoreflect.Value { return protoreflect.ValueOfBool(true) })
		case protoreflect.Int32Kind:
			one(func() protoreflect.Value { return protoreflect.ValueOfInt32(int32(number)) })
		case protoreflect.Int64Kind:
			one(func() protoreflect.Value { return protoreflect.ValueOfInt64(number) })
		case protoreflect.DoubleKind:
			one(func() protoreflect.Value { return protoreflect.ValueOfFloat64(float64(number)) })
		case protoreflect.EnumKind:
			one(func() protoreflect.Value { return protoreflect.ValueOfEnum(1) })
		default:
			panic("no sample for " + field.FullName())
		}
	}
}

func filled(t testing.TB, m protoreflect.MessageDescriptor, text string) proto.Message {
	t.Helper()
	kind, err := protoregistry.GlobalTypes.FindMessageByName(m.FullName())
	if err != nil {
		t.Fatal(err)
	}
	out := kind.New()
	fill(out, text)
	return out.Interface()
}

func TestTheShapeOnTheWire(t *testing.T) {
	var got strings.Builder
	for _, m := range messages() {
		message := filled(t, m, "s")
		text, err := protojson.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer // protojson puts spaces in at random.
		if err := json.Compact(&compact, text); err != nil {
			t.Fatal(err)
		}
		data, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&got, "%s\n  %s\n  %s\n", m.Name(), compact.String(), hex.EncodeToString(data))
	}
	const golden = "testdata/wire.golden"
	if *update {
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Error("the messages look different on the wire. If that is meant: go test ./cloud/v1beta1 -update")
	}
}

// A program from before a field or a value was added goes on, and passes it on unread.
func TestAnOlderProgramKeepsWhatItDoesNotKnow(t *testing.T) {
	newer := append([]byte{0x18, 0x63}, 0x7a, 0x01, 'x') // state = 99, and a field 15
	var person Person
	if err := proto.Unmarshal(newer, &person); err != nil || person.GetState() != 99 {
		t.Fatalf("%v, %v", person.GetState(), err)
	}
	if again, err := proto.Marshal(&person); err != nil || !bytes.Equal(again, newer) {
		t.Errorf("%x, %v", again, err)
	}
}

// herdsman 1.0.0-rc.3 knows only the challenge. It gets that from a newer answer, and as JSON
// too, because it takes no field amiss that it does not know.
func TestAnOlderProgramReadsTheChallengeOfANewerAnswer(t *testing.T) {
	file := protodesc.ToFileDescriptorProto(File_herdsman_cloud_v1beta1_session_proto)
	for _, m := range file.GetMessageType() {
		if m.GetName() == "BeginSignInResponse" {
			m.Field = m.GetField()[:1]
		}
	}
	older, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	kind := older.Messages().ByName("BeginSignInResponse")
	newer := &BeginSignInResponse{Challenge: "c", ClientSecret: "hush"}
	read := func(form string, raw []byte, err error, into func([]byte, proto.Message) error) {
		t.Helper()
		m := dynamicpb.NewMessage(kind)
		if err == nil {
			err = into(raw, m)
		}
		if err != nil || m.Get(kind.Fields().ByName("challenge")).String() != "c" || kind.Fields().Len() != 1 {
			t.Errorf("%s: %v", form, err)
		}
	}
	raw, err := proto.Marshal(newer)
	read("binary", raw, err, proto.Unmarshal)
	raw, err = protojson.Marshal(newer)
	read("JSON", raw, err, protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal)
}

func TestNothingPrintsASecret(t *testing.T) {
	const word = "hush"
	holds := func(m protoreflect.MessageDescriptor) bool { return false }
	holds = func(m protoreflect.MessageDescriptor) bool {
		return slices.ContainsFunc(fields(m), func(f protoreflect.FieldDescriptor) bool {
			return secret(f) || f.Message() != nil && holds(f.Message())
		})
	}
	found := 0
	for _, m := range messages() {
		if !holds(m) {
			continue
		}
		found++
		message := filled(t, m, word)
		message.ProtoReflect().SetUnknown([]byte{0xfa, 0x07, 0x04, 'h', 'u', 's', 'h'})
		// Only the marked fields have the word, so that nothing else can show it.
		clear(message.ProtoReflect(), word)
		var log bytes.Buffer
		slog.New(slog.NewTextHandler(&log, nil)).InfoContext(context.Background(), "x", "m", message)
		slog.New(slog.NewJSONHandler(&log, nil)).InfoContext(context.Background(), "x", "m", message)
		wrapped := struct{ M proto.Message }{message}
		for _, handler := range []slog.Handler{slog.NewTextHandler(&log, nil), slog.NewJSONHandler(&log, nil)} {
			slog.New(handler).InfoContext(context.Background(), "x", "in", wrapped, "many", []proto.Message{message}, "named", map[string]any{"m": message})
		}
		if data, err := json.Marshal(wrapped); err != nil {
			t.Error(err)
		} else {
			log.Write(data)
		}
		for _, text := range []string{
			fmt.Sprint(message), fmt.Sprintf("%v %+v %s %#v %q", message, message, message, message, message),
			fmt.Sprintf("%v %+v", wrapped, []proto.Message{message}), fmt.Errorf("call %v", message).Error(), log.String(),
		} {
			if strings.Contains(text, word) || strings.Contains(text, hex.EncodeToString([]byte(word))) {
				t.Errorf("%s shows a secret: %s", m.Name(), text)
			}
		}
	}
	if found != 14 {
		t.Errorf("%d messages have something marked", found)
	}
	if got := Redacted(nil); got != "<nil>" {
		t.Errorf("no message is %q", got)
	}
	if got := fmt.Sprint((*Tokens)(nil)); got != "<nil>" {
		t.Errorf("nothing is %q", got)
	}
	if got := fmt.Sprint(&Tokens{AccessToken: word, SessionEndsAtMs: 5}); !strings.Contains(got, "5") {
		t.Errorf("the rest is gone too: %q", got)
	}
	if got := Redacted(dynamicpb.NewMessage((&Person{}).ProtoReflect().Descriptor())); got != "" {
		t.Errorf("a message of another kind is %q", got)
	}
}

func clear(m protoreflect.Message, word string) {
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Message() != nil && field.IsList():
			for i := range value.List().Len() {
				clear(value.List().Get(i).Message(), word)
			}
		case field.Message() != nil:
			clear(value.Message(), word)
		case field.Kind() == protoreflect.StringKind && !field.IsList() && !secret(field):
			m.Set(field, protoreflect.ValueOfString("plain"))
		}
		return true
	})
}
