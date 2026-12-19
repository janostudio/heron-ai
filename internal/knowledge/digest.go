package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/adrg/frontmatter"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

const (
	// DigestRootDir is where distilled entries and the learn checkpoint live.
	DigestRootDir = ".agents/knowledge"
	// DigestSessionsDir is the directory each session's event streams live in.
	DigestSessionsDir = ".agents/data/sessions"
)

// ErrDigestBusy is returned when another digest run is in flight in this
// process. Runs serialize on the checkpoint file: two overlapping runs would
// both read the same last_seq and pay the summary call twice.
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
	// Root is the knowledge directory (default DigestRootDir).
	Root string
	// SessionsDir is the session directory (default DigestSessionsDir).
	SessionsDir string
}

// DigestService runs incremental knowledge distillation and expiry archiving
// over the workspace knowledge store. The CLI, the Knowledge tool and the
// HTTP endpoints all call this one implementation.
type DigestService struct {
	files        storage.FileStore
	provider     types.ModelProvider
	summaryModel func() string
	root         string
	sessionsDir  string
	progress     *LearnProgress
	mu           sync.Mutex
	now          func() time.Time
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
	return &DigestService{
		files:        opts.Files,
		provider:     opts.Provider,
		summaryModel: opts.SummaryModel,
		root:         root,
		sessionsDir:  sessionsDir,
		progress:     NewLearnProgress(opts.Files, root),
		now:          func() time.Time { return time.Now().UTC() },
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
	ID      string `json:"id"`
	Scope   string `json:"scope"`
	Version int    `json:"version"`
}

// LearnSessionResult is the outcome for one session.
type LearnSessionResult struct {
	SessionID  string         `json:"session_id"`
	Status     string         `json:"status"`
	Entries    []LearnedEntry `json:"entries,omitempty"`
	Duplicates []string       `json:"duplicates,omitempty"`
	Warnings   []string       `json:"warnings,omitempty"`
	Error      string         `json:"error,omitempty"`
	LastSeq    int64          `json:"last_seq,omitempty"`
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

// learnSession incrementally distills one session: read events beyond the
// checkpoint, tag them by layer, summarize, deduplicate against active entries,
// save and advance the checkpoint.
func (s *DigestService) learnSession(ctx context.Context, sessionID, modelOverride string) LearnSessionResult {
	result := LearnSessionResult{SessionID: sessionID}

	sessions := storage.NewJSONLSessionWriter(s.files)
	replay, err := sessions.Replay(ctx, sessionID)
	if err != nil {
		result.Status = LearnStatusFailed
		result.Error = fmt.Sprintf("replay session %q: %v", sessionID, err)
		return result
	}
	result.LastSeq = replay.LastSeq

	lastSeq, err := s.progress.LastSeq(sessionID)
	if err != nil {
		result.Status = LearnStatusFailed
		result.Error = err.Error()
		return result
	}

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

	sources := eventsToLayeredSources(newEvents)
	if len(sources) == 0 {
		// Nothing distillable, but the checkpoint still advances so these events
		// are not re-read on the next pass.
		if err := s.progress.Update(sessionID, replay.LastSeq); err != nil {
			result.Status = LearnStatusFailed
			result.Error = err.Error()
			return result
		}
		result.Status = LearnStatusNoDistillableEvents
		return result
	}

	model := strings.TrimSpace(modelOverride)
	if model == "" && s.summaryModel != nil {
		model = strings.TrimSpace(s.summaryModel())
	}
	summarizer := NewKnowledgeSummarizer(s.provider, model)
	docs, err := summarizer.SummarizeLayered(ctx, sources)
	if err != nil {
		result.Status = LearnStatusFailed
		result.Error = fmt.Sprintf("summarize knowledge: %v", err)
		return result
	}

	store := NewMarkdownStore(s.files, s.root)
	owners := sourceOwners(sources)
	for _, md := range docs {
		entry, parseErr := parseKnowledgeMarkdown(md, sessionID)
		if parseErr != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("skip unparsable knowledge: %v", parseErr))
			continue
		}
		entry = withKnowledgeOwner(entry, owners["agent"], owners["team"])
		if dup, dupErr := store.FindDuplicate(ctx, entry); dupErr == nil && dup != nil {
			result.Duplicates = append(result.Duplicates, dup.ID)
			continue
		}
		saved, saveErr := store.UpsertActive(ctx, entry)
		if saveErr != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("save knowledge: %v", saveErr))
			continue
		}
		result.Entries = append(result.Entries, LearnedEntry{
			ID:      saved.ID,
			Scope:   saved.Scope.Type,
			Version: saved.Version,
		})
	}

	if err := s.progress.Update(sessionID, replay.LastSeq); err != nil {
		result.Status = LearnStatusFailed
		result.Error = err.Error()
		return result
	}
	result.LastSeq = replay.LastSeq
	if len(result.Entries) > 0 {
		result.Status = LearnStatusLearned
	} else {
		result.Status = LearnStatusNoNewKnowledge
	}
	return result
}

// GC archives active entries whose expires_at has passed. Archiving keeps the
// file: only the entry's status changes, and a parser error in expires_at is
// treated as "no expiry" rather than as an immediate one.
func (s *DigestService) GC(ctx context.Context) (GCResult, error) {
	if s == nil || s.files == nil {
		return GCResult{}, errors.New("knowledge digest service is not configured")
	}
	if !s.mu.TryLock() {
		return GCResult{}, ErrDigestBusy
	}
	defer s.mu.Unlock()

	store := NewMarkdownStore(s.files, s.root)
	entries, err := store.LoadAll(ctx)
	if err != nil {
		return GCResult{}, err
	}
	now := s.now()
	result := GCResult{Archived: []string{}}
	for _, entry := range entries {
		if entry.Status != "active" {
			continue
		}
		if !shouldArchive(entry, now) {
			continue
		}
		if err := store.Archive(ctx, entry.ID); err != nil {
			return result, err
		}
		result.Archived = append(result.Archived, entry.ID)
	}
	result.Count = len(result.Archived)
	return result, nil
}

// eventLayer names the execution layer an event belongs to, which is what the
// layered summarizer reports on. The mapping is explicit rather than
// prefix-based: every event type lives in the `session.` namespace, so a prefix
// no longer says which layer produced it.
func eventLayer(eventType string) string {
	switch eventType {
	case types.EventFlowSessionCreated, types.EventFlowSessionUpdated,
		types.EventFlowTurnStarted, types.EventFlowTurnEnded,
		types.EventSharedRecordPublished, types.EventSharedRecordConsumed,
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
// fragments for the layered summarizer. SharedRecord payloads are rendered as
// "[name] summary"; other events contribute their type plus a compact JSON
// payload. The owner is read from the event header because the path that will
// hold a private entry needs the owner's name, not just the scope word.
func eventsToLayeredSources(events []storage.SessionEvent) []LayeredSource {
	var sources []LayeredSource
	for _, event := range events {
		layer := eventLayer(event.Type)
		text := eventSourceText(event)
		if text == "" {
			continue
		}
		sources = append(sources, LayeredSource{
			Layer: layer,
			Text:  text,
			Owner: eventOwner(event, layer),
		})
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

// parseKnowledgeMarkdown converts the summarizer's markdown output into a
// KnowledgeEntry, extracting the stable id/scope/confidence/keywords from the
// frontmatter and the title/body from the document.
func parseKnowledgeMarkdown(md, sessionID string) (types.KnowledgeEntry, error) {
	var meta struct {
		ID         string   `yaml:"id"`
		Scope      string   `yaml:"scope"`
		Confidence string   `yaml:"confidence"`
		Keywords   []string `yaml:"keywords"`
		Status     string   `yaml:"status"`
	}
	body, err := frontmatter.Parse(strings.NewReader(md), &meta)
	if err != nil {
		return types.KnowledgeEntry{}, fmt.Errorf("parse knowledge markdown: %w", err)
	}
	content := strings.TrimSpace(string(body))
	if content == "" {
		return types.KnowledgeEntry{}, fmt.Errorf("knowledge summarizer returned empty body")
	}

	id := strings.TrimSpace(meta.ID)
	if id == "" {
		id = sessionID
	}

	title := firstLineOf(content)
	if strings.HasPrefix(title, "#") {
		title = strings.TrimSpace(strings.TrimLeft(title, "#"))
	}

	entry := types.KnowledgeEntry{
		ID:         id,
		Title:      title,
		Content:    content,
		Keys:       meta.Keywords,
		Scope:      types.Scope{Type: normalizeScope(meta.Scope)},
		Status:     "active",
		Confidence: meta.Confidence,
		Source:     sessionID,
		Basis:      []types.BasisRef{{Kind: "session", Path: sessionID}},
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	return entry, nil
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
