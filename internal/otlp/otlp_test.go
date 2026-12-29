package otlp

import "testing"

func TestTheAddressKeepsItsEscapedPath(t *testing.T) {
	for endpoint, want := range map[string]string{
		"https://c.example.org/teams/acme%2Fwest":         "https://c.example.org/teams/acme%2Fwest/v1/logs",
		"https://c.example.org/teams/acme%2Fwest/v1/logs": "https://c.example.org/teams/acme%2Fwest/v1/logs",
		"https://c.example.org/teams/acme%2F":             "https://c.example.org/teams/acme%2F/v1/logs",
		"https://c.example.org":                           "https://c.example.org/v1/logs",
		"https://c.example.org/":                          "https://c.example.org/v1/logs",
		"https://c.example.org/a/v1/logs":                 "https://c.example.org/a/v1/logs",
		"https://c.example.org/a b/ü//?key=x%2Fy":         "https://c.example.org/a%20b/%C3%BC/v1/logs?key=x%2Fy",
		"https://c.example.org/a%20b/(1)":                 "https://c.example.org/a%20b/(1)/v1/logs",
	} {
		if got, err := URL(endpoint, "/v1/logs"); err != nil || got != want {
			t.Errorf("%s: %s, %v, want %s", endpoint, got, err, want)
		}
	}
}
