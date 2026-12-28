package cloudv1beta1

import (
	"fmt"
	"io"
	"log/slog"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// These messages have a secret in them, marked with debug_redact. What fmt and slog write
// of them has the secrets left out. Their String method is the generated one and does
// not; nothing should call it.

func (m *BeginSignInResponse) Format(w fmt.State, _ rune) { format(w, m) }
func (m *ExchangeRequest) Format(w fmt.State, _ rune)     { format(w, m) }
func (m *ExchangeResponse) Format(w fmt.State, _ rune)    { format(w, m) }
func (m *RenewRequest) Format(w fmt.State, _ rune)        { format(w, m) }
func (m *RenewResponse) Format(w fmt.State, _ rune)       { format(w, m) }
func (m *ExtendRequest) Format(w fmt.State, _ rune)       { format(w, m) }
func (m *ExtendResponse) Format(w fmt.State, _ rune)      { format(w, m) }
func (m *Tokens) Format(w fmt.State, _ rune)              { format(w, m) }
func (m *SignOutRequest) Format(w fmt.State, _ rune)      { format(w, m) }

func (m *BeginSignInResponse) LogValue() slog.Value { return logged(m) }
func (m *ExchangeRequest) LogValue() slog.Value     { return logged(m) }
func (m *ExchangeResponse) LogValue() slog.Value    { return logged(m) }
func (m *RenewRequest) LogValue() slog.Value        { return logged(m) }
func (m *RenewResponse) LogValue() slog.Value       { return logged(m) }
func (m *ExtendRequest) LogValue() slog.Value       { return logged(m) }
func (m *ExtendResponse) LogValue() slog.Value      { return logged(m) }
func (m *Tokens) LogValue() slog.Value              { return logged(m) }
func (m *SignOutRequest) LogValue() slog.Value      { return logged(m) }

func format(w fmt.State, m proto.Message) { _, _ = io.WriteString(w, Redacted(m)) }

func logged(m proto.Message) slog.Value { return slog.StringValue(Redacted(m)) }

// Redacted is the text of a message of this contract without what is marked as secret.
func Redacted(m proto.Message) string {
	if !m.ProtoReflect().IsValid() {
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
