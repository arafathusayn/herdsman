package server

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
)

// ErrPlain says why an address needs a proxy.
var ErrPlain = errors.New("the Cloud speaks plain HTTP, so it listens on a loopback address; for another one, a proxy with HTTPS has to be in front of it and nothing else may reach it (--behind-proxy)")

// ErrListen says what an address to listen on looks like.
var ErrListen = errors.New("the address to listen on is an IP address and a port, like 127.0.0.1:7881")

// Listen opens the address. Tokens would cross a network readable, so an address that
// others can reach needs the word of the caller that a proxy with HTTPS is in front.
func Listen(address string, behindProxy bool) (net.Listener, error) {
	at, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, ErrListen
	}
	if !at.Addr().Unmap().IsLoopback() && !behindProxy {
		return nil, ErrPlain
	}
	network := "tcp4"
	if strings.HasPrefix(address, "[") {
		network = "tcp" // [::] takes both families, as hosts with IPv6 inside expect.
	}
	return net.Listen(network, at.String())
}

// limited lets at most n connections be open. The others wait in the queue of the system.
type limited struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	once  sync.Once
}

func limit(ln net.Listener, n int) net.Listener {
	return &limited{Listener: ln, slots: make(chan struct{}, n), done: make(chan struct{})}
}

func (l *limited) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &counted{Conn: c, free: sync.OnceFunc(func() { <-l.slots })}, nil
}

func (l *limited) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type counted struct {
	net.Conn
	free func()
}

func (c *counted) Close() error {
	defer c.free()
	return c.Conn.Close()
}
