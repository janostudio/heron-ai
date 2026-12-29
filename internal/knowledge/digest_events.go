package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/adrg/frontmatter"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func eventLayer(eventType string) string {
	switch eventType {
	case types.EventFlowSessionCreated, types.EventFlowSessionUpdated,
		types.EventFlowTurnStarted, types.EventFlowTurnEnded,
		types.EventSharedRecordPublished, types.EventSharedRecordConsumed, types.EventSharedRecordDelivered,
		types.EventRecoveryRequested, types.EventRecoveryCompleted, types.EventRecoveryFailed, types.EventRecoveryAbandoned,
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
	fragments := eventFragments(events, 0, callAgentMap(events))
	sources := make([]LayeredSource, 0, len(fragments))
	for _, fragment := range fragments {
		sources = append(sources, fragment.source)
	}
	return sources
}

// eventOwner extracts the owner name a layer's private entries should carry.
// The team id is on the event header. Agent-layer events carry no agent id in
// the header, so the owner comes from the payload where present and otherwise
// from the session-scoped call_id -> agent_id index built while replaying.
func eventOwner(event storage.SessionEvent, layer string, callAgents map[string]string) string {
	switch layer {
	case "team":
		return strings.TrimSpace(event.TeamID)
	case "agent":
		if id := agentIDFromPayload(event.Payload); id != "" {
			return id
		}
		for _, key := range []string{strings.TrimSpace(event.CallID), strings.TrimSpace(event.CallTurnID)} {
			if key == "" {
				continue
			}
			if id := strings.TrimSpace(callAgents[key]); id != "" {
				return id
			}
		}
		return ""
	default:
		return ""
	}
}

// agentIDFromPayload reads the agent id from the two payload shapes that carry
// one: agent_session.created/updated (payload.agent_session.agent_id) and
// spawn child events (payload.spawn.agent).
func agentIDFromPayload(payload map[string]any) string {
	if len(payload) == 0 {
		return ""
	}
	if raw, ok := payload["agent_session"]; ok {
		switch session := raw.(type) {
		case map[string]any:
			if id := strings.TrimSpace(fmt.Sprint(session["agent_id"])); id != "" && id != "<nil>" {
				return id
			}
		case types.AgentSession:
			if id := strings.TrimSpace(session.AgentID); id != "" {
				return id
			}
		}
	}
	if raw, ok := payload["spawn"]; ok {
		if spawn, ok := raw.(map[string]any); ok {
			if id := strings.TrimSpace(fmt.Sprint(spawn["agent"])); id != "" && id != "<nil>" {
				return id
			}
		}
	}
	return ""
}

// callAgentMap indexes call_id -> agent_id from the agent_session events and
// from spawn child events. Most agent-layer events carry no agent id at all,
// so their owner is resolved by looking up the call they belong to.
func callAgentMap(events []storage.SessionEvent) map[string]string {
	index := map[string]string{}
	for _, event := range events {
		if event.Type == types.EventAgentSessionCreated || event.Type == types.EventAgentSessionUpdated {
			var callID, agentID string
			switch session := event.Payload["agent_session"].(type) {
			case map[string]any:
				callID = strings.TrimSpace(fmt.Sprint(session["call_id"]))
				agentID = strings.TrimSpace(fmt.Sprint(session["agent_id"]))
			case types.AgentSession:
				callID = strings.TrimSpace(session.CallID)
				agentID = strings.TrimSpace(session.AgentID)
			}
			if callID == "" || callID == "<nil>" {
				callID = strings.TrimSpace(event.CallID)
			}
			if callID != "" && agentID != "" && agentID != "<nil>" {
				index[callID] = agentID
			}
			continue
		}
		if id := agentIDFromPayload(event.Payload); id != "" {
			if callID := strings.TrimSpace(event.CallID); callID != "" {
				index[callID] = id
			}
			if turnID := strings.TrimSpace(event.CallTurnID); turnID != "" {
				index[turnID] = id
			}
		}
	}
	return index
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

// errKnowledgeNoDocument marks a summarizer reply that carries no frontmatter
// document at all (for example a prose "Nothing qualifies."), which is a
// legitimate no-op rather than an unparsable document.
var errKnowledgeNoDocument = errors.New("knowledge summarizer emitted no frontmatter document")

// hasFrontmatterFence reports whether the text opens with a "---" fence. A
// whole frontmatter block written on the opening line counts as fenced too;
// prose without a leading fence ("Nothing qualifies.") does not.
func hasFrontmatterFence(md string) bool {
	trimmed := strings.TrimSpace(md)
	return strings.HasPrefix(trimmed, "---")
}

// parseKnowledgeMarkdown converts one summarizer document into a KnowledgeEntry
// draft. The model supplies the content fields; the id, status, source, basis
// and timestamps are assigned here so two passes over the same topic land on
// the same entry.
func parseKnowledgeMarkdown(md, sessionID string) (knowledgeDraft, error) {
	md = stripCodeFence(md)
	if !hasFrontmatterFence(md) {
		return knowledgeDraft{}, errKnowledgeNoDocument
	}
	md = normalizeModelFrontmatter(md)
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
	if kind == "" {
		// A missing kind is a formatting slip, not a bad entry: the body is
		// still usable knowledge. Default to fact rather than discarding the
		// whole document (an unknown non-empty kind is still rejected).
		kind = "fact"
	}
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

	rawExpiresAt := strings.TrimSpace(meta.ExpiresAt)
	expiresAt := rawExpiresAt
	if expiresAt != "" {
		// An unparsable timestamp is treated as "no expiry": conservative, an
		// entry kept too long is safer than one collected by a typo.
		if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
			expiresAt = ""
		}
	}

	parsedNow := time.Now().UTC()
	if rawExpiresAt == "" {
		expiresAt = defaultExpiresAt(kind, parsedNow)
	}
	now := parsedNow.Format(time.RFC3339)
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

// defaultExpiresAt is the default lifetime of an entry by kind. A kind whose
// validity is not time-bound (rule, preference) gets none, and an unparsable
// or unknown kind gets none either.
func defaultExpiresAt(kind string, now time.Time) string {
	var days int
	switch kind {
	case "fact":
		days = 90
	case "lesson", "procedure":
		days = 180
	case "decision":
		days = 365
	default:
		return ""
	}
	return now.AddDate(0, 0, days).Format(time.RFC3339)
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
