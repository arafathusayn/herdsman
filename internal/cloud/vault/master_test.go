package vault

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

// The name of the master key is stored as it is, so it must be no part of the key that
// encrypts.
func TestTheNameOfTheMasterKeyIsNoPartOfAKey(t *testing.T) {
	raw := bytes.Repeat([]byte{7}, masterSize)
	m, err := ParseMasterKey([]byte(base64.StdEncoding.EncodeToString(raw)))
	if err != nil {
		t.Fatal(err)
	}
	name := m.name("installation")
	for what, key := range map[string][]byte{"the master key": raw, "the key that encrypts": m.derive("installation", "keys of connections")} {
		if strings.Contains(hex.EncodeToString(key), name) {
			t.Error("the name shows", what)
		}
	}
	if name == m.name("another") {
		t.Error("two installations have the same name for one master key")
	}
}
