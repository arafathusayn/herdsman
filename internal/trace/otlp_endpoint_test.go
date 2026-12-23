package trace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestARefusedEndpointIsNotRepeatedWithItsCredentials(t *testing.T) {
	const secret = "s3cret"
	for _, endpoint := range []string{
		"ftp://user:" + secret + "@host",
		"user:" + secret + "@host",
		"//user:" + secret + "@",
		"https:user:" + secret + "@host",
		"https://user:" + secret,
		"https://user:" + secret + "%zz@host",
		"http://example.com/?token=" + secret,
	} {
		if _, err := otlpURL(endpoint); err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: err = %v", endpoint, err)
		}
	}
}

func TestAnUnreachableCollectorIsReportedWithoutItsQuery(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	tr := Trace{Route: "r", Spans: []Span{{Name: "n"}}}
	if err := ExportOTLP(context.Background(), closed.URL+"/?token=s3cret", tr); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
}
