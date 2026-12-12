package knowledge

import (
	"context"
	"path/filepath"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// PrivateAgentDir is the per-Agent knowledge root: .agents/agents/<id>/knowledge.
//
// Three places derive this path — the per-Agent index load, the path filter
// that hides one owner's tree from another, and the tool gate that withholds
// Bash — so it is defined here rather than in each of them.
func PrivateAgentDir(agentID string) string {
	return filepath.Join(".agents", "agents", agentID, "knowledge")
}

// HasPrivateEntries reports whether the Agent's private knowledge tree holds at
// least one loadable entry.
//
// Loadable, not "the directory exists": an empty directory, or one holding only
// index.md, protects nothing — so treating it as private would cost the Agent a
// tool in exchange for an empty guarantee. Load is also the same call that
// decides what the owner can read, which makes the two answers agree by
// construction rather than by two rules that happen to match.
//
// The error is reported rather than folded into "false": the callers fail in
// different directions (the tool gate denies, the load-time check stays quiet),
// and neither can choose correctly without knowing the difference.
func HasPrivateEntries(ctx context.Context, files storage.FileStore, agentID string) (bool, error) {
	if files == nil || agentID == "" {
		return false, nil
	}
	store := NewMarkdownStore(files, PrivateAgentDir(agentID))
	if !store.Exists() {
		return false, nil
	}
	entries, err := store.Load(ctx)
	if err != nil {
		return false, err
	}
	return len(entries) > 0, nil
}
