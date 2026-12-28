package cloud

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// ErrAddress says what the address of a Cloud has to look like.
var ErrAddress = errors.New("the address of a Cloud is https://host, with a port if it needs one and nothing after it")

// CanonicalAddress gives the one spelling of a Cloud's address: https://host or
// https://host:port. It takes http for this machine alone, because tokens go there.
func CanonicalAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Path != "" && u.Path != "/" || strings.ContainsAny(raw, "?#") || strings.HasSuffix(u.Host, ":") {
		return "", ErrAddress
	}
	host := strings.ToLower(u.Hostname())
	ip, notIP := netip.ParseAddr(host)
	if notIP != nil && !isName(host) || ip.Zone() != "" {
		return "", ErrAddress
	}
	usual := "443"
	if u.Scheme != "https" {
		if u.Scheme != "http" || host != "localhost" && !ip.IsLoopback() {
			return "", ErrAddress
		}
		usual = "80"
	}
	if ip.Is6() {
		host = "[" + ip.String() + "]"
	}
	if text := u.Port(); text != "" {
		port, err := strconv.ParseUint(text, 10, 16)
		if err != nil || port == 0 {
			return "", ErrAddress
		}
		if text = strconv.FormatUint(port, 10); text != usual {
			host += ":" + text
		}
	}
	return u.Scheme + "://" + host, nil
}

// isName takes a name in letters, digits, dots and hyphens. One in another script has to
// be given in its xn-- form, so that it has one spelling.
func isName(host string) bool {
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return true
}
