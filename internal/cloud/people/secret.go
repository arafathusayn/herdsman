package people

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
)

// The prefixes let a search for lost secrets find one. What a token is good for stands
// in the store alone.
const (
	accessPrefix  = "hcloud_access_"
	renewalPrefix = "hcloud_renewal_"
	browserPrefix = "hcloud_browser_"

	mcpCodePrefix    = "hcloud_mcp_code_"
	mcpAccessPrefix  = "hcloud_mcp_access_"
	mcpRenewalPrefix = "hcloud_mcp_renewal_"
)

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // It never fails.
	return b
}

func newSecret(prefix string) string {
	return prefix + base64.RawURLEncoding.EncodeToString(random(32))
}

func newID(kind string) string {
	return kind + "_" + base64.RawURLEncoding.EncodeToString(random(16))
}

// PersonID makes the id of a person from who they are. A copy of the installation that does
// not know them yet, such as a restored one, gives them the same id again, and with it what
// was written about them. Nobody can go from an id to the person without the key. The way
// to it never changes.
func PersonID(key []byte, who Identity) string {
	h := hmac.New(sha256.New, key)
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(who.Issuer))))
	h.Write([]byte(who.Issuer))
	h.Write([]byte(who.Subject))
	return "person_" + base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

// isComputer checks the form of an id that a computer made. 22 letters can hold 128 random
// bits. Nobody can see whether they are random: a long name of these letters passes too.
// So the id is only a label that the person's own computer chose, and counts for that
// person alone.
func isComputer(id string) bool {
	return len(id) >= 22 && len(id) <= 64 && !strings.ContainsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
}

func digest(secret string) Digest { return sha256.Sum256([]byte(secret)) }

// challenges makes challenges that carry their own time and a code of this process, so
// that only a used one has to be stored.
type challenges struct {
	key     []byte
	address string
}

func newChallenges(address origin.Address) challenges {
	return challenges{key: random(32), address: address.String()}
}

const (
	challengeBody = 16 + 8
	challengeSize = challengeBody + sha256.Size
)

func (c challenges) make(now time.Time) string {
	body := binary.BigEndian.AppendUint64(random(16), uint64(now.UnixMilli()))
	return base64.RawURLEncoding.EncodeToString(append(body, c.code(body)...))
}

func (c challenges) code(body []byte) []byte {
	h := hmac.New(sha256.New, c.key)
	h.Write(body)
	h.Write([]byte(c.address))
	return h.Sum(nil)
}

// derive makes a text for one use from a challenge. Nobody comes from the text to the
// challenge, or from one use to another.
func (c challenges) derive(use, challenge string) string {
	sum := sha256.Sum256([]byte("herdsman cloud browser 1\n" + use + "\n" + c.address + "\n" + challenge))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// open gives the time at which a challenge was made, if it is one of ours and not from the
// future. Its age is for the caller.
func (c challenges) open(text string, now time.Time) (time.Time, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(text)
	if err != nil || len(raw) != challengeSize || !hmac.Equal(raw[challengeBody:], c.code(raw[:challengeBody])) {
		return time.Time{}, false
	}
	made := time.UnixMilli(int64(binary.BigEndian.Uint64(raw[16:challengeBody])))
	return made, !made.After(now)
}
