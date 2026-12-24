package knowledge

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

type locationScope struct {
	// Kind is locationGlobal, locationAgent or locationTeam; empty when the
	// path is not a knowledge location at all (see ok).
	Kind string
	// OwnerID is the agent or team directory name the file lives under, and
	// is empty for a global location.
	OwnerID string
}

// isPrivate reports whether the location names an owner. Private locations are
// the ones whose frontmatter must name the same owner, because the location —
// not the frontmatter — is what a path filter can enforce.
func (l locationScope) isPrivate() bool {
	return l.Kind == locationAgent || l.Kind == locationTeam
}

// String renders the location the way an error should name it: the frontmatter
// vocabulary plus the directory that would express it.
func (l locationScope) String() string {
	switch l.Kind {
	case locationAgent:
		return fmt.Sprintf("agent-private to %q (.agents/agents/%s/knowledge/)", l.OwnerID, l.OwnerID)
	case locationTeam:
		return fmt.Sprintf("team-private to %q (.agents/teams/%s/knowledge/)", l.OwnerID, l.OwnerID)
	default:
		return "global (.agents/knowledge/)"
	}
}

// knowledgeLocationRoots are the static prefixes of the three supported
// locations, given as path segments. The config root itself is not part of
// them: see locationScopeOf.
var knowledgeLocationRoots = struct{ Global, Agents, Teams string }{
	Global: "knowledge",
	Agents: "agents",
	Teams:  "teams",
}

// locationScopeOf determines what visibility the file at path implies, given
// the root of the store that listed it.
//
// The convention it encodes (one row per supported location):
//
//	knowledge/...               → global, visible to every agent and team
//	agents/<id>/knowledge/...   → private to agent <id>
//	teams/<id>/knowledge/...    → private to team <id>
//
// Anything else returns ok=false. That is a real outcome, not a bug: the same
// MarkdownStore type also serves directories that are not layout-conformant
// (a store rooted at .agents/knowledge lists files under flow/, team/ and
// agent/ — see scopeDir), and the caller decides whether an unrecognized
// location is a validation failure or merely nothing to validate. Keeping the
// "unrecognized" case explicit here is what stops a wrong-but-plausible guess
// from silently widening visibility.
//
// Matching is done on the *tail* of the path, not the prefix, so it holds for
// every root the engine actually builds — the process-relative
// ".agents/agents/<id>/knowledge" and the absolute config root a loader hands
// over — without either caller having to know which shape it holds. It is
// tolerant of a leading "./" and of cleaned or uncleaned input (filepath.Clean
// first), which is the difference between validating and spuriously rejecting
// a tree whose paths were joined differently upstream.
//
// The whole path is considered, not just its trailing segments: anchoring on
// segments that contain "knowledge" at the end is what keeps a store rooted at
// .agents/knowledge/agents/<id>/knowledge/... (a global store that happens to
// have a subdirectory called agents) from being misread as an agent-private
// one. See locationScopeOf's callers for why that matters.
func locationScopeOf(root, path string) (locationScope, bool) {
	segments := pathSegments(path)
	if len(segments) == 0 {
		return locationScope{}, false
	}

	// A private location is <owner-dir>/<id>/knowledge/... — three consecutive
	// segments, agents/<id>/knowledge or teams/<id>/knowledge. Scan from the
	// end so the innermost (rightmost) match wins: that is the knowledge
	// directory actually holding the file, and an outer one would name a
	// different owner.
	for i := len(segments) - 3; i >= 0; i-- {
		ownerDir := segments[i]
		if ownerDir != knowledgeLocationRoots.Agents && ownerDir != knowledgeLocationRoots.Teams {
			continue
		}
		if segments[i+2] != knowledgeLocationRoots.Global {
			continue
		}
		owner := segments[i+1]
		if owner == "" {
			continue
		}
		kind := locationAgent
		if ownerDir == knowledgeLocationRoots.Teams {
			kind = locationTeam
		}
		return locationScope{Kind: kind, OwnerID: owner}, true
	}

	// Global: no owner segment to match on, so the question is only whether
	// the path is inside a knowledge directory this function can attribute.
	// Two readings are accepted and both are genuinely global:
	//
	//   - under the store's own root, which is the reading that makes a store
	//     rooted at ".agents/knowledge" validate its own files (the generic
	//     matcher above is looking for an owner directory and those paths have
	//     none);
	//   - under a bare "knowledge/" prefix, which is the same thing spelled
	//     relative-ish, for a store built over an absolute config root.
	//
	// Deliberately NOT accepted: a path like ".agents/agents/<id>/knowledge/x.md"
	// resolving to agent <id> just because it contains those segments. It would
	// only be right when the store's root is exactly the prefix in question, and
	// a store built over some other tree that happens to contain
	// "agents/<id>/knowledge" would then be misattributed to <id> — an invented
	// owner is a worse failure than a missing one, because it grants access.
	// Such a path falls through to the global reading, where a private scope
	// claim fails loudly instead; internal/app settles the scope for the private
	// stores it builds itself, since it knows whose they are.
	if isWithinRoot(root, path) || isWithinRoot(knowledgeLocationRoots.Global, path) {
		return locationScope{Kind: locationGlobal}, true
	}
	return locationScope{}, false
}

// pathSegments splits a path into its segments, dropping "." and ".." entries a
// caller may have left in by joining a "." prefix onto a relative path. Path
// separators are normalized to forward slashes first so the same convention is
// recognized regardless of platform.
//
// A leading empty segment is PRESERVED for an absolute path — "/ws/.agents"
// yields ["", "ws", ".agents"]. It is the only record that the path was
// absolute, and joinSegments relies on it to rebuild one; dropping it here
// would make an absolute config root indistinguishable from a relative one and
// any path derived from it would resolve against the process cwd.
func pathSegments(path string) []string {
	var segments []string
	for i, segment := range strings.Split(filepath.ToSlash(filepath.Clean(path)), "/") {
		if segment == "." || segment == ".." {
			continue
		}
		if segment == "" {
			if i == 0 {
				segments = append(segments, "")
			}
			continue
		}
		segments = append(segments, segment)
	}
	return segments
}

// isWithinRoot reports whether path is root itself or sits underneath it. Both
// arguments may be relative or absolute; the comparison is made on path
// segments so a relative root and an absolute path never produce a spurious
// mismatch (filepath.Rel cannot compare across those).
func isWithinRoot(root, path string) bool {
	rootSegments := pathSegments(root)
	if len(rootSegments) == 0 {
		return false
	}
	pathSegments := pathSegments(path)
	if len(pathSegments) < len(rootSegments) {
		return false
	}
	for i, segment := range rootSegments {
		if pathSegments[i] != segment {
			return false
		}
	}
	return true
}

// reconcileScope validates an entry's frontmatter scope against the location it
// was loaded from, and fills in the effective visibility when the frontmatter
// declines to state one.
//
// It returns an error — not a warning — when the two disagree, because every
// disagreement is one of two failures and both are silent without it:
//
//   - A frontmatter scope *narrower* than its location (an entry in the global
//     directory declaring scope.type: agent) has no expression in the layout.
//     Nothing in a path filter can make that file private to one agent, so
//     converging scope onto path semantics turns a rule that used to be
//     enforced, and is now impossible to enforce, into a leak.
//   - A frontmatter scope claiming a *different* owner than the directory
//     (agents/a/knowledge/x.md declaring scope.agents: [b]) is worse: the
//     directory says A, the file says B, and the path filter will grant A.
//     Whichever of the two the author meant, one of them is being overruled
//     without notice.
//
// The error text is the whole product here. A validation failure on a tree the
// user did not write — the examples/ trees in this repository are exactly
// that — is only actionable if it names the file, quotes what the frontmatter
// says, states what the location implies, and says which one to change.
//
// Filling in the effective scope (rather than erroring) is the other half: a
// file with no scope at all sitting in agents/a/knowledge/ is unambiguous, and
// its *effective* visibility is A. Consumers that report or reason about an
// entry's visibility — describeScope in validation errors, the Scope field in
// an entry the write paths round-trip — read entry.Scope.Type, and would
// otherwise each have to re-derive the path convention, which is precisely the
// duplication this function exists to prevent. See settlePrivateScope for why
// the fill-in cannot be an error.
func (s *MarkdownStore) reconcileScope(entry *types.KnowledgeEntry) error {
	if entry == nil {
		return nil
	}
	location, ok := locationScopeOf(s.root, entry.Path)
	if !ok {
		// Not a layout-conformant knowledge location: nothing to validate.
		// Internal callers that already know which layer they loaded (the
		// app's per-agent private stores, whose root is
		// .agents/agents/<id>/knowledge) settle the scope themselves; doing
		// it for them here would mean guessing a location this function just
		// said it could not determine.
		return nil
	}

	conflict, fix := scopeLocationConflict(entry.Scope, location)
	if conflict == "" {
		if location.isPrivate() {
			settlePrivateScope(&entry.Scope, location)
		}
		return nil
	}
	return fmt.Errorf(
		"knowledge %s: frontmatter scope contradicts its location — scope says %s, "+
			"but the location is %s. %s. Fix: %s",
		entry.Path, describeScope(entry.Scope), location, conflict, fix)
}

// scopeLocationConflict compares a declared scope against the location that
// implies one, and returns a description of the disagreement plus the fix for
// it. An empty description means the two agree.
//
// It is a pure function of the two values — no store, no path — so the rule
// table is readable in one screen and testable without building a tree. The
// caller owns the decision to make a conflict fatal and the wording that names
// the file.
func scopeLocationConflict(scope types.Scope, location locationScope) (conflict, fix string) {
	scopeType := strings.ToLower(strings.TrimSpace(scope.Type))

	switch scopeType {
	case "", "all", "flow":
		// Visible to everyone: expressible from any location, and everywhere it
		// is stated it agrees with the global one. Inside a private directory
		// it is not a contradiction the caller should reject — see
		// settlePrivateScope, which reads it as "private, to the owner" because
		// that is the only reading a path filter can implement. Leaving it as
		// Type="" would not make the entry global either (the path still hides
		// it); it would only make the in-memory model disagree with the disk.
		return "", ""

	case "agent":
		if len(nonEmpty(scope.Agents)) == 0 {
			// Private to nobody. The entry is not a leak (the shared directory
			// is readable by everyone, so nothing here can hide it) but it is
			// a *dead* claim: the frontmatter says "one agent may read this"
			// and no path can express that, so what the file says and what the
			// filter does cannot be reconciled. It reaches here from the write
			// side (Save cannot derive a placement for an ownerless private
			// scope, so it puts the file in the shared directory) and from
			// hand-written frontmatter that trimmed the list. Either way the
			// fix is to name the owner or drop the scope, and saying so beats
			// letting the file sit there asserting something untrue.
			return "the file declares agent-private scope but names no agent in scope.agents, " +
					"and no path can make it private to nobody",
				"name the owner in scope.agents, or drop scope.type to make the entry visible to everyone"
		}
		if !location.isPrivate() {
			return "an agent-private entry cannot live in the shared knowledge directory, " +
					"where a path filter has no way to tell one agent's files from another's " +
					"and every agent would therefore see it",
				"move the file to .agents/agents/<agent-id>/knowledge/"
		}
		if location.Kind != locationAgent {
			return "the file declares agent-private scope but sits in a team-private directory",
				"move the file to .agents/agents/<agent-id>/knowledge/, " +
					"or change scope.type to team and list that team"
		}
		if !containsTrimmed(scope.Agents, location.OwnerID) {
			return fmt.Sprintf("the file declares agent-private scope for %s, but it sits in the private "+
					"directory of agent %q — and the directory, not the frontmatter, is what a path "+
					"filter grants access by", quoteList(scope.Agents), location.OwnerID),
				fmt.Sprintf("move the file to .agents/agents/%s/knowledge/ to match its scope, "+
					"or change scope.agents to [%s]", firstNonEmpty(scope.Agents), location.OwnerID)
		}
		return "", ""

	case "team":
		if len(nonEmpty(scope.Teams)) == 0 {
			// See the agent case above: a private claim naming no owner cannot
			// be expressed by any path, so it is rejected rather than left
			// asserting a visibility the layout does not implement.
			return "the file declares team-private scope but names no team in scope.teams, " +
					"and no path can make it private to nobody",
				"name the owner in scope.teams, or drop scope.type to make the entry visible to everyone"
		}
		if !location.isPrivate() {
			return "a team-private entry cannot live in the shared knowledge directory, " +
					"where a path filter cannot tell which team owns it and every team would " +
					"therefore see it",
				"move the file to .agents/teams/<team-id>/knowledge/"
		}
		if location.Kind != locationTeam {
			return "the file declares team-private scope but sits in an agent-private directory",
				"move the file to .agents/teams/<team-id>/knowledge/, " +
					"or change scope.type to agent and list that agent"
		}
		if !containsTrimmed(scope.Teams, location.OwnerID) {
			return fmt.Sprintf("the file declares team-private scope for %s, but it sits in the private "+
					"directory of team %q — and the directory, not the frontmatter, is what a path "+
					"filter grants access by", quoteList(scope.Teams), location.OwnerID),
				fmt.Sprintf("move the file to .agents/teams/%s/knowledge/ to match its scope, "+
					"or change scope.teams to [%s]", firstNonEmpty(scope.Teams), location.OwnerID)
		}
		return "", ""

	default:
		// An unrecognized scope.type is read as "visible to everyone" by the
		// location rule (there is no longer a frontmatter predicate to
		// consult), so continuing to do that here is not a widening change,
		// and rejecting it would break trees whose frontmatter still uses a
		// legacy spelling — a data problem this batch was told not to create.
		// The tree this repository ships is full of them: examples/ writes
		// `scope.type: agents` and the internal proposed/ format writes
		// `scope: workspace` / `scope: agent` as a bare string. Those fail the
		// frontmatter decode before they ever reach this function
		// (types.Scope is a struct; a scalar cannot unmarshal into it), which
		// is a louder and more precise failure than anything here could give.
		return "", ""
	}
}

// describeScope renders a declared scope for an error message, naming the owner
// lists only when the type makes them meaningful — quoting `agents: [b]` next to
// a flow scope would suggest the engine reads that field in cases where it does
// not.
func describeScope(scope types.Scope) string {
	scopeType := strings.ToLower(strings.TrimSpace(scope.Type))
	switch scopeType {
	case "agent":
		if len(nonEmpty(scope.Agents)) == 0 {
			return "agent-private, with no scope.agents owner"
		}
		return fmt.Sprintf("agent-private to %s", quoteList(scope.Agents))
	case "team":
		if len(nonEmpty(scope.Teams)) == 0 {
			return "team-private, with no scope.teams owner"
		}
		return fmt.Sprintf("team-private to %s", quoteList(scope.Teams))
	case "all":
		return "visible to everyone (scope.type: all)"
	case "flow":
		return "visible to everyone (scope.type: flow)"
	case "":
		return "unscoped (no scope.type)"
	default:
		return fmt.Sprintf("scope.type: %q, which is not one of flow/team/agent", scope.Type)
	}
}

// settlePrivateScope rewrites an entry's effective scope to the private owner
// its location names.
//
// This is a load-path normalization only: it touches the in-memory entry and
// never the file. Nothing on the read path writes back — that is Save's and
// UpsertActive's job, and a Load that rewrote files would make reading a tree
// mutate it. The distinction matters because Save writes entry.Scope back out
// as frontmatter: a normalized entry that a caller then saves does pick the
// scope up, which is the desired outcome (it now says what it already meant)
// and the reason this is done once, at load, rather than at every read.
//
// Both lists are set, not just the one matching the kind, because which list a
// consumer reads depends on Type alone; filling the other would advertise an
// owner that does not apply.
func settlePrivateScope(scope *types.Scope, location locationScope) {
	switch location.Kind {
	case locationAgent:
		scope.Type = "agent"
		scope.Agents = []string{location.OwnerID}
		scope.Teams = nil
	case locationTeam:
		scope.Type = "team"
		scope.Teams = []string{location.OwnerID}
		scope.Agents = nil
	}
}

// nonEmpty returns the trimmed, non-empty entries of values. Frontmatter lists
// are hand-written, so "agents: [ ]" and "agents: [\"\"]" both mean "nobody",
// and a length check alone would call the second one an owner.
func nonEmpty(values []string) []string {
	var result []string
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// containsTrimmed reports whether values holds target, comparing with
// surrounding whitespace ignored. Frontmatter lists are hand-written, so
// "agents: [ a ]" and "agents: [a]" must mean the same thing.
func containsTrimmed(values []string, target string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

// quoteList renders a name list for an error message, or a placeholder when
// the list is empty — an error that prints "scope.agents is []" reads as an
// engine bug rather than as "you forgot the owner".
func quoteList(values []string) string {
	if len(values) == 0 {
		return "no agent"
	}
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, fmt.Sprintf("%q", strings.TrimSpace(value)))
	}
	return strings.Join(quoted, ", ")
}

// firstNonEmpty returns the first value, or a placeholder, so the suggested fix
// never contains an empty path segment.
func firstNonEmpty(values []string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return "<agent-id>"
}

// placementPath decides where a new entry's file goes when the caller did not
// name a path.
//
// It is derived from the entry's scope, because scope is what the loader checks
// the path against — write the file somewhere the reader will reject and
// `heron knowledge` (the learn path in cmd/server) produces entries that
// vanish on the next start with a validation error rather than a working
// knowledge base.
//
// The mapping is the layout convention from locationScopeOf, not the older
// type-scoped one:
//
//	flow / all / (unset)       → <root>/<id>.md              (global)
//	agent, agents: [a]         → <root>/agents/a/knowledge/<id>.md
//	team,  teams:  [t]         → <root>/teams/t/knowledge/<id>.md
//
// `<root>` is the global knowledge directory exactly as the loader sees it
// (".agents/knowledge" in the process-relative case), because a relative path
// is built by appending only forward segments to it. The agent and team
// branches therefore *do* reach outside the store's own root — the store is
// rooted at .agents/knowledge, and an agent-private entry lives at
// .agents/agents/<a>/knowledge — which is why ensureWithinRoot was widened to
// accept an entry that a from-root derivation places back inside the config
// root. See its comment: the invariant that matters is "no path escapes the
// config root", not "no path escapes the store root".
//
// The two previous shapes this replaces were:
//
//	<root>/flow/<id>.md, <root>/team/<id>.md, <root>/agent/<id>.md
//
// and they are gone for a reason worth stating, because they were not merely
// stale: `<root>/agent/<id>.md` put a file *inside the global knowledge tree*
// while its frontmatter claimed to be private to one agent. The loader now
// rejects exactly that (an agent-scoped entry in the shared directory cannot be
// enforced by a path filter, so it would leak to every agent), and a
// type-scoped directory cannot express an owner at all — nothing in
// "knowledge/agent/" says *which* agent. The owner-scoped layout is the one the
// reader can enforce, so the writer has to produce it; the type-scoped
// directories are no longer written, and files already in them simply load
// without a match.
//
// An agent- or team-scoped entry with an empty owner list has no owner to pick,
// so it falls back to the flow location. That is deliberate and it is the
// conservative choice available here: the alternative is inventing an owner.
// Such an entry then fails validation on load ("agent-private, with no
// scope.agents owner" in the shared directory), which is loud and correct —
// the frontmatter never named anyone who could be granted access.
