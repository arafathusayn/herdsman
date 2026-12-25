package commitmsg

import (
	"os"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/agenttest"
)

func TestMain(m *testing.M) { os.Exit(agenttest.Main(m)) }

func TestEveryGeneratorHasAStandIn(t *testing.T) {
	for _, harness := range harnesses {
		if !slices.Contains(agenttest.Programs, harness.program) {
			t.Errorf("agenttest.Programs lacks %s", harness.program)
		}
	}
}
