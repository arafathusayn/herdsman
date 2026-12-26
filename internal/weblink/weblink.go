// Package weblink holds what the web app and the commands that look for it agree
// on about the app's own link.
package weblink

import (
	"crypto/sha256"
	"encoding/hex"
)

// Digest names a link's token without giving it away: a token is random and too
// long to guess.
func Digest(token string) string {
	sum := sha256.Sum256([]byte("herdsman web link\x00" + token))
	return hex.EncodeToString(sum[:])
}
