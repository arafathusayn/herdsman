package main

import (
	"io"
	"strings"
	"testing"
)

func TestUpBackendFlagSaysTheRouteKeepsTheChoice(t *testing.T) {
	fs := upFlagSet(&upFlags{}, io.Discard)
	usage := fs.Lookup("backend").Usage
	if strings.Contains(usage, "for this start only") {
		t.Fatalf("--backend usage %q still says the choice lasts for this start only", usage)
	}
	if !strings.Contains(usage, "the route keeps the choice") {
		t.Fatalf("--backend usage %q does not say the route keeps the choice, as upHelp does", usage)
	}
}
