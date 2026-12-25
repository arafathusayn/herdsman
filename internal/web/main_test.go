package web

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/arafathusayn/herdsman/internal/agenttest"
)

// shippedRunner is what runAgent is outside the tests.
var shippedRunner = runAgent

// TestMain answers every catalog question as a machine without agents does. A
// test that wants a harness gives its server or its call a runner of its own.
func TestMain(m *testing.M) {
	runAgent = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("no agent program in tests")
	}
	os.Exit(agenttest.Main(m))
}
