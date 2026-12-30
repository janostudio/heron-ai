package knowledge

import (
	"context"
	"path"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
)

// KnowledgePointer answers "where may this agent look for knowledge?"
//
// It replaces the per-query injector. Retrieval is agentic search now: the
// model greps the knowledge trees itself with Grep/Glob/Read, and the path
// filter in internal/tool/path_scope.go enforces who may see which tree
// (design doc skill-progressive-disclosure §3.4.1). What the model cannot
// discover on its own is *that a knowledge base exists and where it lives* —
// a workspace with no knowledge directory looks exactly like one whose
// knowledge the model simply did not think to search. So the engine's whole
// remaining job at prompt time is to name the readable directories and say
// they are searched, not read.
//
// # Why this is a fixed block and not a retrieval result
//
// The block this replaces was `- <title> [<id>]: <summary>` per matching
// entry, rebuilt every turn from the query. That had two costs that no
// implementation could remove:
//
//   - it grew with the corpus (a hundred entries meant a hundred lines in
//     every prompt, whether or not any was relevant), and
//   - it varied with the query, so it could never be a stable prefix and the
//     provider's prompt cache missed on it every turn.
//
// The pointer block is constant for a given agent: it mentions directories,
// never entries. Zero tokens grow with the knowledge base, and being
// query-independent is what lets the caller mark it `stable` and keep it in
// the cached prefix across turns.
//
// # The directory list is a path-filter restatement
//
// The private directories it names are exactly the ones the agent's
// Grep/Glob/Read can reach: .agents/knowledge for everyone, plus
// .agents/agents/<self>/knowledge and .agents/teams/<team>/knowledge, each
// only while it holds at least one loadable entry. Naming a directory the
// path filter denies would be worse than naming none: the model would grep
// it, get "no matches", and conclude the knowledge base is empty rather than
// that it is not its own.
//
// The entry requirement is the same rule internal/agent's Bash gate uses
// (hasPrivateKnowledge): an empty directory, or one holding only index.md or
// archived entries, protects nothing, grants nothing, and is not a place the
// model can find anything. It is therefore not advertised. Both sides read
// MarkdownStore.Load, so the gate and the pointer agree by construction.
type KnowledgePointer struct {
	files   storage.FileStore
	global  string
	private string
	// readRoots are the read-only directories mounted outside the workspace
	// (repo checkouts, the workspace's own knowledge tree). They are named for
	// the same reason the knowledge directories are: what the model cannot
	// infer is that these places exist. Told nothing, an agent looking for a
	// repo invents a plausible root ("/project/repos") and spends calls on
	// paths that never existed.
	readRoots []string
}

// NewKnowledgePointer builds a pointer over the same file store the knowledge
// trees live in. global and private are the two roots the engine derives from
// its workspace and config roots — ".agents/knowledge" and ".agents" in
// production (see internal/app). They are parameters rather than literals
// because the app may hold an absolute config root, and a block that named
// the wrong path would be an instruction to search the wrong tree.
func NewKnowledgePointer(files storage.FileStore, global, privateRoot string, readRoots ...string) *KnowledgePointer {
	roots := make([]string, 0, len(readRoots))
	for _, root := range readRoots {
		if trimmed := strings.TrimSpace(root); trimmed != "" {
			roots = append(roots, trimmed)
		}
	}
	return &KnowledgePointer{files: files, global: global, private: privateRoot, readRoots: roots}
}

// agentInputs is the resolved set of readable knowledge trees for one caller:
// the directories Text renders, plus whether any of them is a private tree
// (which is what decides the extra "these are yours" sentence).
type agentInputs struct {
	globalDir  string
	agentDir   string
	teamDir    string
	hasPrivate bool
}

// inputsFor resolves which of the three trees this caller may read.
//
// Every tree is named only when it holds entries. A directory that is absent or
// empty (including one holding only index.md) is not advertised: the block
// tells the model to read the index first, so naming an empty `.agents/knowledge`
// costs calls on every such workspace and naming a missing one produces a
// failed `ls`/`cat` the model did not need to make.
//
// Errors from a probe are recorded as "has entries" — see hasEntries for why
// that direction is the safe one at a prompt-building call site.
func (p *KnowledgePointer) inputsFor(ctx context.Context, agentID, teamID string) agentInputs {
	inputs := agentInputs{}
	if p.global != "" && hasEntries(ctx, p.files, p.global) {
		inputs.globalDir = p.global
	}
	if agentID != "" {
		dir := path.Join(p.private, knowledgeLocationRoots.Agents, agentID, knowledgeLocationRoots.Global)
		if hasEntries(ctx, p.files, dir) {
			inputs.agentDir = dir
			inputs.hasPrivate = true
		}
	}
	if teamID != "" {
		dir := path.Join(p.private, knowledgeLocationRoots.Teams, teamID, knowledgeLocationRoots.Global)
		if hasEntries(ctx, p.files, dir) {
			inputs.teamDir = dir
			inputs.hasPrivate = true
		}
	}
	return inputs
}

// Text renders the pointer block for one caller, or "" when the pointer is
// not configured.
//
// The empty return is a real outcome, not an error path: a TurnLoop built
// without a file store (most tests, and the CLI paths that build no
// knowledge-capable runtime) has no knowledge to point at, and a block
// reading "search .agents/knowledge/" there would cost tokens every turn to
// send the model at a tree the engine cannot even read.
//
// The block is otherwise unconditional, including for a workspace with no
// knowledge files yet. .agents/knowledge/ is readable by everyone regardless
// of whether it currently holds anything, and naming it is what lets the
// model tell "this workspace has a knowledge area and it is empty" from "this
// workspace has no such concept".
func (p *KnowledgePointer) Text(ctx context.Context, agentID, teamID string) string {
	if p == nil || p.files == nil || strings.TrimSpace(p.global) == "" {
		return ""
	}
	inputs := p.inputsFor(ctx, agentID, teamID)
	dirs := make([]string, 0, 3)
	if inputs.globalDir != "" {
		dirs = append(dirs, inputs.globalDir)
	}
	if inputs.agentDir != "" {
		dirs = append(dirs, inputs.agentDir)
	}
	if inputs.teamDir != "" {
		dirs = append(dirs, inputs.teamDir)
	}
	if len(dirs) == 0 && len(p.readRoots) == 0 {
		return ""
	}
	return renderPointerBlock(dirs, inputs.hasPrivate, p.readRoots)
}

// renderPointerBlock is the block's exact text. It is a pure function of the
// directory list so the wording — which is the entire product of this file —
// is testable without building a tree.
//
// The wording carries three facts the model cannot infer:
//
//   - the directories, so it knows where to look;
//   - that knowledge is NOT pre-injected, so it does not answer "there is no
//     knowledge on this" from an empty prompt;
//   - that Grep/Glob/Read are the way in, which is the actual mechanism.
//
// The private-directory sentence is conditional because a private tree is
// usually absent, and claiming ownership of one that does not exist would
// invite a search of a non-existent path.
func renderPointerBlock(dirs []string, hasPrivate bool, readRoots []string) string {
	var b strings.Builder
	b.WriteString("## Knowledge Base\n")
	b.WriteString("Reference knowledge for this workspace lives in files, not in this prompt: ")
	b.WriteString("knowledge entries are NOT injected here. Nothing in this section is an\n")
	b.WriteString("entry — it only says where to look.\n\n")
	b.WriteString("If the Knowledge tool is available, call\n")
	b.WriteString("Knowledge(action=\"find\", query=\"<your question>\") first: it ranks question\n")
	b.WriteString("clusters (topics) by how many of the query's terms each cluster covers and\n")
	b.WriteString("returns the best few clusters. Then read the cluster in one call:\n")
	b.WriteString("Knowledge(action=\"read\", id=\"<topic>\"). If Knowledge is not available, or\n")
	b.WriteString("returns nothing, search the knowledge directories with Grep (search by\n")
	b.WriteString("pattern), Glob (list files) and then Read (open one). Do this before\n")
	b.WriteString("concluding there is no guidance on a topic.\n\n")
	if len(dirs) > 0 {
		b.WriteString("Readable knowledge directories:\n")
		for _, dir := range dirs {
			b.WriteString("- ")
			b.WriteString(dir)
			b.WriteString("/\n")
		}
	}
	if hasPrivate {
		b.WriteString("\nThe agent-private and team-private directories above are yours; other\n")
		b.WriteString("agents' and teams' private knowledge is not readable and will not match.\n")
	}
	if len(readRoots) > 0 {
		// Absolute, because a relative example is what invites the model to
		// invent its own absolute form. These are mounts: readable with the same
		// tools, never writable.
		b.WriteString("\nAlso readable outside this workspace (mounted read-only; writes are refused):\n")
		for _, root := range readRoots {
			b.WriteString("- ")
			b.WriteString(root)
			b.WriteString("\n")
		}
	}
	b.WriteString("\nKnowledge files are Markdown with YAML frontmatter (id, kind, topic, title,\n")
	b.WriteString("summary, scope). Each topic is a question cluster: <topic>/index.md is the\n")
	b.WriteString("cluster page (its question, other phrasings, covered sub-questions and its\n")
	b.WriteString("entries); Knowledge(action=\"read\", id=\"<topic>\") returns it. A topic index\n")
	b.WriteString("lists at most the first 30 entries; Knowledge(list --topic <t> --limit 200)\n")
	b.WriteString("returns up to 200 of them. When the same subject exists in a private layer and in flow, prefer the entry closer to your own\n")
	b.WriteString("layer. Prefer an entry whose frontmatter matches the situation at hand over your\n")
	b.WriteString("own recollection; the body, not the summary, is the source.")
	return b.String()
}

// hasEntries reports whether dir holds at least one entry MarkdownStore.Load
// would return.
//
// "Loadable entries" and not "directory exists" is the boundary R4 already
// settled for the Bash gate, and for the same reason: an empty directory, or
// one holding only index.md, or one whose entries are all archived, is not
// somewhere the model can find anything, so advertising it would be an
// instruction to search a place with no content. Load is the oracle because
// it is also what decides what R1 makes visible — it skips index.md, skips
// archived entries and derives a summary — so "what the pointer advertises"
// and "what the tools can return" cannot drift apart.
//
// A read error counts as "has entries". That looks like the optimistic
// direction and is; the alternative is a pointer that silently omits a tree
// the model can in fact read whenever a transient read fails, and the model
// has no way to tell "no knowledge here" from "the probe failed". Naming a
// directory that turns out to be empty costs one Grep with no matches — a
// result the model already understands — so the two mistakes are not
// symmetric and this is the cheaper one.
//
// A missing directory is not an error and reports false: most agents have no
// private tree, which is the common case, not a failure.
func hasEntries(ctx context.Context, files storage.FileStore, dir string) bool {
	if files == nil || strings.TrimSpace(dir) == "" {
		return false
	}
	store := NewMarkdownStore(files, dir)
	if !store.Exists() {
		return false
	}
	entries, err := store.Load(ctx)
	if err != nil {
		return true
	}
	return len(entries) > 0
}
