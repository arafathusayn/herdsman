// Package origin binds a sign-in at the identity provider to the one Cloud that asked
// for it. Both sides use it: the computer that signs in, and the Cloud, which computes
// the same from the address in its own settings.
package origin

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Address is the public address of a Cloud in its one spelling: https://host or
// https://host:port. The zero value is no address.
type Address struct{ text string }

func (a Address) String() string { return a.text }

// ErrAddress says what an address has to look like.
var ErrAddress = errors.New("the address of a Cloud is https://host, with a port if it needs one and nothing after it")

// Parse takes https, and http on this machine alone.
func Parse(raw string) (Address, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.Path != "" && u.Path != "/" {
		return Address{}, ErrAddress
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	ip, notIP := netip.ParseAddr(host)
	if notIP != nil && !isName(host) || notIP == nil && ip.Zone() != "" || strings.HasSuffix(u.Host, ":") {
		return Address{}, ErrAddress
	}
	usual := "443"
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (host == "localhost" || notIP == nil && ip.IsLoopback()):
		usual = "80"
	default:
		return Address{}, ErrAddress
	}
	if notIP == nil {
		if host = ip.String(); ip.Is6() {
			host = "[" + host + "]"
		}
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return Address{}, ErrAddress
		}
		if port = strconv.FormatUint(n, 10); port != usual {
			host += ":" + port
		}
	}
	return Address{text: u.Scheme + "://" + host}, nil
}

// isName takes a name in letters, digits, dots and hyphens. A name in another script
// has to be given in its xn-- form, so that it has one spelling.
func isName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return true
}

// Nonce is what the computer sends to the identity provider, which puts it into the
// token. A token that was fetched for another address has another nonce.
func (a Address) Nonce(challenge string) string {
	sum := sha256.Sum256([]byte("herdsman cloud sign-in 1\n" + a.text + "\n" + challenge))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
