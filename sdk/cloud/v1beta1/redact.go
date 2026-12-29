package cloudv1beta1

import (
	"encoding/json"
	"fmt"
	"io"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// These messages have a secret or an email address in them, marked with debug_redact. What
// fmt, slog and encoding/json write of a pointer to one has it left out, also when that is
// inside something else. Three ways stay open: a message that is copied and is no pointer
// has none of these methods, their String method and the encoders of protobuf write
// everything, and fmt cannot see what is in a field that is not exported. So only
// Redacted(m) and single ids are for a log.

func (m *BeginSignInResponse) Format(w fmt.State, _ rune) { format(w, m) }
func (m *ExchangeRequest) Format(w fmt.State, _ rune)     { format(w, m) }
func (m *ExchangeResponse) Format(w fmt.State, _ rune)    { format(w, m) }
func (m *RenewRequest) Format(w fmt.State, _ rune)        { format(w, m) }
func (m *RenewResponse) Format(w fmt.State, _ rune)       { format(w, m) }
func (m *ExtendRequest) Format(w fmt.State, _ rune)       { format(w, m) }
func (m *ExtendResponse) Format(w fmt.State, _ rune)      { format(w, m) }
func (m *Tokens) Format(w fmt.State, _ rune)              { format(w, m) }
func (m *SignOutRequest) Format(w fmt.State, _ rune)      { format(w, m) }
func (m *WhoAmIResponse) Format(w fmt.State, _ rune)      { format(w, m) }
func (m *Person) Format(w fmt.State, _ rune)              { format(w, m) }
func (m *ListPeopleResponse) Format(w fmt.State, _ rune)  { format(w, m) }
func (m *Member) Format(w fmt.State, _ rune)              { format(w, m) }
func (m *ListMembersResponse) Format(w fmt.State, _ rune) { format(w, m) }

func (m *BeginSignInResponse) MarshalJSON() ([]byte, error) { return encoded(m) }
func (m *ExchangeRequest) MarshalJSON() ([]byte, error)     { return encoded(m) }
func (m *ExchangeResponse) MarshalJSON() ([]byte, error)    { return encoded(m) }
func (m *RenewRequest) MarshalJSON() ([]byte, error)        { return encoded(m) }
func (m *RenewResponse) MarshalJSON() ([]byte, error)       { return encoded(m) }
func (m *ExtendRequest) MarshalJSON() ([]byte, error)       { return encoded(m) }
func (m *ExtendResponse) MarshalJSON() ([]byte, error)      { return encoded(m) }
func (m *Tokens) MarshalJSON() ([]byte, error)              { return encoded(m) }
func (m *SignOutRequest) MarshalJSON() ([]byte, error)      { return encoded(m) }
func (m *WhoAmIResponse) MarshalJSON() ([]byte, error)      { return encoded(m) }
func (m *Person) MarshalJSON() ([]byte, error)              { return encoded(m) }
func (m *ListPeopleResponse) MarshalJSON() ([]byte, error)  { return encoded(m) }
func (m *Member) MarshalJSON() ([]byte, error)              { return encoded(m) }
func (m *ListMembersResponse) MarshalJSON() ([]byte, error) { return encoded(m) }

func format(w fmt.State, m proto.Message) { _, _ = io.WriteString(w, Redacted(m)) }

// encoded is for a log that writes JSON. On the wire a message goes with protojson, which
// does not call this.
func encoded(m proto.Message) ([]byte, error) { return json.Marshal(Redacted(m)) }

// Redacted is the text of a message of this contract for a log: without what is marked
// with debug_redact, and without fields that this program does not know.
func Redacted(m proto.Message) string {
	if m == nil || !m.ProtoReflect().IsValid() {
		return "<nil>"
	}
	clean := proto.Clone(m)
	redact(clean.ProtoReflect())
	return prototext.MarshalOptions{}.Format(clean)
}

func redact(m protoreflect.Message) {
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		options, _ := field.Options().(*descriptorpb.FieldOptions)
		switch {
		case options.GetDebugRedact():
			m.Clear(field)
		case field.Message() == nil || field.IsMap():
		case field.IsList():
			for i := range value.List().Len() {
				redact(value.List().Get(i).Message())
			}
		default:
			redact(value.Message())
		}
		return true
	})
	m.SetUnknown(nil) // A newer server can send a secret that has no name here.
}
