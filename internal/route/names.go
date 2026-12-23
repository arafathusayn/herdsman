package route

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/ops"
)

// Names are what a route's start calls its workspace and its agents. The
// private inbox takes the workspace's name.
type Names struct{ Workspace, Adjutant, Orchestrator string }

// NamesOf reads the names a journaled start gave, nil when it holds none.
func NamesOf(op *ops.Operation) *Names {
	if op == nil || len(op.Steps) == 0 {
		return nil
	}
	d, err := decode(op.Steps[0])
	if err != nil || d.Workspace == "" || d.Orchestrator == "" {
		return nil
	}
	return &Names{Workspace: d.Workspace, Adjutant: d.Adjutant, Orchestrator: d.Orchestrator}
}

// WorkspaceName is the usual workspace name of a repository's route.
func WorkspaceName(repo, route string) string { return filepath.Base(repo) + "-" + route }

// OrchestratorOf is the name of a journaled start's orchestrator: the one it
// recorded, or the usual one for a start that recorded none.
func OrchestratorOf(op *ops.Operation) string {
	if n := NamesOf(op); n != nil {
		return n.Orchestrator
	}
	if facts := Describe(op); facts.Route != "" {
		return WorkspaceName(RepoOf(op), facts.Route) + "-" + roleOrchestrator
	}
	return ""
}

// clashes reports whether two routes with these names would share a workspace,
// an inbox or an agent. Letters' case does not tell two inbox folders apart on
// every file system.
func (n Names) clashes(other Names) bool {
	if strings.EqualFold(n.Workspace, other.Workspace) {
		return true
	}
	for _, name := range []string{other.Adjutant, other.Orchestrator} {
		if name != "" && (name == n.Adjutant || name == n.Orchestrator) {
			return true
		}
	}
	return false
}

// names picks a start's names. The usual ones are <repo>-<route> and that with
// a role after it. When a route of another checkout holds one of them, the
// workspace gets a checksum of the repository and route, and so do the agents
// there, and agents whose usual names the channel would refuse.
func (q UpRequest) names() (Names, error) {
	if q.Named != nil && (q.NoAdjutant || inbox.NameOK(q.Named.Orchestrator) && inbox.NameOK(q.Named.Adjutant)) {
		return *q.Named, nil
	}
	usual := WorkspaceName(q.Repo, q.Route)
	for try := range maxNameTries {
		n, base := Names{Workspace: usual}, usual
		if q.Named != nil {
			n.Workspace = q.Named.Workspace
		} else if try > 0 {
			n.Workspace += "-" + checksum(q.Repo, q.Route, try)
		}
		if try > 0 || n.Workspace != usual || !inbox.NameOK(base+"-"+roleOrchestrator) {
			base = shortBase(q.Repo, q.Route, max(try, 1))
		}
		n.Adjutant, n.Orchestrator = base+"-"+roleAdjutant, base+"-"+roleOrchestrator
		if q.Named != nil {
			// The route's own workspace is no clash; only its agents are new.
			if !slices.ContainsFunc(q.Held, func(o Names) bool { o.Workspace = ""; return n.clashes(o) }) {
				return n, nil
			}
		} else if !slices.ContainsFunc(q.Held, n.clashes) {
			return n, nil
		}
	}
	return Names{}, fmt.Errorf("every name tried for route %s belongs to another route; choose another route name", q.Route)
}

const (
	// maxAgentName is the longest name the channel takes.
	maxAgentName = 32
	checksumSize = 6
	maxNameTries = 100
)

// checksum tells apart the routes of one name; the first try has no number.
func checksum(repo, route string, try int) string {
	text := repo + "\x00" + route
	if try > 1 {
		text += "\x00" + strconv.Itoa(try)
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:checksumSize]
}

// shortBase is the start of <repo>-<route>, in the letters a name may hold, and
// the checksum, short enough for every role to follow.
func shortBase(repo, route string, try int) string {
	text := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			return r
		}
		return '-'
	}, strings.ToLower(WorkspaceName(repo, route)))
	text = strings.TrimLeft(text, "0123456789_-")
	text = strings.TrimRight(text[:min(len(text), maxAgentName-len("-"+roleOrchestrator)-1-checksumSize)], "-")
	if text == "" {
		text = "route"
	}
	return text + "-" + checksum(repo, route, try)
}
