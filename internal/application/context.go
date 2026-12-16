package application

import (
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/registry"
	"github.com/getslopack/slopack/internal/reporting"
)

const CodeNoContext domain.Code = "snapshot.no_context"

// ContextPaths are the files and directories in which a project tells
// people and agents what it is for and how it works: PROJECT.md, which the
// Agent Skill writes, instructions for coding agents, specifications, and
// decision records.
var ContextPaths = []string{
	"PROJECT.md", "AGENTS.md", "CLAUDE.md", "GEMINI.md", ".github/copilot-instructions.md", ".cursor/rules",
	".kiro/specs", "openspec", "specs", "docs/adr", "docs/decisions",
}

// contextFiles records in rep the ContextPaths that the sources of g
// capture, and warns if there are none. Without a source that lists its
// paths, it cannot tell, and says nothing.
func contextFiles(reg *registry.Registry, g *domain.Graph, rep *reporting.Report) []string {
	var found []string
	listed := false
	for _, r := range g.Order() {
		a, err := reg.ForResource(r)
		if err != nil {
			continue
		}
		l, ok := a.(contracts.PathLister)
		if !ok {
			continue
		}
		paths, err := l.CapturedPaths(ContextPaths)
		if err != nil {
			rep.Add(err)
			return nil
		}
		listed = true
		found = append(found, paths...)
	}
	slices.Sort(found)
	found = slices.Compact(found)
	rep.ContextFiles = found
	if listed && len(found) == 0 {
		rep.Add(&domain.Error{Code: CodeNoContext, Message: "the snapshot keeps nothing that says what the project is for: none of " +
			strings.Join(ContextPaths, ", ") + "; write it into PROJECT.md, so that whoever restores the project can pick it up"})
	}
	return found
}
