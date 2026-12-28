package secret_test

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
)

const text = "canary-of-a-secret"

func TestNoPrinterShowsTheText(t *testing.T) {
	type inside struct{ key secret.Text }
	type outside struct{ Key secret.Text }
	key := secret.New([]byte(text))
	var out bytes.Buffer
	values := []any{
		key, &key, inside{key}, &inside{key}, outside{key}, &outside{key}, []secret.Text{key},
		map[string]secret.Text{"a": key}, map[string]any{"a": inside{key}}, [1]inside{{key}}, fmt.Errorf("%v", key),
	}
	for _, v := range values {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t", "%p"} {
			fmt.Fprintf(&out, verb+"\n", v)
		}
		log.New(&out, "", 0).Print(v)
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
		fmt.Fprintln(&out, json.NewEncoder(&out).Encode(v), xml.NewEncoder(&out).Encode(v), gob.NewEncoder(&out).Encode(v))
	}
	all := out.String()
	for _, form := range []string{text, fmt.Sprintf("%x", text), fmt.Sprintf("%X", text), strings.Trim(fmt.Sprint([]byte(text)), "[]")} {
		if strings.Contains(all, form) {
			t.Errorf("the text is printed as %q", form)
		}
	}
	if !strings.Contains(all, "[hidden]") {
		t.Error("nothing was printed, so this test shows nothing")
	}
}

func TestAHiddenTextSaysSo(t *testing.T) {
	key := secret.New([]byte(text))
	encoded, err := json.Marshal(key)
	if printed := fmt.Sprintf("%v %#v %s", key, key, key); err != nil || printed != "[hidden] [hidden] [hidden]" || string(encoded) != `"[hidden]"` {
		t.Error(printed, string(encoded), err)
	}
}

func TestATextIsReadOnlyByReveal(t *testing.T) {
	from := []byte(text)
	key := secret.New(from)
	from[0] = 'X'
	if string(secret.Reveal(key)) != text {
		t.Error("the text changed with the bytes that it was made of")
	}
	if secret.Reveal(secret.Text{}) != nil {
		t.Error("the zero Text has a text")
	}
}
