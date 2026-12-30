package tool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/internal/workspace"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Path visibility for the file tools.
//
// Two disjoint things are hidden here, and naming the helper after either one
// of them would mislead the next reader, which is why it is not called
// KnowledgeRestriction any more:
//
//  1. Knowledge is private by *location*: a file under
//     .agents/agents/<id>/knowledge belongs to agent <id>, one under
//     .agents/teams/<id>/knowledge to team <id>, and .agents/knowledge is
//     visible to everyone (design doc skill-progressive-disclosure §3.4, and
//     the locationScope convention in internal/knowledge/store.go). The
//     in-memory index enforces that by refusing to return an entry to a caller
//     the location does not name — but the index is no longer the only way to
//     read knowledge. Since retrieval moved to agentic search, the model
//     reaches knowledge through Grep/Glob/Read/Write, which never consult the
//     index and, before this file existed, happily returned
//     `.agents/agents/other-agent/knowledge/private.md` to anyone.
//
//  2. .agents/data is the engine's own runtime session data and is closed to
//     every caller, owner or not — see dataDirectory below.
//
// The rule is one helper because the file tools must not be able to disagree
// about what a caller may touch: Read, Grep, Glob, CodeNav and Write all call
// it, and the workspace layer enforces whatever it is given, so a further tool
// that goes through the same methods inherits the guarantee by calling the
// same helper.
//
// "Touch" and not "read" is deliberate: since batch R3 the same restriction
// is carried by WriteRequest, so a caller can no more create a file under
// another agent's private knowledge than read one there.

// knowledgeOwnerDirs are the directories whose children own private knowledge
// trees: .agents/agents/<id>/knowledge and .agents/teams/<id>/knowledge. The
// names match knowledgeLocationRoots in internal/knowledge/store.go; the two
// must agree, or the index and the path filter would disagree about which
// files are private knowledge.
var knowledgeOwnerDirs = []string{"agents", "teams"}

// ToolPathRestriction returns the path restriction the caller of ctx must have
// applied to its file-tool requests.
//
// The shape is a deny of each owner directory plus an allow of the caller's
// own knowledge prefix, combined with an unconditional deny of the engine's
// runtime data directory. Four identity cases, and the two middle ones are the
// reason the restriction carries both sides:
//
//	caller              denied                    allowed
//	agent A in team T   .agents/agents            .agents/agents/A/knowledge
//	                    .agents/teams             .agents/teams/T/knowledge
//	                    .agents/data              —
//	agent A, no team    .agents/agents            .agents/agents/A/knowledge
//	                    .agents/teams             —
//	                    .agents/data              —
//	no identity         .agents/agents            —
//	                    .agents/teams             —
//	                    .agents/data              —
//	nothing private     .agents/data              —
//
// The last row is not a real state today (the engine always publishes a
// scope), which is why the fail-closed row above it exists instead: an
// unknown caller gets every private tree denied rather than none.
//
// # Why deny a directory and allow back, rather than deny other owners
//
// Denying "every owner except me" by listing .agents/agents/* would make the
// guarantee depend on a directory listing succeeding: a failed stat would deny
// nobody, which is the wrong direction for a rule whose entire job is to
// withhold. It would also miss an owner directory created after the list was
// built. Denying the parent needs no listing and cannot go stale, and the
// allow entry restores exactly the one tree the caller is entitled to.
//
// # Unknown callers fail closed
//
// With no scope — a tool executed outside an AgentTurn — the identity is
// unknown, so every private tree is denied and only the shared
// .agents/knowledge stays readable. Denying nothing would make the guarantee
// conditional on the identity surviving the whole call chain: any path that
// loses the context, or any future entry point that builds a tool executor
// without going through the TurnLoop, would silently start handing out other
// agents' knowledge, and there is no symptom to notice because the results
// look exactly like ordinary ones. A denial surfaces as "the file is not
// there" and gets investigated; a leak does not surface at all.
//
// The cost is real but currently nil: every production caller reaches these
// tools through the TurnLoop, which always publishes a scope, and the direct
// callers in tests read only ordinary files. A future non-agent caller that
// genuinely needs a private tree should be given a scope rather than an
// exemption here — the exemption is what would rot, because nothing fails when
// it becomes wrong.
//
// This is a path filter, not a permission gate: it does not read the agent's
// declared `knowledge:` allowlist, because visibility is a property of where a
// file lives. A file in the shared directory is readable by everyone, and one
// in a private directory only by its owner — which is what a path filter can
// express and a frontmatter field cannot (see reconcileScope in
// internal/knowledge/store.go for why the two were converged).
func ToolPathRestriction(ctx context.Context) workspace.Restriction {
	scope, _ := types.ToolScopeFromContext(ctx)
	// No scope and no owner id are the same situation for this filter: the
	// caller cannot be named, so nothing private can be attributed to it. An
	// empty AgentID with a present scope happens when a turn ran without a
	// resolvable agent id — treated identically rather than assumed safe.
	ownerIDs := map[string]string{
		"agents": scope.AgentID,
		"teams":  scope.TeamID,
	}

	// Capacity is one more than the owner directories: the data directory
	// below appends an entry that is not an owner tree and gets no allow.
	restriction := workspace.Restriction{Denied: make([]string, 0, len(knowledgeOwnerDirs)+1)}
	for _, ownerDir := range knowledgeOwnerDirs {
		// Only the knowledge trees are private. The rest of the owner directory
		// is configuration: reading another agent's AGENT.md teaches you how it
		// is built, which is what anyone maintaining the tree needs, and denying
		// the whole directory made the meta role work around its own filter.
		restriction.Denied = append(restriction.Denied, knowledgeOfAnyOwner(ownerDir))
		if ownerID := ownerIDs[ownerDir]; ownerID != "" {
			restriction.Allowed = append(restriction.Allowed, knowledgePrefixOf(ownerDir, ownerID))
		}
	}
	// Unconditional: no identity is consulted for the data directory itself.
	// The only allow entry added below is the caller's own session temporary
	// directory — a sibling of the session logs, not a way into them.
	// Appended after the knowledge denies so the two groups stay visually
	// separate — one is a rule about ownership, the other is a rule about the
	// path being the engine's own.
	if scope.SessionDataRead {
		// Readable, never writable: the write side would let a turn append to
		// the event log it is being audited by (see dataDirectory).
		restriction.ReadOnly = append(restriction.ReadOnly, dataDirectory)
	} else {
		restriction.Denied = append(restriction.Denied, dataDirectory)
	}
	// The caller's own session temporary directory is the one writable prefix
	// under .agents/data. A caller with no flow session id gets no allow, and
	// SessionTmpDir rejects anything that is not a single safe path
	// segment, so the allow cannot widen to another session or a wildcard.
	if tmpDir := storage.SessionTmpDir(scope.FlowSessionID); tmpDir != "" {
		restriction.Allowed = append(restriction.Allowed, tmpDir)
	}
	return restriction
}

// configWriteGuardError checks a Write target against the Define-owned config
// paths and the knowledge trees. Writing .agents/{agents,teams,flows,skills,rules,crons}/** or
// .agents/settings.json with the file tool bypasses Define's validation and
// never triggers a reload — the write looks successful and takes effect only
// after a restart. Refusing the write points the caller at the Define action
// that owns the path.
//
// Knowledge trees are guarded for the same reason: pages, their generated
// indexes and the derived SQLite index are maintained by the Knowledge tool
// (learn distills pages, curate archives them, reindex rebuilds the index). A
// raw write skips scope resolution, dedup and the index rebuild, and leaves the
// entry invisible or stale until someone notices. Refusing points the caller at
// the Knowledge action that owns the tree.
//
// The check runs on the RESOLVED path: relative spellings, "..", absolute
// paths and symlinked directories all reach the same file, so comparing the
// raw string the caller typed would let any of them write through. The lexical
// path is checked too, so a symlink sitting AT a config path cannot point the
// write elsewhere.
func configWriteGuardError(root, file string) error {
	if err := configWriteGuardForPath(root, file, false); err != nil {
		return err
	}
	return configWriteGuardForPath(root, file, true)
}

func configWriteGuardForPath(root, file string, resolveLinks bool) error {
	rel, ok := configRelativePath(root, file, resolveLinks)
	if !ok {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || parts[0] != ".agents" {
		return nil
	}
	if len(parts) == 2 && parts[1] == "settings.json" {
		return errors.New("refusing to write .agents/settings.json with Write: use Define(action='update_settings') so the change is validated and takes effect on the next turn")
	}
	if len(parts) == 2 && parts[1] == "models.json" {
		return errors.New("refusing to write .agents/models.json with Write: model registry changes need a process restart; edit it by hand and restart")
	}
	// Knowledge trees (Flow-shared, team-private and agent-private) are owned by
	// the Knowledge tool: learn distills and rewrites pages, curate archives
	// them, reindex rebuilds the derived index.
	if parts[1] == "knowledge" {
		return knowledgeWriteGuardError(".agents/knowledge")
	}
	if len(parts) >= 4 && (parts[1] == "agents" || parts[1] == "teams") && parts[3] == "knowledge" {
		return knowledgeWriteGuardError(fmt.Sprintf(".agents/%s/%s/knowledge", parts[1], parts[2]))
	}
	segment := parts[1]
	switch segment {
	case "data":
		return nil
	case "agents":
		return errors.New("refusing to write .agents/agents with Write: use Define(action='create_agent') or Define(action='create_rule') so the change is validated and takes effect on the next turn; to remove a definition use Define(action='delete_agent') or Define(action='delete_rule')")
	case "teams":
		return errors.New("refusing to write .agents/teams with Write: use Define(action='create_team') so the change is validated and takes effect on the next turn; to remove a team use Define(action='delete_team')")
	case "flows":
		return errors.New("refusing to write .agents/flows with Write: the flow graph is bound by Define(action='create_team') (spec.bind); edit it by hand and restart")
	case "skills":
		return errors.New("refusing to write .agents/skills with Write: use Define(action='create_skill') so the change is validated and takes effect on the next turn; to remove a skill use Define(action='delete_skill')")
	case "rules":
		return errors.New("refusing to write .agents/rules with Write: use Define(action='create_rule') so the change is validated and takes effect on the next turn; to remove a rule use Define(action='delete_rule')")
	case "crons":
		return errors.New("refusing to write .agents/crons with Write: use Define(action='create_cron') so the change is validated and takes effect on the next turn; to remove a cron use Define(action='delete_cron')")
	}
	return nil
}

// knowledgeWriteGuardError refuses a Write into a knowledge tree and names the
// tool that owns it.
func knowledgeWriteGuardError(prefix string) error {
	return fmt.Errorf("refusing to write %s with Write: knowledge pages are maintained by the Knowledge tool "+
		"(Knowledge(action='learn') distills pages; Knowledge(action='curate', apply=true) archives them)", prefix)
}

// configRelativePath turns file into a workspace-relative slash path, or
// reports ok=false when the target is not inside the workspace root. When
// resolveLinks is set both sides are resolved through symlinks on the deepest
// existing ancestor, so the comparison happens against the same file the write
// will actually open.
func configRelativePath(root, file string, resolveLinks bool) (string, bool) {
	normalized := strings.ReplaceAll(file, "\\", string(filepath.Separator))
	if strings.TrimSpace(normalized) == "" {
		return "", false
	}
	absRoot := strings.TrimSpace(root)
	if absRoot == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		absRoot = cwd
	}
	resolvedRoot, err := filepath.Abs(absRoot)
	if err != nil {
		return "", false
	}
	resolvedRoot = filepath.Clean(resolvedRoot)

	var abs string
	if filepath.IsAbs(normalized) {
		abs = normalized
	} else {
		abs = filepath.Join(resolvedRoot, normalized)
	}
	abs = filepath.Clean(abs)

	if resolveLinks {
		resolvedRoot = resolveExistingSymlinks(resolvedRoot)
		abs = resolveExistingSymlinks(abs)
	}
	rel, err := filepath.Rel(resolvedRoot, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// resolveExistingSymlinks resolves symlinks on the deepest existing ancestor of
// path and rejoins the missing tail. A path that cannot be resolved (an Lstat
// error other than not-exist, or a remote root) is returned unchanged.
func resolveExistingSymlinks(path string) string {
	existing := path
	var missing []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return path
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return path
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return path
	}
	for _, segment := range missing {
		resolved = filepath.Join(resolved, segment)
	}
	return filepath.Clean(resolved)
}

// dataDirectory is the engine's runtime session data: .agents/data/sessions/
// <id>/{flow,team,agent}.jsonl plus the per-caller state.md files. It is a
// sibling of the knowledge trees under .agents, and nothing about that
// location says "engine internal", so the file tools reach it by default —
// **/*.md finds the state files and Grep finds the raw model output in
// agent.jsonl.
//
// It is denied for every caller, the owner of a session included, for three
// separate reasons:
//
//   - It is not workspace content. The workspace is what the agent is asked
//     to work on; this is the record of the agent doing the work. Reading it
//     is a category error even when it happens to be readable.
//   - agent.jsonl holds raw model output and state.md holds the verbatim
//     todo state, so the directory is a complete transcript — including of
//     *other sessions*, which is a boundary nobody has defined: there is no
//     rule that says a turn may see the transcript of a session it is not
//     part of, and inventing one by accident is how leakage ships.
//   - The agent does not need it. The current turn's context is already in
//     its messages, and everything else it needs it can ask for.
//
// Writes are denied along with reads. The symmetry is not automatic here —
// the restriction is one value applied by both paths — which is exactly why
// it matters: an open write would let a turn append to the engine's own
// event log and forge the record it is being audited by.
//
// The engine's own writers are untouched by this: they go through
// storage.FileStore (see internal/state, internal/storage), which knows
// nothing about workspace requests, so this filter only ever sees the
// directory through an agent's tool call.
const dataDirectory = ".agents/data"

// knowledgeOfAnyOwner builds ".agents/<ownerDir>/*/knowledge": every owner's
// private tree, whoever the owner is. The ids are not known here — and listing
// the disk to learn them would make the filter depend on filesystem state — so
// the owner segment is a wildcard.
func knowledgeOfAnyOwner(ownerDir string) string {
	return path.Join(".agents", ownerDir, "*", "knowledge")
}

// knowledgePrefixOf builds ".agents/<ownerDir>/<ownerID>/knowledge", the
// caller's own private knowledge tree.
func knowledgePrefixOf(ownerDir, ownerID string) string {
	return path.Join(".agents", ownerDir, ownerID, "knowledge")
}
