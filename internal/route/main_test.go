package route

import (
	"os"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/agenttest"
)

func TestMain(m *testing.M) { os.Exit(agenttest.Main(m)) }

func TestEveryHarnessHasAStandIn(t *testing.T) {
	for _, program := range HarnessNames {
		if !slices.Contains(agenttest.Programs, program) {
			t.Errorf("agenttest.Programs lacks %s", program)
		}
	}
}
