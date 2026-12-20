package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/adrg/frontmatter"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	// DigestRootDir is where distilled entries and the learn checkpoint live.
	DigestRootDir = ".agents/knowledge"
	// DigestSessionsDir is the directory each session's event streams live in.
	DigestSessionsDir = ".agents/data/sessions"

	defaultMaxSourceChars = 4000
	defaultMaxBatchChars  = 48000
	maxRelatedEntries     = 8
)

// ErrDigestBusy is returned when another digest run is in flight, either in
// this process or in another process sharing the workspace.
var ErrDigestBusy = errors.New("knowledge digest is already running")

// Learn statuses reported per session.
const (
	LearnStatusLearned             = "learned"
	LearnStatusNoNewEvents         = "no_new_events"
	LearnStatusNoDistillableEvents = "no_distillable_events"
	LearnStatusNoNewKnowledge      = "no_new_knowledge"
	LearnStatusFailed              = "failed"
)

// DigestOptions configures a DigestService.
type DigestOptions struct {
	Files    storage.FileStore
	Provider types.ModelProvider
	// SummaryModel resolves the model a summarization call runs on. Empty
	// result uses the provider's default model. It is a function because the
	// setting is part of the definition snapshot and can change on reload.
	SummaryModel func() string
	// SystemPrompt resolves a custom summarizer system prompt; empty uses the
	// built-in default. When both are set this wins over SystemPromptFile.
	SystemPrompt func() string
	// SystemPromptFile resolves a workspace-relative path whose content is used
	// as the summarizer system prompt when SystemPrompt yields no text.
	SystemPromptFile func() string
	// Root is the knowledge directory (default DigestRootDir).
	Root string
	// SessionsDir is the session directory (default DigestSessionsDir).
	SessionsDir string
	// MaxSourceChars bounds one event fragment sent to the summarizer.
	MaxSourceChars int
	// MaxBatchChars bounds one summarization request; larger event sets are
	// split into sequential batches so one oversized input cannot blow the
	// context window.
	MaxBatchChars int
}

// DigestService runs incremental knowledge distillation, listing, expiry
// archiving and curating over the workspace knowledge store. The CLI, the
// Knowledge tool and the HTTP endpoints all call this one implementation.
type DigestService struct {
	files            storage.FileStore
	provider         types.ModelProvider
	summaryModel     func() string
	systemPrompt     func() string
	systemPromptFile func() string
	root             string
	sessionsDir      string
	maxSourceChars   int
	maxBatchChars    int
	progress         *LearnProgress
	mu               sync.Mutex
	now              func() time.Time
}

// NewDigestService builds a digest service over the given file store and model
// provider. A nil SummaryModel leaves model selection to the provider.
func NewDigestService(opts DigestOptions) *DigestService {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = DigestRootDir
	}
	sessionsDir := strings.TrimSpace(opts.SessionsDir)
	if sessionsDir == "" {
		sessionsDir = DigestSessionsDir
	}
	maxSourceChars := opts.MaxSourceChars
	if maxSourceChars <= 0 {
		maxSourceChars = defaultMaxSourceChars
	}
	maxBatchChars := opts.MaxBatchChars
	if maxBatchChars <= 0 {
		maxBatchChars = defaultMaxBatchChars
	}
	return &DigestService{
		files:            opts.Files,
		provider:         opts.Provider,
		summaryModel:     opts.SummaryModel,
		systemPrompt:     opts.SystemPrompt,
		systemPromptFile: opts.SystemPromptFile,
		root:             root,
		sessionsDir:      sessionsDir,
		maxSourceChars:   maxSourceChars,
		maxBatchChars:    maxBatchChars,
		progress:         NewLearnProgress(opts.Files, root),
		now:              func() time.Time { return time.Now().UTC() },
	}
}

// LearnRequest asks for one incremental digest pass.
type LearnRequest struct {
	// SessionID restricts the pass to one session; empty learns every session
	// under the sessions directory.
	SessionID string
	// Model overrides the configured summary model for this pass.
	Model string
}

// LearnedEntry is one entry saved by a pass.
type LearnedEntry struct {
	ID    string `json:"id"`
	Kind  string `json:"kind,omitempty"`
	Topic string `json:"topic,omitempty"`
	Scope string `json:"scope"`
}

// appendLearnedEntry records one saved entry, keeping one row per id when the
// same entry is written more than once in a pass.
func appendLearnedEntry(list []LearnedEntry, item LearnedEntry) []LearnedEntry {
	for i := range list {
		if list[i].ID == item.ID {
			list[i] = item
			return list
		}
	}
	return append(list, item)
}

// LearnSessionResult is the outcome for one session.
type LearnSessionResult struct {
	SessionID string         `json:"session_id"`
	Status    string         `json:"status"`
	Batches   int            `json:"batches,omitempty"`
	Entries   []LearnedEntry `json:"entries,omitempty"`
	// Updated lists existing entry ids that a pass overwrote (either through
	// the updates field or a strict duplicate match).
	Updated  []string `json:"updated,omitempty"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error,omitempty"`
	LastSeq  int64    `json:"last_seq,omitempty"`
}

// LearnResult is the outcome of one Learn call.
type LearnResult struct {
	Sessions []LearnSessionResult `json:"sessions"`
	// Learned counts sessions that saved at least one entry.
	Learned int `json:"learned"`
}

// GCResult is the outcome of one GC call.
type GCResult struct {
	Archived []string `json:"archived"`
	Count    int      `json:"count"`
	Warnings []string `json:"warnings"`
}

// knowledgeDraft is one parsed summarizer document plus the existing entry ids
// its frontmatter says it updates.
type knowledgeDraft struct {
	Entry   types.KnowledgeEntry
	Updates []string
}

// Learn runs one incremental digest pass. Per-session failures are reported on
// the session's result; the returned error is reserved for a request that
// could not run at all (busy, invalid session id, unreadable session list).
func (s *DigestService) Learn(ctx context.Context, req LearnRequest) (LearnResult, error) {
	if s == nil || s.files == nil {
		return LearnResult{}, errors.New("knowledge digest service is not configured")
	}
	if s.provider == nil {
		return LearnResult{}, errors.New("knowledge digest requires a model provider")
	}
	if !s.mu.TryLock() {
		return LearnResult{}, ErrDigestBusy
	}
	defer s.mu.Unlock()
	release, err := s.acquireDigestLockFile()
	if err != nil {
		return LearnResult{}, err
	}
	defer release()

	result := LearnResult{Sessions: []LearnSessionResult{}}
	if sessionID := strings.TrimSpace(req.SessionID); sessionID != "" {
		if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
			return LearnResult{}, err
		}
		result.Sessions = append(result.Sessions, s.learnSession(ctx, sessionID, req.Model))
	} else {
		names, err := s.files.List(s.sessionsDir)
		if err != nil {
			return LearnResult{}, fmt.Errorf("list sessions: %w", err)
		}
		for _, name := range names {
			sessionID := strings.TrimSpace(name)
			if sessionID == "" {
				continue
			}
			if err := storage.ValidatePathSegment("session id", sessionID); err != nil {
				continue
			}
			result.Sessions = append(result.Sessions, s.learnSession(ctx, sessionID, req.Model))
		}
	}
	for _, session := range result.Sessions {
		if session.Status == LearnStatusLearned {
			result.Learned++
		}
	}
	return result, nil
}

// eventFragment pairs one rendered event with the seq the checkpoint advances
// to once its batch is processed.
type eventFragment struct {
	seq    int64
	source LayeredSource
}

// learnSession incrementally distills one session: read events beyond the
// checkpoint, split them into budgeted batches, summarize, save each document
// (updating an existing entry when it names one or matches one), advance the
// checkpoint per finished batch and rebuild the touched indexes.
func (s *DigestService) learnSession(ctx context.Context, sessionID, modelOverride string) LearnSessionResult {
	result := LearnSessionResult{SessionID: sessionID, Warnings: []string{}}
	visibleRoots := s.visibleRoots(ctx)
	rootVisible := make(map[string]bool, len(visibleRoots))
	for _, root := range visibleRoots {
		rootVisible[root] = true
	}
	_, callerScoped := types.ToolScopeFromContext(ctx)

	sessions := storage.NewJSONLSessionWriter(s.files)
	replay, err := sessions.Replay(ctx, sessionID)
	if err != nil {
		result.Status = LearnStatusFailed
		result.Error = fmt.Sprintf("replay session %q: %v", sessionID, err)
		return result
	}

	lastSeq, err := s.progress.LastSeq(sessionID)
	if err != nil {
		result.Status = LearnStatusFailed
		result.Error = err.Error()
		return result
	}
	result.LastSeq = lastSeq

	var newEvents []storage.SessionEvent
	for _, event := range replay.Events {
		if event.Seq > lastSeq {
			newEvents = append(newEvents, event)
		}
	}
	if len(newEvents) == 0 {
		result.Status = LearnStatusNoNewEvents
		return result
	}

	fragments := eventFragments(newEvents, s.maxSourceChars)
	if len(fragments) == 0 {
		// Nothing distillable, but the checkpoint still advances so these events
		// are not re-read on the next pass.
		if err := s.progress.Update(sessionID, replay.LastSeq); err != nil {
			result.Status = LearnStatusFailed
			result.Error = err.Error()
			return result
		}
		result.LastSeq = replay.LastSeq
		result.Status = LearnStatusNoDistillableEvents
		return result
	}

	model := strings.TrimSpace(modelOverride)
	if model == "" && s.summaryModel != nil {
		model = strings.TrimSpace(s.summaryModel())
	}
	systemPrompt, err := s.resolveLearnSystemPrompt()
	if err != nil {
		result.Status = LearnStatusFailed
		result.Error = err.Error()
		return result
	}
	summarizer := NewKnowledgeSummarizerWithPrompt(s.provider, model, systemPrompt)
	batches := batchFragments(fragments, s.maxBatchChars)
	touched := map[string]bool{}
	savedByPath := map[string]locatedEntry{}

	for _, batch := range batches {
		sources := make([]LayeredSource, 0, len(batch))
		for _, fragment := range batch {
			sources = append(sources, fragment.source)
		}
		owners := sourceOwners(sources)
		related := s.relatedEntries(ctx, sources, owners)
		docs, err := summarizer.SummarizeLayered(ctx, sources, related)
		if err != nil {
			result.Status = LearnStatusFailed
			result.Error = fmt.Sprintf("summarize knowledge: %v", err)
			break
		}
		for _, md := range docs {
			draft, parseErr := parseKnowledgeMarkdown(md, sessionID)
			if parseErr != nil {
				preview := truncateText(strings.Join(strings.Fields(md), " "), 160)
				result.Warnings = append(result.Warnings, fmt.Sprintf("skip unparsable knowledge (%s): %v", preview, parseErr))
				logging.Warn("knowledge learn skipped unparsable document", map[string]any{
					"session_id": sessionID,
					"preview":    preview,
					"error":      parseErr.Error(),
				})
				continue
			}
			entry := draft.Entry
			targetRoot := ""
			updatedID := ""
			for _, updateID := range draft.Updates {
				located, ok, findErr := s.findLocatedEntryInRoots(ctx, updateID, visibleRoots)
				if findErr != nil {
					result.Warnings = append(result.Warnings, fmt.Sprintf("find update target %q: %v", updateID, findErr))
					continue
				}
				if !ok {
					result.Warnings = append(result.Warnings, fmt.Sprintf("update target %q not found", updateID))
					continue
				}
				if !isLearnManagedEntry(located.entry) {
					result.Warnings = append(result.Warnings, fmt.Sprintf(
						"update target %q is not learn-managed; not overwriting it", updateID))
					continue
				}
				entry.ID = located.entry.ID
				entry.Scope = located.entry.Scope
				targetRoot = located.root
				updatedID = located.entry.ID
				break
			}
			if targetRoot == "" {
				entry = withKnowledgeOwner(entry, owners["agent"], owners["team"])
				targetRoot = s.rootForEntry(entry)
			}
			if callerScoped && !rootVisible[targetRoot] {
				result.Warnings = append(result.Warnings, fmt.Sprintf(
					"skip knowledge targeting %s: outside the caller's visible knowledge trees", targetRoot))
				continue
			}
			store := NewMarkdownStore(s.files, targetRoot)
			dup, dupErr := strictDuplicate(ctx, store, entry)
			if dupErr != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("check duplicate: %v", dupErr))
			} else if dup != nil {
				entry.ID = dup.ID
				if updatedID == "" {
					updatedID = dup.ID
				}
			}
			if existing, findErr := store.findByID(ctx, entry.ID); findErr != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("look up existing knowledge: %v", findErr))
			} else if existing != nil {
				if !isLearnManagedEntry(*existing) {
					result.Warnings = append(result.Warnings, fmt.Sprintf(
						"skip overwriting non-learn-managed entry %q", existing.ID))
					continue
				}
				// Keep the existing location, scope and topic so an update
				// overwrites the same file instead of creating a second copy.
				entry.Scope = existing.Scope
				entry.Topic = existing.Topic
				entry.Path = existing.Path
				if updatedID == "" {
					updatedID = existing.ID
				}
			}
			entry.Content = stripSelfWikiLinks(entry.Content, entry.ID, entry.Topic)
			saved, saveErr := store.UpsertActive(ctx, entry)
			if saveErr != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("save knowledge: %v", saveErr))
				continue
			}
			touched[targetRoot] = true
			savedByPath[saved.Path] = locatedEntry{root: targetRoot, entry: saved}
			if updatedID != "" {
				result.Updated = appendUnique(result.Updated, saved.ID)
			}
			result.Entries = appendLearnedEntry(result.Entries, LearnedEntry{
				ID:    saved.ID,
				Kind:  saved.Kind,
				Topic: saved.Topic,
				Scope: saved.Scope.Type,
			})
		}

		batchLastSeq := batch[len(batch)-1].seq
		if err := s.progress.Update(sessionID, batchLastSeq); err != nil {
			result.Status = LearnStatusFailed
			result.Error = err.Error()
			break
		}
		result.LastSeq = batchLastSeq
		result.Batches++
	}

	s.repairLearnedLinks(ctx, savedByPath, visibleRoots)
	result.Warnings = append(result.Warnings, s.rebuildIndexes(ctx, touched)...)
	if result.Status != LearnStatusFailed {
		if len(result.Entries) > 0 {
			result.Status = LearnStatusLearned
		} else {
			result.Status = LearnStatusNoNewKnowledge
		}
	}
	logging.Info("knowledge learned", map[string]any{
		"session_id": sessionID,
		"status":     result.Status,
		"model":      model,
		"entries":    len(result.Entries),
		"updated":    len(result.Updated),
		"warnings":   len(result.Warnings),
		"batches":    result.Batches,
		"last_seq":   result.LastSeq,
	})
	return result
}

// strictDuplicate finds an active entry of the same kind whose key set equals
// the candidate's. Different ids with the same kind and keys are treated as the
// same topic: the caller reuses the existing id and overwrites that entry
// rather than creating a second file.
func strictDuplicate(ctx context.Context, store *MarkdownStore, candidate types.KnowledgeEntry) (*types.KnowledgeEntry, error) {
	if len(normalizeKeySet(candidate.Keys)) == 0 {
		return nil, nil
	}
	entries, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	candidateKeys := normalizeKeySet(candidate.Keys)
	for i := range entries {
		entry := entries[i]
		if entry.Status != "active" || entry.Kind != candidate.Kind || !isLearnManagedEntry(entry) {
			continue
		}
		if entry.ID == candidate.ID {
			continue
		}
		if keySetsEqual(normalizeKeySet(entry.Keys), candidateKeys) {
			return &entry, nil
		}
	}
	return nil, nil
}

// resolveLearnSystemPrompt returns the configured summarizer system prompt or
// the built-in default. SystemPrompt wins over SystemPromptFile; a configured
// file that cannot be read or is empty fails the run instead of falling back
// to the default.
func (s *DigestService) resolveLearnSystemPrompt() (string, error) {
	if s.systemPrompt != nil {
		if prompt := strings.TrimSpace(s.systemPrompt()); prompt != "" {
			return prompt, nil
		}
	}
	if s.systemPromptFile != nil {
		path := strings.TrimSpace(s.systemPromptFile())
		if path != "" {
			data, err := s.files.Read(path)
			if err != nil {
				return "", fmt.Errorf("read knowledge prompt file %q: %w", path, err)
			}
			prompt := strings.TrimSpace(string(data))
			if prompt == "" {
				return "", fmt.Errorf("knowledge prompt file %q is empty", path)
			}
			return prompt, nil
		}
	}
	return layeredSummarizerSystemPrompt, nil
}

// isLearnManagedEntry reports whether an entry was written by the learn
// pipeline. Hand-written pages carry no schema_version and must never be
// replaced by a learned document.
func isLearnManagedEntry(entry types.KnowledgeEntry) bool {
	return strings.TrimSpace(entry.SchemaVersion) == KnowledgeSchemaVersion
}

// entryTitleSlug returns the normalized title part of a canonical entry id
// (kind-slug-6hex). It returns "" for ids without a hash suffix.
func entryTitleSlug(id string) string {
	trimmed := strings.TrimSpace(id)
	stem, ok := stripHashSuffix(trimmed)
	if !ok {
		return ""
	}
	for _, kind := range KnowledgeKinds {
		if strings.HasPrefix(stem, kind+"-") {
			return strings.TrimPrefix(stem, kind+"-")
		}
	}
	return ""
}

// targetTitleSlug extracts the title slug from a link target that may omit
// the hash suffix or the kind prefix.
func targetTitleSlug(target string) string {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return ""
	}
	for _, kind := range KnowledgeKinds {
		if strings.HasPrefix(trimmed, kind+"-") {
			trimmed = strings.TrimPrefix(trimmed, kind+"-")
			break
		}
	}
	stem, _ := stripHashSuffix(trimmed)
	return strings.TrimSpace(stem)
}

func stripHashSuffix(id string) (string, bool) {
	idx := strings.LastIndex(id, "-")
	if idx <= 0 || len(id)-idx-1 != 6 {
		return id, false
	}
	for _, r := range id[idx+1:] {
		isDigit := r >= '0' && r <= '9'
		isHexLetter := r >= 'a' && r <= 'f'
		if !isDigit && !isHexLetter {
			return id, false
		}
	}
	return id[:idx], true
}

// repairLearnedLinks rewrites links in entries saved by one pass when the
// model referenced an entry with a missing or guessed id suffix. A target is
// only replaced when it resolves to no active entry and its title slug matches
// exactly one id saved by this pass.
func (s *DigestService) repairLearnedLinks(ctx context.Context, savedByPath map[string]locatedEntry, visibleRoots []string) {
	if len(savedByPath) == 0 {
		return
	}
	bySlug := map[string]string{}
	duplicateSlug := map[string]bool{}
	for _, item := range savedByPath {
		slug := entryTitleSlug(item.entry.ID)
		if slug == "" {
			continue
		}
		if existing, ok := bySlug[slug]; ok && existing != item.entry.ID {
			duplicateSlug[slug] = true
			continue
		}
		bySlug[slug] = item.entry.ID
	}
	for slug := range duplicateSlug {
		delete(bySlug, slug)
	}
	if len(bySlug) == 0 {
		return
	}
	lookupSlug := func(slug string) (string, bool) {
		if id, ok := bySlug[slug]; ok {
			return id, true
		}
		if len([]rune(slug)) < 4 {
			return "", false
		}
		match := ""
		for savedSlug, id := range bySlug {
			if !strings.HasSuffix(savedSlug, "-"+slug) {
				continue
			}
			if match != "" && match != id {
				return "", false
			}
			match = id
		}
		if match == "" {
			return "", false
		}
		return match, true
	}
	activeIDs := map[string]bool{}
	for _, root := range visibleRoots {
		entries, err := NewMarkdownStore(s.files, root).Load(ctx)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			activeIDs[entry.ID] = true
		}
	}
	for _, item := range savedByPath {
		activeIDs[item.entry.ID] = true
	}
	for path, item := range savedByPath {
		rewritten := rewriteWikiLinkTargets(item.entry.Content, func(target string) (string, bool) {
			candidate := target
			prefix := ""
			if idx := strings.Index(candidate, "/"); idx >= 0 {
				prefix = candidate[:idx+1]
				candidate = candidate[idx+1:]
			}
			if activeIDs[candidate] || activeIDs[target] {
				return "", false
			}
			slug := targetTitleSlug(candidate)
			if slug == "" {
				return "", false
			}
			replacement, ok := lookupSlug(slug)
			if !ok || replacement == candidate {
				return "", false
			}
			return prefix + replacement, true
		})
		if rewritten == item.entry.Content {
			continue
		}
		item.entry.Content = rewritten
		if updated, err := NewMarkdownStore(s.files, item.root).UpsertActive(ctx, item.entry); err == nil {
			savedByPath[path] = locatedEntry{root: item.root, entry: updated}
		}
	}
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

// relatedEntries selects active entries sharing keywords or title tokens with
// the batch, so the summarizer can decide between a new entry, an update or a
// conflict instead of being asked to mark conflicts it cannot see.
func (s *DigestService) relatedEntries(ctx context.Context, sources []LayeredSource, owners map[string]string) []ActiveEntry {
	var parts []string
	for _, src := range sources {
		if trimmed := strings.TrimSpace(src.Text); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	query := strings.ToLower(strings.Join(parts, "\n"))
	if strings.TrimSpace(query) == "" {
		return nil
	}
	roots := []string{s.root}
	if team := strings.TrimSpace(owners["team"]); team != "" {
		root := s.teamKnowledgeRoot(team)
		if s.files.Exists(root) {
			roots = append(roots, root)
		}
	}
	type scored struct {
		entry     ActiveEntry
		score     int
		updatedAt string
	}
	var candidates []scored
	for _, root := range roots {
		entries, err := NewMarkdownStore(s.files, root).Load(ctx)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.Status != "active" || entry.ID == "" {
				continue
			}
			score := 0
			for _, key := range entry.Keys {
				normalized := strings.ToLower(strings.TrimSpace(key))
				if len([]rune(normalized)) >= 2 && strings.Contains(query, normalized) {
					score++
				}
			}
			for _, token := range titleTokens(entry.Title) {
				if strings.Contains(query, token) {
					score++
				}
			}
			updatedAt := entry.UpdatedAt
			if updatedAt == "" {
				updatedAt = entry.CreatedAt
			}
			candidates = append(candidates, scored{
				entry:     ActiveEntry{ID: entry.ID, Kind: entry.Kind, Topic: entry.Topic, Tags: entry.Tags, Scope: entry.Scope.Type, Title: entry.Title, Summary: entry.Summary},
				score:     score,
				updatedAt: updatedAt,
			})
		}
	}
	// Overlapping entries come first; the remaining slots go to the most
	// recently updated entries so a small knowledge base is always visible to
	// the summarizer and updates are not missed just because the event wording
	// differs from the stored keywords.
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].updatedAt != candidates[j].updatedAt {
			return candidates[i].updatedAt > candidates[j].updatedAt
		}
		return candidates[i].entry.ID < candidates[j].entry.ID
	})
	if len(candidates) > maxRelatedEntries {
		candidates = candidates[:maxRelatedEntries]
	}
	hints := make([]ActiveEntry, len(candidates))
	for i, candidate := range candidates {
		hints[i] = candidate.entry
	}
	return hints
}

// eventFragments renders the new events into budgeted source fragments.
func eventFragments(events []storage.SessionEvent, maxSourceChars int) []eventFragment {
	var fragments []eventFragment
	for _, event := range events {
		layer := eventLayer(event.Type)
		text := eventSourceText(event)
		if text == "" {
			continue
		}
		text = truncateText(text, maxSourceChars)
		fragments = append(fragments, eventFragment{
			seq:    event.Seq,
			source: LayeredSource{Layer: layer, Text: text, Owner: eventOwner(event, layer)},
		})
	}
	return fragments
}

// batchFragments groups fragments so one request stays under maxBatchChars.
func batchFragments(fragments []eventFragment, maxBatchChars int) [][]eventFragment {
	if maxBatchChars <= 0 {
		maxBatchChars = defaultMaxBatchChars
	}
	var batches [][]eventFragment
	var current []eventFragment
	size := 0
	for _, fragment := range fragments {
		length := len(fragment.source.Text)
		if len(current) > 0 && size+length > maxBatchChars {
			batches = append(batches, current)
			current = nil
			size = 0
		}
		current = append(current, fragment)
		size += length
	}
	if len(current) > 0 {
		batches = append(batches, current)
	}
	return batches
}

// GC archives active entries whose expires_at has passed across every
// knowledge tree visible to the caller. Archiving keeps the file: only the
// entry's status changes, and a parser error in expires_at is treated as "no
// expiry" rather than as an immediate one.
func (s *DigestService) GC(ctx context.Context) (GCResult, error) {
	if s == nil || s.files == nil {
		return GCResult{}, errors.New("knowledge digest service is not configured")
	}
	if !s.mu.TryLock() {
		return GCResult{}, ErrDigestBusy
	}
	defer s.mu.Unlock()
	release, err := s.acquireDigestLockFile()
	if err != nil {
		return GCResult{}, err
	}
	defer release()

	result := GCResult{Archived: []string{}, Warnings: []string{}}
	touched := map[string]bool{}
	now := s.now()
	for _, root := range s.visibleRoots(ctx) {
		store := NewMarkdownStore(s.files, root)
		entries, err := store.LoadAll(ctx)
		if err != nil {
			// One broken tree must not stop expiry collection in the others.
			result.Warnings = append(result.Warnings, fmt.Sprintf("skip knowledge root %s: %v", root, err))
			continue
		}
		for _, entry := range entries {
			if entry.Status != "active" || !shouldArchive(entry, now) {
				continue
			}
			if err := store.Archive(ctx, entry.ID); err != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("archive %s in %s: %v", entry.ID, root, err))
				continue
			}
			result.Archived = append(result.Archived, entry.ID)
			touched[root] = true
		}
	}
	result.Warnings = append(result.Warnings, s.rebuildIndexes(ctx, touched)...)
	result.Count = len(result.Archived)
	logging.Info("knowledge gc", map[string]any{"archived": result.Count, "warnings": len(result.Warnings)})
	return result, nil
}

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

type locatedEntry struct {
	root  string
	entry types.KnowledgeEntry
}

func (s *DigestService) findLocatedEntryInRoots(ctx context.Context, id string, roots []string) (locatedEntry, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return locatedEntry{}, false, nil
	}
	for _, root := range roots {
		entries, err := NewMarkdownStore(s.files, root).LoadAll(ctx)
		if err != nil {
			return locatedEntry{}, false, err
		}
		for _, entry := range entries {
			if entry.ID == id {
				return locatedEntry{root: root, entry: entry}, true, nil
			}
		}
	}
	return locatedEntry{}, false, nil
}

func (s *DigestService) rebuildIndexes(ctx context.Context, roots map[string]bool) []string {
	var warnings []string
	for root := range roots {
		if err := NewMarkdownStore(s.files, root).RebuildIndex(ctx); err != nil {
			warnings = append(warnings, fmt.Sprintf("rebuild index %s: %v", root, err))
		}
	}
	return warnings
}

// eventLayer names the execution layer an event belongs to, which is what the
// layered summarizer reports on. The mapping is explicit rather than
// prefix-based: every event type lives in the `session.` namespace, so a prefix
// no longer says which layer produced it.
func eventLayer(eventType string) string {
	switch eventType {
	case types.EventFlowSessionCreated, types.EventFlowSessionUpdated,
		types.EventFlowTurnStarted, types.EventFlowTurnEnded,
		types.EventSharedRecordPublished, types.EventSharedRecordConsumed, types.EventSharedRecordDelivered,
		types.EventRecoveryRequested, types.EventRecoveryCompleted,
		types.EventMailboxMessageEnqueued, types.EventMailboxMessageClaimed,
		types.EventMailboxMessageDelivered, types.EventMailboxMessageDead,
		types.EventMailboxBatchDispatched,
		types.EventWakeupCreated, types.EventWakeupFired, types.EventWakeupSkipped,
		types.EventWakeupCancelled, types.EventWakeupExpired:
		return "flow"
	case types.EventTeamSessionCreated, types.EventTeamSessionUpdated,
		types.EventTeamTurnStarted, types.EventTeamTurnEnded,
		types.EventApprovalRequested, types.EventApprovalResolved,
		types.EventCommandTurnStarted, types.EventCommandTurnCompleted,
		types.EventWebhookTurnStarted, types.EventWebhookTurnCompleted:
		return "team"
	case types.EventAgentSessionCreated, types.EventAgentSessionUpdated,
		types.EventAgentTurnStarted, types.EventAgentTurnCompleted,
		types.EventAgentTurnWaitingInput, types.EventAgentTurnWaitingTool,
		types.EventAgentTurnWaitingApproval,
		types.EventAgentModelResponse, types.EventAgentFeedback,
		types.EventToolCallStarted, types.EventToolCallCompleted,
		types.EventToolCallFailed, types.EventContextCompacted:
		return "agent"
	default:
		return "team"
	}
}

// eventsToLayeredSources converts session events into layer-tagged text
// fragments for the layered summarizer.
func eventsToLayeredSources(events []storage.SessionEvent) []LayeredSource {
	fragments := eventFragments(events, 0)
	sources := make([]LayeredSource, 0, len(fragments))
	for _, fragment := range fragments {
		sources = append(sources, fragment.source)
	}
	return sources
}

// eventOwner extracts the owner name a layer's private entries should carry.
// Only the team id is available on the event header; an agent-layer source
// yields no owner and its entry falls back to flow rather than being
// attributed to a guessed agent.
func eventOwner(event storage.SessionEvent, layer string) string {
	if layer != "team" {
		return ""
	}
	return strings.TrimSpace(event.TeamID)
}

// eventSourceText renders one session event as a text fragment suitable for
// distillation.
func eventSourceText(event storage.SessionEvent) string {
	if event.Type == types.EventSharedRecordPublished {
		raw, ok := event.Payload["record"]
		if !ok {
			return ""
		}
		data, err := json.Marshal(raw)
		if err != nil {
			return ""
		}
		var record types.SharedRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return ""
		}
		name := strings.TrimSpace(record.Name)
		summary := strings.TrimSpace(record.Summary)
		switch {
		case name == "" && summary == "":
			return ""
		case name == "":
			return summary
		case summary == "":
			return name
		default:
			return fmt.Sprintf("[%s] %s", name, summary)
		}
	}

	if len(event.Payload) == 0 {
		return event.Type
	}
	data, err := json.Marshal(event.Payload)
	if err != nil {
		return event.Type
	}
	return fmt.Sprintf("%s %s", event.Type, string(data))
}

// parseKnowledgeMarkdown converts one summarizer document into a KnowledgeEntry
// draft. The model supplies the content fields; the id, status, source, basis
// and timestamps are assigned here so two passes over the same topic land on
// the same entry.
func parseKnowledgeMarkdown(md, sessionID string) (knowledgeDraft, error) {
	md = normalizeModelFrontmatter(stripCodeFence(md))
	var meta struct {
		SchemaVersion string      `yaml:"schema_version"`
		Kind          string      `yaml:"kind"`
		Topic         string      `yaml:"topic"`
		Title         string      `yaml:"title"`
		Summary       string      `yaml:"summary"`
		Scope         interface{} `yaml:"scope"`
		Confidence    string      `yaml:"confidence"`
		Keys          []string    `yaml:"keys"`
		Tags          []string    `yaml:"tags"`
		Keywords      []string    `yaml:"keywords"`
		ExpiresAt     string      `yaml:"expires_at"`
		Updates       []string    `yaml:"updates"`
	}
	body, err := frontmatter.Parse(strings.NewReader(md), &meta)
	if err != nil {
		return knowledgeDraft{}, fmt.Errorf("parse knowledge markdown: %w", err)
	}
	content := strings.TrimSpace(string(body))
	if content == "" {
		return knowledgeDraft{}, fmt.Errorf("knowledge summarizer returned empty body")
	}

	kind := strings.ToLower(strings.TrimSpace(meta.Kind))
	if !ValidKnowledgeKind(kind) {
		return knowledgeDraft{}, fmt.Errorf("invalid or missing kind %q; want one of %s", meta.Kind, strings.Join(KnowledgeKinds, ", "))
	}
	confidence := strings.ToLower(strings.TrimSpace(meta.Confidence))
	if !ValidKnowledgeConfidence(confidence) {
		return knowledgeDraft{}, fmt.Errorf("invalid or missing confidence %q; want high, medium or low", meta.Confidence)
	}
	if strings.ContainsAny(meta.Topic, ":\n\r\t") {
		return knowledgeDraft{}, fmt.Errorf("invalid topic %q; provide a lowercase topic slug", meta.Topic)
	}
	topic := normalizeTopic(meta.Topic)
	if topic == "" {
		return knowledgeDraft{}, fmt.Errorf("missing or invalid topic %q; provide a lowercase topic slug", meta.Topic)
	}
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = firstLineOf(content)
		if strings.HasPrefix(title, "#") {
			title = strings.TrimSpace(strings.TrimLeft(title, "#"))
		}
	}
	if title == "" {
		return knowledgeDraft{}, fmt.Errorf("knowledge summarizer returned an entry without a title")
	}

	summary := strings.TrimSpace(meta.Summary)
	if summary == "" {
		summary = deriveSummaryFromBody(content)
	}

	keys := nonEmptyStrings(meta.Keys)
	if len(keys) == 0 {
		keys = nonEmptyStrings(meta.Keywords)
	}

	expiresAt := strings.TrimSpace(meta.ExpiresAt)
	if expiresAt != "" {
		// An unparsable timestamp is treated as "no expiry": conservative, an
		// entry kept too long is safer than one collected by a typo.
		if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
			expiresAt = ""
		}
	}

	now := time.Now().UTC().Format(time.RFC3339)
	entry := types.KnowledgeEntry{
		ID:            canonicalEntryID(kind, title),
		SchemaVersion: KnowledgeSchemaVersion,
		Kind:          kind,
		Topic:         topic,
		Title:         title,
		Summary:       summary,
		Content:       content,
		Keys:          keys,
		Tags:          normalizeTags(meta.Tags),
		Scope:         types.Scope{Type: normalizeScope(parseScopeValue(meta.Scope).Type)},
		Status:        "active",
		Confidence:    confidence,
		Source:        sessionID,
		Basis:         []types.BasisRef{{Kind: "session", Path: sessionID}},
		CreatedAt:     now,
		UpdatedAt:     now,
		ExpiresAt:     expiresAt,
	}
	var updates []string
	for _, update := range meta.Updates {
		if trimmed := strings.TrimSpace(update); trimmed != "" {
			updates = append(updates, trimmed)
		}
	}
	return knowledgeDraft{Entry: entry, Updates: updates}, nil
}

// normalizeScope maps a scope string onto the canonical flow|team|agent set.
func normalizeScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "team", "agent":
		return strings.ToLower(strings.TrimSpace(scope))
	case "all":
		return "flow"
	case "agents":
		return "agent"
	default:
		return "flow"
	}
}

// withKnowledgeOwner fills in the owner a private scope requires, or
// downgrades the scope to flow when no owner is known. An entry that claims
// privacy without naming an owner is rejected at load, so downgrading keeps
// the distilled text usable instead of turning it into a startup failure.
func withKnowledgeOwner(entry types.KnowledgeEntry, agentID, teamID string) types.KnowledgeEntry {
	switch entry.Scope.Type {
	case "agent":
		entry.Scope.Agents = nonEmptyStrings(append(entry.Scope.Agents, agentID))
		if len(entry.Scope.Agents) == 0 {
			entry.Scope = types.Scope{Type: "flow"}
		}
	case "team":
		entry.Scope.Teams = nonEmptyStrings(append(entry.Scope.Teams, teamID))
		if len(entry.Scope.Teams) == 0 {
			entry.Scope = types.Scope{Type: "flow"}
		}
	}
	return entry
}

func nonEmptyStrings(values []string) []string {
	var result []string
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// sourceOwners collects the first owner named per layer, which is the value a
// distilled entry of that layer should be attributed to.
func sourceOwners(sources []LayeredSource) map[string]string {
	owners := make(map[string]string)
	for _, src := range sources {
		layer := strings.TrimSpace(src.Layer)
		owner := strings.TrimSpace(src.Owner)
		if layer == "" || owner == "" {
			continue
		}
		if _, seen := owners[layer]; !seen {
			owners[layer] = owner
		}
	}
	return owners
}

// shouldArchive decides whether an active entry should be archived during GC.
// Only an explicit ExpiresAt is consulted: age alone archives nothing, and an
// unparsable timestamp is treated as no expiry.
func shouldArchive(entry types.KnowledgeEntry, now time.Time) bool {
	if entry.ExpiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, entry.ExpiresAt)
	if err != nil {
		return false
	}
	return now.After(t)
}

func firstLineOf(content string) string {
	if index := strings.IndexByte(content, '\n'); index >= 0 {
		return strings.TrimSpace(content[:index])
	}
	return strings.TrimSpace(content)
}
