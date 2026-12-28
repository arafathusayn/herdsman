package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"
)

var errNotPublic = errors.New("the tool leads to an address or port that is not public")

// network finds and reaches the hosts of the tools. Only tests of this package can set its
// fields: no caller, setting or variable of the environment reaches them.
type network struct {
	lookup  func(ctx context.Context, network, host string) ([]netip.Addr, error)
	connect func(ctx context.Context, network, address string) (net.Conn, error)
	tls     *tls.Config
}

func publicNetwork() network {
	return network{
		lookup:  net.DefaultResolver.LookupNetIP,
		connect: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		tls:     &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

// client makes connections of its own. A kept one is good for questions only: a tool can
// close it while a request is on its way, and then nobody knows whether that arrived. The
// library then sends a question again by itself, which the tool can count twice.
func (n network) client(keep bool) *http.Transport {
	protocols := new(http.Protocols)
	// With HTTP/2, the library may send a request again, and can log its headers.
	protocols.SetHTTP1(true)
	return &http.Transport{
		// No Proxy: one of the environment would see where each request goes.
		DialContext:            n.dial,
		TLSClientConfig:        n.tls,
		TLSHandshakeTimeout:    10 * time.Second,
		DisableKeepAlives:      !keep,
		DisableCompression:     true, // A small answer could become a very large one.
		MaxIdleConnsPerHost:    openPerPayer,
		IdleConnTimeout:        time.Minute,
		MaxResponseHeaderBytes: 64 << 10,
		Protocols:              protocols,
	}
}

// dial asks for the addresses of a host once, checks all of them, and connects to one that
// it has checked. So a name that leads elsewhere a moment later changes nothing.
func (n network) dial(ctx context.Context, _, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errNotPublic
	}
	found, err := n.lookup(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range found {
		if !public(ip) {
			return nil, errNotPublic
		}
	}
	err = errors.New("the name of the tool has no address")
	for _, ip := range found {
		var c net.Conn
		if c, err = n.connect(ctx, "tcp", net.JoinHostPort(ip.Unmap().String(), port)); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// closed are the ranges for special use that IsGlobalUnicast and IsPrivate let through,
// from the registries of IANA. Those of IPv6 are parts of 2000::/3.
var closed = prefixes(
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
	"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
)

// worldwide is all that is given out of IPv6. An address that hides one of IPv4, as with
// NAT64, is outside of it, and so is one with a zone.
var worldwide = netip.MustParsePrefix("2000::/3")

func prefixes(texts ...string) []netip.Prefix {
	var all []netip.Prefix
	for _, text := range texts {
		all = append(all, netip.MustParsePrefix(text))
	}
	return all
}

func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !worldwide.Contains(ip) {
		return false
	}
	for _, p := range closed {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
