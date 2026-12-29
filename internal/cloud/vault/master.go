package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
)

const masterSize = 32

// MasterKey encrypts the other keys. It is never stored with them.
type MasterKey struct{ key secret.Text }

// ErrMasterKey says what a master key looks like, and nothing of the one that was given.
var ErrMasterKey = errors.New("a master key is 32 random bytes in base64, as openssl rand -base64 32 prints them")

// ParseMasterKey reads a master key in base64. A line end after it does not count.
func ParseMasterKey(text []byte) (MasterKey, error) {
	text = bytes.TrimRight(text, "\r\n")
	raw, err := base64.StdEncoding.Strict().DecodeString(string(text))
	// The decoder skips line ends, so they are looked for here.
	if err != nil || len(raw) != masterSize || bytes.ContainsAny(text, "\r\n") {
		return MasterKey{}, ErrMasterKey
	}
	return MasterKey{key: secret.New(raw)}, nil
}

func (m MasterKey) valid() bool { return len(secret.Reveal(m.key)) == masterSize }

// derive gives a value for one use in one installation, which does not lead back to the
// master key.
func (m MasterKey) derive(installation, use string) []byte {
	key, err := hkdf.Key(sha256.New, secret.Reveal(m.key), []byte(installation), "herdsman cloud vault: "+use, masterSize)
	if err != nil {
		panic("vault: " + err.Error()) // It fails only for far longer results.
	}
	return key
}

// name tells one master key from another, and may be stored.
func (m MasterKey) name(installation string) string {
	return hex.EncodeToString(m.derive(installation, "name of the master key")[:16])
}

func (m MasterKey) cipher(installation string) cipher.AEAD {
	block, err := aes.NewCipher(m.derive(installation, "keys of connections"))
	if err != nil {
		panic("vault: " + err.Error()) // The length is right.
	}
	// It makes a random nonce for each text and puts it in front.
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		panic("vault: " + err.Error()) // The block is AES.
	}
	return aead
}

func (m MasterKey) seal(installation string, p Place, key []byte) Sealed {
	return Sealed{Place: p, Box: m.cipher(installation).Seal(nil, nil, key, bind(p))}
}

func (m MasterKey) open(installation string, s Sealed) ([]byte, error) {
	key, err := m.cipher(installation).Open(nil, nil, s.Box, bind(s.Place))
	if err != nil {
		return nil, ErrDamaged
	}
	return key, nil
}

// bind writes a place so that no two places give the same bytes. The installation is in the
// derived key.
func bind(p Place) []byte {
	var b []byte
	for _, s := range []string{p.Connection, p.Person, p.Tool, p.Account, string(p.Purpose)} {
		b = binary.BigEndian.AppendUint64(b, uint64(len(s)))
		b = append(b, s...)
	}
	return binary.BigEndian.AppendUint64(b, uint64(p.Version))
}
