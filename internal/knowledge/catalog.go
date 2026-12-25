package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// ListRequest filters the knowledge index metadata.
type ListRequest struct {
	// Scope is flow | team | agent; empty lists every visible scope.
	Scope string `json:"scope,omitempty"`
	// Kind is one of KnowledgeKinds; empty lists every kind.
	Kind string `json:"kind,omitempty"`
	// Topic matches the entry's topic directory; empty lists every topic.
	Topic string `json:"topic,omitempty"`
	// Tag restricts results to entries carrying the tag.
	Tag string `json:"tag,omitempty"`
	// Query matches tokens against metadata and body text.
	Query string `json:"query,omitempty"`
	// Status is active (default), archived or all.
	Status string `json:"status,omitempty"`
	// Limit bounds the returned entries (default 50, max 200).
	Limit int `json:"limit,omitempty"`
}

// EntrySummary is the metadata a list or find call returns; bodies are read
// separately with Read.
type EntrySummary struct {
	ID         string   `json:"id"`
	Title      string   `json:"title,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Topic      string   `json:"topic,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Scope      string   `json:"scope"`
	Owner      string   `json:"owner,omitempty"`
	Confidence string   `json:"confidence,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	Status     string   `json:"status"`
	Path       string   `json:"path"`
	CreatedAt  string   `json:"created_at,omitempty"`
	UpdatedAt  string   `json:"updated_at,omitempty"`
	ExpiresAt  string   `json:"expires_at,omitempty"`
}

// ListResult is the answer of one List call.
type ListResult struct {
	Entries   []EntrySummary `json:"entries"`
	Total     int            `json:"total"`
	Truncated bool           `json:"truncated,omitempty"`
}

func summaryFor(entry types.KnowledgeEntry) EntrySummary {
	owner := ""
	switch entry.Scope.Type {
	case "team":
		if len(entry.Scope.Teams) > 0 {
			owner = entry.Scope.Teams[0]
		}
	case "agent":
		if len(entry.Scope.Agents) > 0 {
			owner = entry.Scope.Agents[0]
		}
	}
	return EntrySummary{
		ID:         entry.ID,
		Title:      entry.Title,
		Summary:    entry.Summary,
		Kind:       entry.Kind,
		Topic:      entry.Topic,
		Tags:       entry.Tags,
		Scope:      entry.Scope.Type,
		Owner:      owner,
		Confidence: entry.Confidence,
		Keys:       entry.Keys,
		Status:     entry.Status,
		Path:       entry.Path,
		CreatedAt:  entry.CreatedAt,
		UpdatedAt:  entry.UpdatedAt,
		ExpiresAt:  entry.ExpiresAt,
	}
}

// List returns entry metadata from the derived index, restricted to the
// knowledge trees the caller may read and filtered by scope/kind/topic/tag/
// status/query. Body text is indexed for search but never returned here.
func (s *DigestService) List(ctx context.Context, req ListRequest) (ListResult, error) {
	if s == nil || s.files == nil {
		return ListResult{}, errors.New("knowledge digest service is not configured")
	}
	statusFilter := strings.ToLower(strings.TrimSpace(req.Status))
	switch statusFilter {
	case "", "active", "archived", "all":
	default:
		return ListResult{}, fmt.Errorf("unknown status %q; use active, archived or all", req.Status)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var result ListResult
	err := s.withIndex(ctx, func(idx *knowledgeIndex) error {
		pages, total, err := idx.queryPages(ctx, pageQuery{
			Roots: s.visibleRoots(ctx), Status: statusFilter, Scope: req.Scope,
			Kind: req.Kind, Topic: req.Topic, Tag: req.Tag, Query: req.Query, Limit: limit,
		})
		if err != nil {
			return err
		}
		result.Total = total
		result.Truncated = total > len(pages)
		result.Entries = make([]EntrySummary, 0, len(pages))
		for _, page := range pages {
			result.Entries = append(result.Entries, summaryFor(page.Entry))
		}
		return nil
	})
	if err != nil {
		return ListResult{}, err
	}
	return result, nil
}

// CurateRequest asks for a knowledge-base cleanup plan.
type CurateRequest struct {
	Scope string `json:"scope,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Topic string `json:"topic,omitempty"`
	Tag   string `json:"tag,omitempty"`
	Model string `json:"model,omitempty"`
	// Apply writes the validated operations. Without it curate only plans.
	Apply bool `json:"apply,omitempty"`
}

// CurateOperation is one validated cleanup action: archive a single entry, or
// keep one entry and archive its duplicates.
type CurateOperation struct {
	Op      string   `json:"op"`
	ID      string   `json:"id,omitempty"`
	KeepID  string   `json:"keep_id,omitempty"`
	DropIDs []string `json:"drop_ids,omitempty"`
	Reason  string   `json:"reason,omitempty"`
}

// CurateResult is the answer of one Curate call.
type CurateResult struct {
	DryRun     bool              `json:"dry_run"`
	Considered int               `json:"considered"`
	Omitted    int               `json:"omitted"`
	Operations []CurateOperation `json:"operations"`
	Applied    []string          `json:"applied"`
	Errors     []string          `json:"errors"`
}

const curateSystemPrompt = `You review the metadata index of a workspace knowledge base and propose cleanup operations. You only see metadata, never entry bodies.

Return ONLY one JSON object:
{"operations":[{"op":"archive","id":"<id>","reason":"..."},{"op":"merge","keep_id":"<id>","drop_ids":["<id>"],"reason":"..."}]}

Rules:
- Use only ids present in the input; never invent ids.
- archive an entry only when its metadata clearly shows it is obsolete or wrong, or when it is expired, long unupdated (an old updated_at), confidence=low, overlaps another entry of the same topic, or contains secrets or personal data.
- merge entries only when they are clearly duplicates of one topic; keep_id is the entry to keep, drop_ids are archived.
- Propose at most 20 operations.
- Return {"operations":[]} when nothing should change.`

const curateEntryLimit = 200

// Curate asks the summary model to review active entry metadata and propose
// archive/merge operations. With Apply false (the default) it returns the plan
// without writing anything; with Apply true it archives the named entries and
// rebuilds the affected indexes. Bodies are never read or rewritten.
func (s *DigestService) Curate(ctx context.Context, req CurateRequest) (CurateResult, error) {
	if s == nil || s.files == nil {
		return CurateResult{}, errors.New("knowledge digest service is not configured")
	}
	if s.provider == nil {
		return CurateResult{}, errors.New("knowledge curate requires a model provider")
	}
	if !s.mu.TryLock() {
		return CurateResult{}, ErrDigestBusy
	}
	defer s.mu.Unlock()
	release, err := s.acquireDigestLockFile()
	if err != nil {
		return CurateResult{}, err
	}
	defer release()

	byID := map[string]locatedEntry{}
	var ambiguousIDs []string
	considered := 0
	err = s.withIndex(ctx, func(idx *knowledgeIndex) error {
		pages, total, queryErr := idx.queryPages(ctx, pageQuery{
			Roots: s.visibleRoots(ctx), Status: "active", Scope: req.Scope,
			Kind: req.Kind, Topic: req.Topic, Tag: req.Tag, Limit: curateEntryLimit,
		})
		if queryErr != nil {
			return queryErr
		}
		considered = total
		ambiguous := map[string]bool{}
		for _, page := range pages {
			located := locatedEntry{root: page.Root, entry: page.Entry}
			if _, exists := byID[located.entry.ID]; exists {
				ambiguous[located.entry.ID] = true
				continue
			}
			byID[located.entry.ID] = located
		}
		for id := range ambiguous {
			ambiguousIDs = append(ambiguousIDs, id)
		}
		sort.Strings(ambiguousIDs)
		for _, id := range ambiguousIDs {
			delete(byID, id)
		}
		return nil
	})
	if err != nil {
		return CurateResult{}, err
	}
	promptEntries := make([]locatedEntry, 0, len(byID))
	for _, located := range byID {
		promptEntries = append(promptEntries, located)
	}
	sort.SliceStable(promptEntries, func(i, j int) bool { return promptEntries[i].entry.ID < promptEntries[j].entry.ID })
	omitted := considered - len(promptEntries)
	if omitted < 0 {
		omitted = 0
	}
	if len(promptEntries) > curateEntryLimit {
		promptEntries = promptEntries[:curateEntryLimit]
	}

	result := CurateResult{
		DryRun:     !req.Apply,
		Considered: considered,
		Omitted:    omitted,
		Operations: []CurateOperation{},
		Applied:    []string{},
		Errors:     []string{},
	}
	for _, id := range ambiguousIDs {
		result.Errors = append(result.Errors, fmt.Sprintf("entry id %q exists in multiple knowledge trees; skipped as ambiguous", id))
	}
	if len(promptEntries) < 2 {
		return result, nil
	}

	var lines []string
	for _, located := range promptEntries {
		entry := located.entry
		lines = append(lines, fmt.Sprintf("- id=%s | kind=%s | topic=%s | tags=%v | scope=%s | confidence=%s | title=%q | summary=%q | keys=%v | expires_at=%s",
			entry.ID, entry.Kind, entry.Topic, entry.Tags, entry.Scope.Type, entry.Confidence, entry.Title, entry.Summary, entry.Keys, entry.ExpiresAt))
	}
	messages := []types.Message{
		{Role: "system", Content: curateSystemPrompt},
		{Role: "user", Content: "Entries (id | kind | topic | tags | scope | confidence | title | summary | keys | expires_at):\n" + strings.Join(lines, "\n")},
	}
	model := strings.TrimSpace(req.Model)
	if model == "" && s.summaryModel != nil {
		model = strings.TrimSpace(s.summaryModel())
	}
	maxOutputTokens := 2048
	temperature := 0.0
	config := types.ModelConfig{Model: model, MaxOutputTokens: &maxOutputTokens, Temperature: &temperature}
	resp, err := s.provider.Chat(ctx, messages, nil, config)
	if err != nil {
		return CurateResult{}, fmt.Errorf("curate knowledge: %w", err)
	}
	if resp == nil {
		return CurateResult{}, errors.New("curate knowledge: nil response")
	}
	proposed, err := parseCurateResponse(resp.Text)
	if err != nil {
		return CurateResult{}, err
	}

	operations := []CurateOperation{}
	for _, op := range proposed {
		kind := strings.ToLower(strings.TrimSpace(op.Op))
		switch kind {
		case "archive":
			id := strings.TrimSpace(op.ID)
			if id == "" {
				result.Errors = append(result.Errors, "archive operation without id skipped")
				continue
			}
			if _, ok := byID[id]; !ok {
				result.Errors = append(result.Errors, fmt.Sprintf("archive target %q is not an active entry in this scope", id))
				continue
			}
			operations = append(operations, CurateOperation{Op: "archive", ID: id, Reason: strings.TrimSpace(op.Reason)})
		case "merge":
			keepID := strings.TrimSpace(op.KeepID)
			if _, ok := byID[keepID]; !ok {
				result.Errors = append(result.Errors, fmt.Sprintf("merge keep_id %q is not an active entry in this scope", op.KeepID))
				continue
			}
			var drops []string
			for _, raw := range op.DropIDs {
				dropID := strings.TrimSpace(raw)
				if dropID == "" || dropID == keepID {
					continue
				}
				if _, ok := byID[dropID]; !ok {
					result.Errors = append(result.Errors, fmt.Sprintf("merge drop id %q is not an active entry in this scope", raw))
					continue
				}
				drops = appendUnique(drops, dropID)
			}
			if len(drops) == 0 {
				continue
			}
			operations = append(operations, CurateOperation{
				Op: "merge", KeepID: keepID, DropIDs: drops, Reason: strings.TrimSpace(op.Reason),
			})
		default:
			result.Errors = append(result.Errors, fmt.Sprintf("unknown curate operation %q", op.Op))
		}
	}
	result.Operations = operations
	if !req.Apply {
		logging.Info("knowledge curate plan", map[string]any{"considered": considered, "operations": len(operations)})
		return result, nil
	}

	touched := map[string]bool{}
	for _, op := range result.Operations {
		switch op.Op {
		case "archive":
			located, ok := byID[op.ID]
			if !ok {
				continue
			}
			if err := NewMarkdownStore(s.files, located.root).Archive(ctx, op.ID); err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("archive %q: %v", op.ID, err))
				continue
			}
			result.Applied = append(result.Applied, "archive:"+op.ID)
			touched[located.root] = true
		case "merge":
			for _, dropID := range op.DropIDs {
				located, ok := byID[dropID]
				if !ok || dropID == op.KeepID {
					continue
				}
				if err := NewMarkdownStore(s.files, located.root).Archive(ctx, dropID); err != nil {
					result.Errors = append(result.Errors, fmt.Sprintf("merge %q into %q: %v", dropID, op.KeepID, err))
					continue
				}
				result.Applied = append(result.Applied, "merge:"+op.KeepID+"<-"+dropID)
				touched[located.root] = true
			}
		}
	}
	result.Errors = append(result.Errors, s.rebuildIndexes(ctx, touched)...)
	logging.Info("knowledge curate applied", map[string]any{
		"considered": considered,
		"operations": len(operations),
		"applied":    len(result.Applied),
	})
	return result, nil
}

func parseCurateResponse(text string) ([]CurateOperation, error) {
	cleaned := stripCodeFence(text)
	var payload struct {
		Operations []CurateOperation `json:"operations"`
	}
	if err := json.Unmarshal([]byte(cleaned), &payload); err != nil {
		start := strings.Index(cleaned, "{")
		end := strings.LastIndex(cleaned, "}")
		if start >= 0 && end > start {
			if retryErr := json.Unmarshal([]byte(cleaned[start:end+1]), &payload); retryErr == nil {
				return payload.Operations, nil
			}
		}
		return nil, fmt.Errorf("parse curate response: %w", err)
	}
	return payload.Operations, nil
}
