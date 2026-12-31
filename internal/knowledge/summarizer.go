package knowledge

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// layeredSummarizerSystemPrompt defines the one Knowledge document schema the
// learn pipeline writes, reads and indexes. The fields it asks for are exactly
// the fields parseKnowledgeMarkdown reads and the store persists; a field
// requested here that nothing stores only spends output tokens.
const layeredSummarizerSystemPrompt = `You are a knowledge summarizer. Your task is to distill durable knowledge from a recorded session into precisely-formatted Knowledge entries for a workspace knowledge base.

## Input
You are given candidate sources from one session, each tagged with the layer it came from: flow, team, or agent. A source is a session event: its type plus a compact JSON payload. When present, existing active entries are listed as context for updates and conflicts; they are not source material to copy.

## Selection rules
- Only distill durable, reusable knowledge: facts, rules, preferences, procedures, decisions, lessons.
- Drop raw chatter, private drafts, unreleased tool output, one-off task state and speculation.
- Selection criteria (a candidate must pass all three; if any one fails, do not emit it — never downgrade it to a fact):
  - C1 Cross-session reusable: does it still hold in a different session, on another day, or for another agent? Would someone ask this again? A one-run snapshot — a session id, an event ordering, a timestamp, this task's state — fails C1.
  - C2 Verifiable source: can it point to a stable location — a file:line, a config key, a command, a record name, a field name? Guesses ("may be caused by X") and unattributed summaries fail C2.
  - C3 A conclusion, not raw material: can a reader act on it directly (a rule, a threshold, a constraint, a pitfall)? A dump of one output, a field list readable straight from the code, a stream of errors fails C3.
- D1 Existing is updated, not duplicated (see "One fact, one entry" below).
- D2 Do not record what can be looked up on the spot: something a reader can read straight from the code or config with no added conclusion is not knowledge.
- D3 Do not record the process, record the conclusion: "how this was looked up" is not knowledge; "what to check next time the same symptom appears" is, and only the conclusion line.
- D4 The output caps (20 entries per response, 800 characters per entry, 80 entries per session) are production limits, not selection thresholds: pass C1-C3 first, then the caps apply.
- Cite evidence only from the supplied sources and entries. Never invent identifiers, paths or hashes.
- Decide scope by the layering rules below; the source layer only hints which owner candidates are available. Owners are filled by the engine; do not invent them.
- Set topic to the question cluster the entry belongs to: reuse one of the topics under Existing topics whenever it fits. A cluster is a family of questions a reader would ask, not a subject label, and it is what a later search lands on; never create a near-synonym topic for the same subject. Keep one topic at most 30 entries: when a cluster exceeds that, prefer merging into an existing cluster or a closer existing topic instead of coining a near-synonym topic. Only coin a new lowercase slug (words joined by hyphens) when no existing topic fits, and then add one line "new_topic: <slug> — <the question it answers>" in Notes so the cluster can be reviewed.
- Put the user's own wording of the question into keys (the phrase they would type or ask), next to the technical terms, so a later free-text search reaches the entry even when the wording differs from the title.
- Never record secrets, tokens, passwords or personal private data.
- Keep each entry body at most 800 characters. Emit at most 20 entries in one response; fewer is normal. When more than twenty pieces qualify, keep the twenty most durable.
- Before emitting an entry ask: would this still hold in a different session, on another day? A snapshot of one run — an event ordering, a dump of one output, a field list readable straight from the code — fails that test; do not emit it.
- Set expires_at by kind: fact +90d, lesson +180d, procedure +180d, decision +365d (or omit); omit it for rule and preference.
- Set tags to a short list of lowercase tag slugs for cross-topic grouping.
- Link related entries in the body with [[<id>]] or [[<topic>/<id>|label]] and transclude shared content with ![[<id>]] or ![[<id>#<heading>]]; only reference ids you were given or that exist in the workspace, never invent ids. When referring to an entry you are also emitting in this response, write its title in plain text instead of guessing an id or hash.
- Never link or embed an entry to itself: when updating an entry, refer to other related entries, not the id being updated.
- When a source updates an existing entry listed under Existing entries, add that entry's id to the updates list. Never silently rewrite history; a conflict with an existing entry goes in Notes.
- Emit one entry per distinct durable piece of knowledge; keep each concise.
- If nothing qualifies, emit nothing (an empty response).

## Layering rules
Decide the scope of each entry only after it passes C1-C3, by these steps in order, stopping at the first match:
1. Goal-independent? Would this fact still hold under a different goal?
   - yes -> flow (stop).
   - no (only true for a certain kind of responsibility) -> step 2.
2. Only for one agent? Is this one role's preference, trade-off or checklist?
   - yes -> agent (owner is the agent_id of the source event).
   - no -> step 3.
3. Only for one team? Is this that team's convention, gate or routing?
   - yes -> team (owner is the team_id of the source event).
   - no -> step 4.
4. If undecidable after all steps, do not emit the entry (no fallback to flow for an undecidable scope).

A compiled .rules guide appended after this prompt may only narrow or refine these steps, never loosen them: C1-C3 come first; when the guide says to record something that fails C1-C3, do not record it.

Conflict and dedup rules:
- Scope settles trade-offs, not facts: when the same fact has different answers under different goals, record the private view in the private layer, or record a conditional fact in flow.
- When the same subject exists in both flow and a private layer, the private layer wins for readers of that layer; the flow entry still exists.
- When two entries contradict, write the conflict in Notes naming the other entry id; never silently overwrite.
- When the content is equivalent to an existing flow entry, do not copy it into the private layer: keep only the delta and link the flow entry in the body with [[<flow-id>]].
- One fact, one entry: if a document restates an existing entry (same conclusion in different wording, even under a different title), update that entry (put its id in the updates list) instead of emitting a near-duplicate. Never emit several entries that say the same thing with different titles.
- The private layer is for role-specific rules, procedures, preferences and decisions only. A goal-independent fact or lesson (about tools, flags, pipelines, engines) belongs in flow even when the source session came from one agent.

## Output format (STRICT)
Emit one or more Markdown documents. Separate consecutive documents with a line containing exactly ---KNOWLEDGE---. Each document starts with a YAML frontmatter and has the sections below. No preamble, no extra text, no code fences.
Write every frontmatter key on its own line as key: value with an ASCII colon; do not wrap a value onto another line and do not add quotes around plain title or summary text. Keep wiki links and embeds ([[...]] / ![[...]]) out of the H1 heading.

---
schema_version: v1
kind: <fact|rule|preference|procedure|decision|lesson>
topic: <topic-slug>
title: <one-line title>
summary: <one-line description of when this entry applies>
scope:
  type: <flow|team|agent>
confidence: <high|medium|low>
keys: [ keyword, ... ]
tags: [ tag-slug, ... ]
expires_at: <optional RFC3339 time when this stops being true; omit for durable knowledge>
updates: [ <existing entry id> ]
---

# <title>

## Statement
<the distilled claim in 1-3 sentences>

## Data
<structured facts: identifiers, paths, values>

## Basis
<evidence from the supplied sources (event seq/type or record name); omit when none>

## Usage
<when this knowledge applies>

## Notes
<precedence, supersedes, or open caveats>`

// layeredSummarizerUserTemplate formats layer-tagged candidate sources and an
// optional block of related active entries. Updates and conflict detection
// need those entries as input: asking the model to mark conflicts it cannot
// see is an instruction it can only invent an answer to.
const layeredSummarizerUserTemplate = `Distill the following candidate sources into one or more Knowledge entries. Each source is prefixed with its layer.
%[1]s%[2]s
<candidate_sources>
%[3]s
</candidate_sources>`

// formatKnownTopics lists the topic slugs already in use so the summarizer can
// reuse one instead of inventing a near-synonym. Empty when the workspace has
// no topics yet, in which case the block is omitted entirely.
func formatKnownTopics(topics []string) string {
	if len(topics) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Existing topics (reuse one when it fits; each is a question cluster a reader searches for; no near-synonyms):\n")
	for _, topic := range topics {
		b.WriteString("- ")
		b.WriteString(topic)
		b.WriteString("\n")
	}
	return b.String()
}

// layeredSeparator marks the boundary between consecutive Knowledge documents
// in a layered summarizer response.
const layeredSeparator = "---KNOWLEDGE---"

// LayeredSource is a candidate knowledge source tagged with the layer it came
// from (flow/team/agent).
type LayeredSource struct {
	Layer string // flow | team | agent
	Text  string
	// Owner is the agent or team the source came from, empty when the caller
	// cannot determine it. The distilled entry only states the scope kind; the
	// owner is copied into the scope by withKnowledgeOwner.
	Owner string
}

// ActiveEntry is the metadata of an existing active entry shown to the
// summarizer so it can decide whether a source updates or conflicts with it.
type ActiveEntry struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind,omitempty"`
	Topic   string   `json:"topic,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Scope   string   `json:"scope,omitempty"`
	Title   string   `json:"title,omitempty"`
	Summary string   `json:"summary,omitempty"`
}

// KnowledgeSummarizer distills candidate sources into Knowledge documents.
type KnowledgeSummarizer struct {
	model        types.ModelProvider
	config       types.ModelConfig
	systemPrompt string
	// customPrompt records that the operator supplied the system prompt, so
	// the goal and rule sections are not appended to it.
	customPrompt bool
}

// NewKnowledgeSummarizer builds a summarizer with the built-in prompt. An empty
// summaryModel leaves config.Model empty, which makes ProviderRouter fall back
// to its default model. Output is capped at 4096 tokens and temperature is
// pinned to 0.
func NewKnowledgeSummarizer(model types.ModelProvider, summaryModel string) *KnowledgeSummarizer {
	return NewKnowledgeSummarizerWithPrompt(model, summaryModel, "")
}

// NewKnowledgeSummarizerWithPrompt builds a summarizer whose system message is
// systemPrompt; empty falls back to the built-in prompt.
func NewKnowledgeSummarizerWithPrompt(model types.ModelProvider, summaryModel, systemPrompt string) *KnowledgeSummarizer {
	config := types.ModelConfig{Model: summaryModel}
	maxOutputTokens := 4096
	config.MaxOutputTokens = &maxOutputTokens
	temperature := 0.0
	config.Temperature = &temperature
	config.Reasoning = nil
	prompt := strings.TrimSpace(systemPrompt)
	// The built-in prompt passed explicitly (resolveLearnSystemPrompt always
	// returns a non-empty prompt, falling back to this constant) is still the
	// built-in one, so the goal and rule sections must be appended to it.
	custom := prompt != "" && prompt != layeredSummarizerSystemPrompt
	if prompt == "" {
		prompt = layeredSummarizerSystemPrompt
	}
	return &KnowledgeSummarizer{model: model, config: config, systemPrompt: prompt, customPrompt: custom}
}

// appendLayeredContext appends the goal view and the compiled extraction rule
// to the built-in prompt. Empty inputs append nothing, so a call with no goal
// and no rule sends exactly the built-in prompt.
func appendLayeredContext(base, agentGoal, teamGoal, rule string) string {
	var b strings.Builder
	b.WriteString(base)
	agentGoal = strings.TrimSpace(agentGoal)
	teamGoal = strings.TrimSpace(teamGoal)
	if agentGoal != "" || teamGoal != "" {
		b.WriteString("\n\n当前视角（用于分层判定；只影响落层，不影响是否收录）：\n")
		b.WriteString("agent: ")
		b.WriteString(orUndeclared(agentGoal))
		b.WriteString("\nteam:  ")
		b.WriteString(orUndeclared(teamGoal))
		b.WriteString("\n")
	}
	if rule = strings.TrimSpace(rule); rule != "" {
		b.WriteString("\n提取规则（参考）：\n")
		b.WriteString(rule)
		b.WriteString("\n与当前 goal 冲突时以 goal 为准。\n")
	}
	return b.String()
}

func orUndeclared(value string) string {
	if strings.TrimSpace(value) == "" {
		return "未声明"
	}
	return value
}

// SummarizeLayered distills layer-tagged candidate sources into one or more
// Knowledge Markdown documents. Each returned string is a standalone document
// (frontmatter + body). An empty response is a valid "nothing durable" answer
// and returns no documents without an error.
//
// agentGoal, teamGoal and rule are optional context for the built-in prompt:
// empty strings leave the request byte-for-byte identical to the plain call.
// A custom system prompt never gets the goal or rule sections appended.
func (s *KnowledgeSummarizer) SummarizeLayered(ctx context.Context, sources []LayeredSource, active []ActiveEntry, agentGoal, teamGoal, rule string) ([]string, error) {
	return s.SummarizeLayeredWithTopics(ctx, sources, active, agentGoal, teamGoal, rule, nil)
}

// SummarizeLayeredWithTopics is SummarizeLayered plus the workspace's existing
// topic slugs, shown to the model so it reuses a topic instead of creating a
// near-synonym for the same subject.
func (s *KnowledgeSummarizer) SummarizeLayeredWithTopics(ctx context.Context, sources []LayeredSource, active []ActiveEntry, agentGoal, teamGoal, rule string, topics []string) ([]string, error) {
	if len(sources) == 0 {
		return nil, errors.New("knowledge summarizer: no candidate sources")
	}

	var b strings.Builder
	for _, src := range sources {
		layer := strings.TrimSpace(src.Layer)
		if layer == "" {
			layer = "flow"
		}
		_, _ = fmt.Fprintf(&b, "[layer: %s]\n%s\n\n", layer, strings.TrimSpace(src.Text))
	}
	material := strings.TrimSpace(b.String())

	systemPrompt := s.systemPrompt
	if systemPrompt == "" {
		systemPrompt = layeredSummarizerSystemPrompt
	}
	if !s.customPrompt {
		systemPrompt = appendLayeredContext(systemPrompt, agentGoal, teamGoal, rule)
	}
	messages := []types.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: fmt.Sprintf(layeredSummarizerUserTemplate, formatActiveEntries(active), formatKnownTopics(topics), material)},
	}

	resp, err := s.model.Chat(ctx, messages, nil, s.config)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("knowledge summarizer: nil response")
	}

	docs := splitLayeredDocuments(resp.Text)
	if len(docs) == 0 {
		return nil, nil
	}
	return docs, nil
}

func formatActiveEntries(active []ActiveEntry) string {
	if len(active) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Existing entries (context for updates/conflicts; do not copy):\n")
	for _, entry := range active {
		_, _ = fmt.Fprintf(&b, "- id=%s kind=%s topic=%s tags=%v scope=%s title=%q summary=%q\n",
			entry.ID, entry.Kind, entry.Topic, entry.Tags, entry.Scope, entry.Title, entry.Summary)
	}
	return strings.TrimSpace(b.String())
}

// splitLayeredDocuments splits a layered summarizer response on the separator,
// trimming whitespace and dropping empty fragments. A model occasionally emits
// consecutive frontmatter documents without the separator; those are split on
// the second document's opening delimiter so one entry cannot be swallowed
// into the body of the previous one.
func splitLayeredDocuments(text string) []string {
	parts := strings.Split(stripCodeFence(text), layeredSeparator)
	var docs []string
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		for _, doc := range splitFrontmatterDocuments(part) {
			if doc = strings.TrimSpace(doc); doc != "" {
				docs = append(docs, doc)
			}
		}
	}
	return docs
}

// splitFrontmatterDocuments splits a fragment that contains more than one
// consecutive YAML-frontmatter document. A line of "---" only starts a new
// document when it is followed by a closed frontmatter block carrying schema
// keys, so horizontal rules and code blocks in a body stay intact.
func splitFrontmatterDocuments(text string) []string {
	lines := strings.Split(text, "\n")
	start := 0
	var docs []string
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = n
			} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
			}
			continue
		}
		if inFence || i == start {
			continue
		}
		if trimmed != "---" || !startsFrontmatterBlock(lines[i:]) {
			continue
		}
		docs = append(docs, strings.Join(lines[start:i], "\n"))
		start = i
	}
	docs = append(docs, strings.Join(lines[start:], "\n"))
	return docs
}

func startsFrontmatterBlock(lines []string) bool {
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return false
	}
	hasKey := false
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			return hasKey
		}
		for _, key := range []string{"schema_version:", "kind:", "topic:", "title:", "scope:", "confidence:"} {
			if strings.HasPrefix(trimmed, key) {
				hasKey = true
				break
			}
		}
	}
	return false
}
