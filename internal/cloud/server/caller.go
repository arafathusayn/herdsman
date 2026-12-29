package server

import (
	"net/http"
	"net/netip"
	"strings"
)

// forwardedFor is the header where each proxy on the way adds an address.
const forwardedFor = "X-Forwarded-For"

// Caller gives the function that tells callers apart, for a limit of calls and nothing else.
// It is the address that a request came from.
//
// Behind a proxy that is the proxy for everybody. There it is the last address in the header
// X-Forwarded-For, which the proxy added itself: what stands before it came with the request.
// Without the header, all of them count as one.
func Caller(behindProxy bool) func(*http.Request) string {
	return func(r *http.Request) string {
		if behindProxy {
			if all := r.Header.Values(forwardedFor); len(all) > 0 {
				last := all[len(all)-1]
				if a, err := netip.ParseAddr(strings.TrimSpace(last[strings.LastIndex(last, ",")+1:])); err == nil {
					return nameOf(a)
				}
			}
		}
		if a, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
			return nameOf(a.Addr())
		}
		return ""
	}
}

// nameOf takes the network for an address of IPv6, because one computer has very many there.
func nameOf(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	network, _ := a.Prefix(64) // It has that many bits.
	return network.String()
}
