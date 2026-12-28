// Package otlp has what every sender of OTLP over HTTP with JSON bodies needs:
// the checks of an address, a client that follows no redirect, one request, and
// the parts of a message that all signals share.
package otlp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	timeout  = 30 * time.Second
	maxReply = 1 << 20
)

// Value is the value of an attribute. One of its fields is set.
type Value struct {
	StringValue *string  `json:"stringValue,omitempty"`
	IntValue    *string  `json:"intValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
}

// Attribute is one fact of a resource, a span or a log record.
type Attribute struct {
	Key   string `json:"key"`
	Value Value  `json:"value"`
}

// Resource is what a message comes from.
type Resource struct {
	Attributes []Attribute `json:"attributes"`
}

// Scope is the part of a program that a message comes from.
type Scope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Text is an attribute that is a text.
func Text(key, value string) Attribute {
	return Attribute{Key: key, Value: Value{StringValue: &value}}
}

// Int is an attribute that is a whole number.
func Int(key string, value int64) Attribute {
	text := strconv.FormatInt(value, 10)
	return Attribute{Key: key, Value: Value{IntValue: &text}}
}

// Double is an attribute that is a number with a fraction.
func Double(key string, value float64) Attribute {
	return Attribute{Key: key, Value: Value{DoubleValue: &value}}
}

// Bool is an attribute that is true or false.
func Bool(key string, value bool) Attribute {
	return Attribute{Key: key, Value: Value{BoolValue: &value}}
}

// URL makes the address to post to: the base address of a collector, or the
// full path of the signal. Plain HTTP is for this machine only, and credentials in
// the address are refused so that they never reach a log. For the same reason no
// error repeats the address.
func URL(endpoint, path string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return "", errors.New("otlp endpoint is not a valid address")
	}
	if parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", errors.New("otlp endpoint must be an http or https address")
	}
	if parsed.User != nil {
		return "", errors.New("otlp endpoint must not hold credentials")
	}
	if parsed.Scheme == "http" && !loopback(parsed.Hostname()) {
		return "", errors.New("otlp endpoint: plain http is only for this machine; use https")
	}
	// An escaped slash is a part of a name, and another address than one with a slash.
	if escaped := parsed.EscapedPath(); !strings.HasSuffix(escaped, path) {
		parsed.RawPath = strings.TrimRight(escaped, "/") + path
		if parsed.Path, err = url.PathUnescape(parsed.RawPath); err != nil {
			return "", errors.New("otlp endpoint is not a valid address")
		}
	}
	return parsed.String(), nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewClient returns a client that takes a redirect for the answer, so that a
// message goes only to the address that was given. A nil transport is the usual one.
func NewClient(transport http.RoundTripper) *http.Client {
	return &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// Reply is a collector's answer.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
	Cut    bool // the answer was longer than Body
}

// OK says whether the collector took the message, at least in part.
func (r Reply) OK() bool { return r.Status >= 200 && r.Status <= 299 }

// Post sends one message. Its errors leave the address out. The reply has the
// status also when the rest of it could not be read.
func Post(ctx context.Context, client *http.Client, target string, header http.Header, body []byte) (Reply, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	for key, values := range header {
		request.Header[key] = values
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		// The client's error repeats the address, whose query may hold a token.
		if failed, ok := errors.AsType[*url.Error](err); ok {
			return Reply{}, failed.Err
		}
		return Reply{}, err
	}
	defer response.Body.Close()
	reply := Reply{Status: response.StatusCode, Header: response.Header}
	reply.Body, err = io.ReadAll(io.LimitReader(response.Body, maxReply+1))
	if len(reply.Body) > maxReply {
		reply.Body, reply.Cut = reply.Body[:maxReply], true
	}
	return reply, err
}
