package knowledge

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func (s *DigestService) configRoot() string {
	return filepath.Dir(s.root)
}

func (s *DigestService) agentKnowledgeRoot(agentID string) string {
	return filepath.Join(s.configRoot(), "agents", agentID, "knowledge")
}

func (s *DigestService) teamKnowledgeRoot(teamID string) string {
	return filepath.Join(s.configRoot(), "teams", teamID, "knowledge")
}

func (s *DigestService) privateKnowledgeRoots(base string) []string {
	names, err := s.files.List(base)
	if err != nil {
		return nil
	}
	var roots []string
	for _, name := range names {
		id := strings.TrimSpace(name)
		if id == "" || storage.ValidatePathSegment("owner id", id) != nil {
			continue
		}
		root := filepath.Join(base, id, "knowledge")
		if s.files.Exists(root) {
			roots = append(roots, root)
		}
	}
	return roots
}

func (s *DigestService) allKnowledgeRoots() []string {
	roots := []string{s.root}
	roots = append(roots, s.privateKnowledgeRoots(filepath.Join(s.configRoot(), "agents"))...)
	roots = append(roots, s.privateKnowledgeRoots(filepath.Join(s.configRoot(), "teams"))...)
	return roots
}

// visibleRoots limits reads to the knowledge trees the caller may read. A
// tool call is narrowed to the shared tree plus its own agent and team trees;
// CLI and HTTP callers (no tool scope) see every tree. The caller's own roots
// are included even before the directory exists so a scoped learn can create
// its first private entry.
func (s *DigestService) visibleRoots(ctx context.Context) []string {
	scope, ok := types.ToolScopeFromContext(ctx)
	if !ok {
		return s.allKnowledgeRoots()
	}
	roots := []string{s.root}
	if id := strings.TrimSpace(scope.AgentID); id != "" && storage.ValidatePathSegment("agent id", id) == nil {
		roots = append(roots, s.agentKnowledgeRoot(id))
	}
	if id := strings.TrimSpace(scope.TeamID); id != "" && storage.ValidatePathSegment("team id", id) == nil {
		roots = append(roots, s.teamKnowledgeRoot(id))
	}
	return roots
}

func (s *DigestService) rootForEntry(entry types.KnowledgeEntry) string {
	switch entry.Scope.Type {
	case "team":
		if len(entry.Scope.Teams) > 0 {
			return s.teamKnowledgeRoot(entry.Scope.Teams[0])
		}
	case "agent":
		if len(entry.Scope.Agents) > 0 {
			return s.agentKnowledgeRoot(entry.Scope.Agents[0])
		}
	}
	return s.root
}
