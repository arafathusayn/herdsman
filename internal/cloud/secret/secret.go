// Package secret holds a text that nobody may see by accident. Whoever has a Text can
// pass it on. To read it they have to import this package, and a guard test names the few
// packages that may.
package secret

import (
	"bytes"
	"fmt"
	"io"
)

const hidden = "[hidden]"

// Text is a secret text. Every way of printing or encoding it gives the same word. The
// text stands behind a function, because fmt and other printers follow a field or a
// pointer, also into a struct whose methods they do not call.
type Text struct{ read func() []byte }

// New keeps a copy of the text.
func New(text []byte) Text {
	text = bytes.Clone(text)
	return Text{read: func() []byte { return text }}
}

// Reveal gives the text itself, or nil for the zero Text. The caller must not change it.
func Reveal(t Text) []byte {
	if t.read == nil {
		return nil
	}
	return t.read()
}

// Format is for fmt, with every verb.
func (Text) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, hidden) }

// MarshalText is for encoding/json and log/slog.
func (Text) MarshalText() ([]byte, error) { return []byte(hidden), nil }
