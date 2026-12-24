package knowledge

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/adrg/frontmatter"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
	"gopkg.in/yaml.v3"
)

// MarkdownStore persists KnowledgeEntry as Markdown files with YAML
// frontmatter. index.md is an index file and is not itself treated as a
// knowledge entry.
type MarkdownStore struct {
	files storage.FileStore
	root  string
}

// markdownWriteMu serialises writes across every MarkdownStore instance.
//
// The mutex used to be a field, but stores are constructed per call site
// (pointer.go, bash_gate.go, app/runtime.go all call NewMarkdownStore), so two
// concurrent writers held different locks and could interleave read-modify-write
// on the same files — upserts read the entry, then both write it. One
// package-level lock is the smallest thing that actually excludes them.
var markdownWriteMu sync.Mutex

func NewMarkdownStore(files storage.FileStore, root string) *MarkdownStore {
	return &MarkdownStore{files: files, root: filepath.Clean(root)}
}

// Exists reports whether the store's root directory exists.
//
// It exists so a caller can tell "no knowledge here" from "knowledge here that
// did not load", which the Load error alone cannot: an absent directory is a
// normal state for every workspace without a knowledge base, but a directory
// that is present and malformed is a broken tree that must not be mistaken for
// an empty one.
func (s *MarkdownStore) Exists() bool {
	return s.files.Exists(s.root)
}

// Load returns the active knowledge index: one entry per file, carrying
// metadata only.
//
// Content is deliberately left empty. The body is read off disk only when
// something actually asks for it — the model's own Read tool, or the write
// paths below via withBody — so nothing in the process holds a knowledge
// document it is not currently using. Loading bodies eagerly is what made
// every knowledge file's full text resident in the process; drop that and a
// store of a thousand entries costs a thousand metadata records instead of a
// thousand documents.
//
// The body is still parsed on this path for one reason: deriving a missing
// Summary (see deriveSummaryFromBody) requires it. It is discarded immediately
// after. Callers that must round-trip a file — Archive, findByID — use load
// with withBody=true instead.
//
// What Load is still the oracle for: it defines the set of entries that exist
// as far as the engine is concerned. The Bash gate
// (internal/agent/bash_gate.go) and the knowledge pointer block
// (internal/knowledge/pointer.go) both ask it "is there anything here?" so
// that what the engine withholds, what it advertises and what the path filter
// hides are all the same set.
func (s *MarkdownStore) Load(ctx context.Context) ([]types.KnowledgeEntry, error) {
	return s.load(ctx, loadOptions{})
}

// loadOptions selects the view load returns. It is a struct rather than two
// booleans because the two flags are independent and a positional call site
// (`load(ctx, true, false)`) reads as neither.
type loadOptions struct {
	// withBody keeps the parsed body on the returned entry. The default
	// view leaves it empty; the write paths (Archive, findByID) need it to
	// round-trip a file.
	withBody bool
	// includeArchived returns archived entries too, which the lifecycle
	// commands require and the default view must not.
	includeArchived bool
}

// load is the single reader behind Load, LoadAll and the write paths. The
// options select which view is wanted; everything else — frontmatter parsing,
// scope validation, ID/status defaults, summary derivation — is the same code
// for every caller, so no two views can disagree about what a file means.
func (s *MarkdownStore) load(ctx context.Context, opts loadOptions) ([]types.KnowledgeEntry, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	paths, err := s.listMarkdown(s.root)
	if err != nil {
		return nil, err
	}

	entries := make([]types.KnowledgeEntry, 0, len(paths))
	for _, path := range paths {
		if filepath.Base(path) == "index.md" {
			continue
		}
		data, err := s.files.Read(path)
		if err != nil {
			return nil, fmt.Errorf("read knowledge %s: %w", path, err)
		}

		var entry types.KnowledgeEntry
		body, err := frontmatter.Parse(strings.NewReader(string(data)), &entry)
		if err != nil {
			return nil, fmt.Errorf("parse knowledge %s: %w", path, err)
		}
		content := strings.TrimSpace(string(body))
		if opts.withBody {
			entry.Content = content
		}
		if entry.Summary == "" {
			entry.Summary = deriveSummaryFromBody(content)
		}
		entry.Path = path
		// Validation runs before the archived filter below, not after: a
		// misplaced file is a broken tree whether or not its status hides it
		// from the index, and reporting it only once someone un-archives it
		// would surface the error long after the edit that caused it.
		if err := s.reconcileScope(&entry); err != nil {
			return nil, err
		}
		if entry.Status == "" {
			entry.Status = "active"
		}
		if entry.ID == "" {
			entry.ID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		}
		if strings.TrimSpace(entry.Topic) == "" {
			if topic := topicFromPath(s.root, path); topic != "" {
				entry.Topic = topic
			}
		}
		if entry.Status == "archived" && !opts.includeArchived {
			continue
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (s *MarkdownStore) Save(ctx context.Context, entry types.KnowledgeEntry) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(entry.ID) == "" {
		return fmt.Errorf("knowledge id is required")
	}
	if entry.Status == "" {
		entry.Status = "active"
	}
	if topic := normalizeTopic(entry.Topic); topic != "" {
		entry.Topic = topic
	}
	if entry.Path == "" {
		entry.Path = s.placementPath(entry)
	}
	if err := s.ensureWithinRoot(entry.Path); err != nil {
		return err
	}
	data, err := encodeMarkdown(entry)
	if err != nil {
		return err
	}
	markdownWriteMu.Lock()
	defer markdownWriteMu.Unlock()
	return s.files.Write(entry.Path, data)
}

// Archive marks a knowledge entry as archived without deleting its file. The
// entry is located by ID (falling back to a <root>/<id>.md path lookup), its
// frontmatter Status is rewritten to "archived", and the file is re-written in
// place. Archived entries are filtered out of Load and search thereafter.
func (s *MarkdownStore) Archive(ctx context.Context, id string) error {
	if err := contextErr(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("knowledge id is required")
	}

	// Read with bodies: this is a read-modify-write of the whole file, and
	// Save re-encodes whatever Content it is handed. Using the body-less Load
	// here would rewrite every archived entry as an empty document.
	entries, err := s.load(ctx, loadOptions{withBody: true})
	if err != nil {
		return err
	}
	var target *types.KnowledgeEntry
	for i := range entries {
		if entries[i].ID == id {
			target = &entries[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("knowledge %q not found", id)
	}

	target.Status = "archived"
	return s.Save(ctx, *target)
}

// FindDuplicate scans the store for an active entry whose metadata overlaps
// the candidate by keyword matching (reusing entryMatches). It returns the
// first match or nil. Matching against empty candidate text is always a
// non-match.
//
// This is the sole remaining caller of entryMatches and is a WRITE-path
// question — "am I about to store a second copy of something already here?" —
// which is why it outlived the retrieval index that entryMatches was written
// for. `heron knowledge` calls it to detect a re-learned entry before writing
// one.
//
// The comparison is asymmetric on purpose: the candidate may be a freshly
// distilled document that still has its Content (that is how the learn path
// calls this), but the stored side is read body-less, so the overlap is
// established against metadata — Title/Summary/Keys. A candidate whose only
// distinguishing text lives in its body can therefore slip past; that is
// preferred to loading every stored body just to answer a dedup question, and
// the ID check below catches the ordinary re-learn case.
func (s *MarkdownStore) FindDuplicate(ctx context.Context, candidate types.KnowledgeEntry) (*types.KnowledgeEntry, error) {
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	entries, err := s.Load(ctx)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimSpace(candidate.Title + " " + candidate.Summary + " " + candidate.Content))
	if query == "" {
		return nil, nil
	}
	for i := range entries {
		entry := entries[i]
		if entry.Status != "active" {
			continue
		}
		if entry.ID == candidate.ID {
			continue
		}
		if entryMatches(entry, query) {
			return &entry, nil
		}
	}
	return nil, nil
}

// UpsertActive writes an entry to the active area. An entry with the same ID is
// overwritten in place. When the caller did not supply a path, an existing file
// with that ID keeps its location and topic instead of creating a second file.
func (s *MarkdownStore) UpsertActive(ctx context.Context, entry types.KnowledgeEntry) (types.KnowledgeEntry, error) {
	if err := contextErr(ctx); err != nil {
		return types.KnowledgeEntry{}, err
	}
	if strings.TrimSpace(entry.ID) == "" {
		return types.KnowledgeEntry{}, fmt.Errorf("knowledge id is required")
	}
	entry.Status = "active"
	if entry.Path == "" {
		existing, err := s.findByID(ctx, entry.ID)
		if err != nil {
			return types.KnowledgeEntry{}, err
		}
		if existing != nil {
			entry.Path = existing.Path
			entry.Topic = existing.Topic
			if entry.Scope.Type == "" {
				entry.Scope = existing.Scope
			}
		}
	}
	if entry.Path == "" {
		entry.Path = s.placementPath(entry)
	}
	if err := s.Save(ctx, entry); err != nil {
		return types.KnowledgeEntry{}, err
	}
	return entry, nil
}

// findByID locates an entry by ID.
func (s *MarkdownStore) findByID(ctx context.Context, id string) (*types.KnowledgeEntry, error) {
	entries, err := s.load(ctx, loadOptions{withBody: true})
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].ID == id {
			return &entries[i], nil
		}
	}
	return nil, nil
}

// LoadAll is like Load but includes archived entries. It is used by the
// lifecycle commands (list/archive) which must observe archived knowledge.
// Like Load it returns metadata only; GC decides on Status/CreatedAt/hit
// counts, never on the body.
//
// It delegates to load rather than repeating the parse loop, which it used to
// do. The duplicate was a correctness hazard the moment validation was added at
// load: the copy did not validate, so a tree that Load rejected would be read
// happily by `heron knowledge gc` and `heron knowledge --list` — the same
// broken tree accepted or rejected depending on which command you ran. One
// reader means one verdict.
func (s *MarkdownStore) LoadAll(ctx context.Context) ([]types.KnowledgeEntry, error) {
	return s.load(ctx, loadOptions{includeArchived: true})
}

// RebuildIndex regenerates the root index.md and one index.md per topic
// directory. The root index navigates topics; each topic index lists its
// entries. Entries without a topic stay listed directly in the root index.
func encodeMarkdown(entry types.KnowledgeEntry) ([]byte, error) {
	meta := entry
	meta.Content = ""
	data, err := yaml.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("marshal knowledge frontmatter: %w", err)
	}
	return []byte("---\n" + string(data) + "---\n\n" + strings.TrimSpace(entry.Content) + "\n"), nil
}

// maxDerivedSummaryRunes bounds a derived summary, in runes rather than bytes
// so a CJK body is cut at the same visual length as a Latin one.
const maxDerivedSummaryRunes = 200

// deriveSummaryFromBody builds a summary for a knowledge file whose
// frontmatter has none, taking the first paragraph that is neither a Markdown
// heading nor blank.
//
// # Why this survived the move to agentic search
//
// It used to exist because Summary was the only text in-memory retrieval could
// match on. Retrieval is gone, but the summary is not: it is what RebuildIndex
// writes into index.md, and what FindDuplicate compares a candidate against
// when deciding whether the learn path is about to write a second copy of
// something already stored. Both of those are *human- and write-facing*
// consumers that read entry.Summary directly.
//
// The field is optional in practice — across this repository's example and
// built-in knowledge, only one file out of 23 declares a summary, and three
// have no frontmatter at all — so without the fallback index.md would list
// most entries with a blank description and dedup would have nothing to
// compare. Deriving at load time fixes that without touching the files: the
// value lives in memory only and is never written back — writing is
// Save/UpsertActive's job, and a load must not mutate the store.
//
// Derivation is a fallback, never a replacement: an explicit frontmatter
// summary always wins, because it is authored deliberately and is a better
// signal than any mechanical first-paragraph cut.
//
// Deterministic by construction: same body in, same summary out. Newlines
// inside the paragraph collapse to single spaces so the result survives being
// rendered inline in a list. A body with no qualifying paragraph (empty, or
// headings only) yields an empty string, which the caller leaves as-is.
func deriveSummaryFromBody(body string) string {
	// Walk lines, not blank-line-separated paragraphs. A Markdown document
	// commonly has a heading immediately followed by its content with no blank
	// line between them (`## Title\n- point`), which is a single paragraph — so
	// a paragraph-level filter that rejects paragraphs *starting* with "#"
	// rejects the heading AND its content together. An entry whose body is
	// nothing but headings and lists then derives no summary at all, and an
	// entry with no summary renders as a blank line in index.md.
	//
	// The scan collects three progressively weaker candidates and stops at the
	// first blank line that follows real content:
	//
	//	prose   — sentences under the title; the best selection signal
	//	items   — list items; still concrete about what the entry covers
	//	heading — the title itself; beats an empty summary
	//
	// A leading heading is a label, not content, so it does NOT end the scan —
	// the scan continues to the prose beneath it. Only content (or a second
	// heading after content) terminates the opening block.
	var heading string
	var items []string
	var prose []string

	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			// A blank line ends the opening block only once something
			// substantive has been gathered; leading blanks are skipped.
			if len(prose) > 0 || len(items) > 0 {
				break
			}
			continue
		}

		switch {
		case strings.HasPrefix(trimmed, "#"):
			if heading == "" {
				heading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
				continue
			}
			// A later heading marks the end of the lead-in section: whatever
			// the document opened with has been collected by now.
			if len(prose) > 0 || len(items) > 0 {
				goto done
			}
		case isListMarker(trimmed):
			if item := strings.TrimSpace(trimmed[1:]); item != "" {
				items = append(items, collapseWhitespace(item))
			}
		default:
			prose = append(prose, trimmed)
		}
	}

done:
	// Preference order: prose, then list items, then the heading. Each is
	// strictly less informative than the one before, but all three beat an
	// empty summary.
	if text := collapseWhitespace(strings.Join(prose, " ")); text != "" {
		return truncateSummary(text, maxDerivedSummaryRunes)
	}
	if len(items) > 0 {
		return truncateSummary(strings.Join(items, "; "), maxDerivedSummaryRunes)
	}
	return truncateSummary(collapseWhitespace(heading), maxDerivedSummaryRunes)
}

// isListMarker reports whether a line opens a Markdown list item. Only the
// leading delimiter is inspected; callers strip it.
func isListMarker(line string) bool {
	if len(line) == 0 {
		return false
	}
	switch line[0] {
	case '-', '*', '+':
		// Require a following space so a line like "-> arrow" is not a list.
		return len(line) > 1 && (line[1] == ' ' || line[1] == '\t')
	default:
		return false
	}
}

func collapseWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// truncateSummary cuts text to limit runes, appending an ellipsis when it had
// to cut. The marker is a single ASCII "...", not "…", so truncation is
// visible in any encoding and the cost is a fixed one byte.
func truncateSummary(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

func contextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

// entryMatches checks if a knowledge entry matches the query.
//
// Only metadata participates: ID, Title, Summary and Keys. The body does not —
// not as a deliberate scoring choice, but because it is not in memory to match
// against (see Load).
//
// # Who still uses this
//
// Not retrieval: since knowledge moved to agentic search (design doc
// skill-progressive-disclosure §3.4), the model finds entries with Grep, and
// this in-memory substring match — no regex, no line numbers, metadata only —
// was strictly weaker than the Grep the agent already has. The index that fed
// it is gone.
//
// One caller remains, and it is a different kind of question: FindDuplicate,
// which asks "does an entry covering this already exist?" before the learn
// path writes a new one. That is a write-path dedup, not a read path — a
// wrong answer costs a duplicate file, never a missing one — and it compares
// a candidate's text against the stored metadata for the same reason
// retrieval did: the stored side is read body-less, so metadata is all there
// is to compare.
//
// The comment is kept (rather than the function being inlined at its one call
// site) because the asymmetry it explains is not visible from FindDuplicate:
// the *candidate* may carry a body, the *stored* entry never does.
func entryMatches(entry types.KnowledgeEntry, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return false
	}

	// The candidate text combines title, summary and body. Preserve exact
	// phrase matching, then fall back to meaningful terms so one extra
	// sentence does not hide an otherwise overlapping entry.
	fields := []string{entry.ID, entry.Title, entry.Summary}
	fields = append(fields, entry.Keys...)
	searchText := strings.ToLower(strings.Join(fields, "\n"))
	if strings.Contains(searchText, query) {
		return true
	}

	for _, term := range knowledgeTerms(query) {
		if strings.Contains(searchText, term) {
			return true
		}
	}
	return false
}

func knowledgeTerms(query string) []string {
	var terms []string
	seen := make(map[string]struct{})
	for _, field := range strings.FieldsFunc(query, func(r rune) bool {
		switch r {
		case ' ', '\t', '\r', '\n', ',', '.', ':', ';', '!', '?',
			'(', ')', '[', ']', '{', '}', '"', '\'', '`', '/', '\\':
			return true
		default:
			return false
		}
	}) {
		field = strings.TrimSpace(field)
		if len([]rune(field)) < 2 {
			continue
		}
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		terms = append(terms, field)
	}
	return terms
}

// Location kinds, as returned by locationScopeOf. The string values are
// deliberately the same words the frontmatter scope uses for team/agent, so an
// error message can print one word for both and read as a single sentence.
const (
	locationGlobal = "global"
	locationAgent  = "agent"
	locationTeam   = "team"
)

// locationScope is the visibility a knowledge file's *location* implies, as
// opposed to the visibility its frontmatter *claims*.
//
// The two used to be independent: a file anywhere under the knowledge root
// could declare any scope, and a scope predicate enforced the declaration at
// retrieval time. That enforcement does not survive agentic search. Once the
// model greps the tree itself (design doc skill-progressive-disclosure §3.4),
// the decision "may this caller see this file?" is made by a path filter on
// the way in, and a path filter cannot read a YAML field out of the file it is
// deciding whether to hand back. A frontmatter scope is therefore
// unenforceable-by-construction, and the only complete guarantee left is that
// visibility is a property of where the file lives.
//
// This type is the single place that convention is encoded. Everything that
// needs to reason about "what does this path mean" — validation here, the
// Grep/Glob path filter in internal/tool/path_scope.go, the Bash gate in
// internal/agent/bash_gate.go, the pointer block in pointer.go — goes through
// locationScopeOf and knowledgeLocationRoots rather than re-deriving the
// layout, or the copies will drift and the drifting one will be the leak.
func (s *MarkdownStore) placementPath(entry types.KnowledgeEntry) string {
	if entry.Path != "" {
		return entry.Path
	}
	root := s.globalRoot()
	name := entry.ID + ".md"
	topic := normalizeTopic(entry.Topic)
	withTopic := func(dir string) string {
		if topic == "" {
			return filepath.Join(dir, name)
		}
		return filepath.Join(dir, topic, name)
	}

	switch strings.ToLower(strings.TrimSpace(entry.Scope.Type)) {
	case "agent":
		if owner := firstNonEmpty(entry.Scope.Agents); owner != "<agent-id>" {
			return withTopic(filepath.Join(s.privateRoot(), "agents", owner, "knowledge"))
		}
	case "team":
		if owner := firstNonEmpty(entry.Scope.Teams); owner != "<agent-id>" {
			return withTopic(filepath.Join(s.privateRoot(), "teams", owner, "knowledge"))
		}
	}
	return withTopic(root)
}

// globalRoot is the store's own root when the store is the global knowledge
// store, and the config root's knowledge directory when it is not — which is
// how a global store rooted at ".agents/knowledge" and a private store rooted
// at ".agents/agents/<id>/knowledge" both produce paths under the same
// ".agents" prefix.
func (s *MarkdownStore) globalRoot() string {
	if root, ok := s.configRoot(); ok {
		return filepath.Join(root, knowledgeLocationRoots.Global)
	}
	return s.root
}

// privateRoot is the config root (".agents"), derived from the store root so
// the same relative prefix is used no matter which of the two store shapes is
// in play.
func (s *MarkdownStore) privateRoot() string {
	if root, ok := s.configRoot(); ok {
		return root
	}
	return s.root
}

// configRoot derives the ".agents" directory or an equivalent absolute path
// from the store's root, by trimming the trailing knowledge-location segments
// (and, for a private store, the owner segments above them). It reports false
// when the root is not a recognizable knowledge location at all, in which case
// callers treat the store root as the base — the same fallback the old
// type-scoped layout used, and the only option that keeps a store built over
// an arbitrary directory usable.
func (s *MarkdownStore) configRoot() (string, bool) {
	segments := pathSegments(s.root)
	// Walk to the last "knowledge" segment, which is the directory holding the
	// files this store lists. Everything before it is the config root, or an
	// owner directory inside one.
	knowledgeAt := -1
	for i := len(segments) - 1; i >= 0; i-- {
		if segments[i] == knowledgeLocationRoots.Global {
			knowledgeAt = i
			break
		}
	}
	if knowledgeAt < 0 {
		return "", false
	}

	// A private store's root is <configRoot>/agents/<id>/knowledge (or
	// .../teams/<id>/knowledge): directly above "knowledge" sit the owner id and
	// the owner directory, so the config root is two segments further up than it
	// is for a global store. Checking ownership this way — rather than by "does
	// an agents/ segment appear anywhere" — keeps a global store rooted at
	// .agents/knowledge/configRoot from being mistaken for a private one.
	if knowledgeAt >= 2 {
		ownerDir := segments[knowledgeAt-2]
		if ownerDir == knowledgeLocationRoots.Agents || ownerDir == knowledgeLocationRoots.Teams {
			return joinSegments(segments[:knowledgeAt-2]), true
		}
	}
	return joinSegments(segments[:knowledgeAt]), true
}

// joinSegments rebuilds a path from segments. Segment lists produced by
// pathSegments carry a leading "" for an absolute path (the empty first field of
// "/ws/.agents"), and filepath.Join drops it — so that marker is turned back
// into a leading separator here. Losing it would silently turn an absolute
// config root into a relative one, and a path derived from it would then be
// resolved against the process cwd instead of the filesystem root.
//
// An empty list means the whole path was consumed, which only happens for a
// store rooted at the filesystem root. That is returned as "/" rather than ""
// because filepath.Join treats "" as its next argument.
func joinSegments(segments []string) string {
	if len(segments) == 0 {
		return "/"
	}
	if segments[0] == "" {
		return "/" + filepath.Join(segments[1:]...)
	}
	return filepath.Join(segments...)
}

// scopeDir is the legacy type-scoped directory mapping. It is no longer used by
// Save (see placementPath) and survives only because the layered-layout test
// pins its behaviour.
//
// Deprecated: the type-scoped layout cannot express an owner, and a private
// knowledge file without an owner directory is unenforceable by path.
func scopeDir(scopeType string) string {
	switch scopeType {
	case "team", "agent":
		return scopeType
	default:
		return "flow"
	}
}
