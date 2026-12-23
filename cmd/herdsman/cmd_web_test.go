package main

import (
	"net/url"
	"path/filepath"
	"slices"
	"testing"
)

func TestGatewayOnlyOnLoopback(t *testing.T) {
	getenv := func(name string) string {
		if name == "HERDSMAN_PRIVATE_HOME" {
			return "/private-home"
		}
		return ""
	}
	want := filepath.Join("/private-home", "run", "daemon.sock")
	for _, host := range []string{"127.0.0.1", "::1", "localhost"} {
		got, err := gatewaySocket(host, getenv)
		if err != nil || got != want {
			t.Errorf("host %s: socket %q, error %v", host, got, err)
		}
	}
	for _, host := range []string{"192.168.1.20", "100.64.0.7", "box.tailnet.ts.net"} {
		got, err := gatewaySocket(host, getenv)
		if err != nil || got != "" {
			t.Errorf("host %s turned the gateway on: socket %q, error %v", host, got, err)
		}
	}
}

func TestGatewayOriginsNameOnlyTheHostedApp(t *testing.T) {
	if got := gatewayOrigins(nil); got != nil {
		t.Fatalf("no hosted app: %v", got)
	}
	hosted, err := url.Parse("https://app.example/some/path?x=1")
	if err != nil {
		t.Fatal(err)
	}
	if got := gatewayOrigins(hosted); !slices.Equal(got, []string{"https://app.example"}) {
		t.Fatalf("origins %v", got)
	}
}

func TestGatewayOriginsAreWrittenAsABrowserSendsThem(t *testing.T) {
	for address, want := range map[string]string{
		"https://app.example:443":  "https://app.example",
		"http://app.example:80/x":  "http://app.example",
		"https://app.example:8443": "https://app.example:8443",
		"http://app.example:443":   "http://app.example:443",
		"https://App.Example":      "https://app.example",
		"https://[::1]:443":        "https://[::1]",
	} {
		hosted, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := gatewayOrigins(hosted); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: origins %v, want %s", address, got, want)
		}
	}
}
