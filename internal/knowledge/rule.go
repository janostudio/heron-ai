package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// engineRulesVersion invalidates every compiled extraction rule when the
// built-in layering rules change. It is folded into the fingerprint input
// instead of being stored as its own field: a version bump then looks exactly
// like any other input change (recompile on next learn).
const engineRulesVersion = 2

// Extraction rule switch values for settings.knowledge.extraction_rules.
const (
	ExtractionRulesAuto = "auto"
	ExtractionRulesOff  = "off"
)

// AgentProfile is the part of an agent definition the rule compiler and its
// fingerprint read. state.goal is deliberately absent: it is per instance and
// would recompile the rule on every task.
type AgentProfile struct {
	Goal      string
	Role      string
	Backstory string
	Body      string
	Tools     []string
	Skills    []string
	Rules     []string
}

// IsZero reports whether the profile carries no definition at all, in which
// case there is nothing to compile a rule from.
func (p AgentProfile) IsZero() bool {
	return strings.TrimSpace(p.Goal) == "" && strings.TrimSpace(p.Role) == "" &&
		strings.TrimSpace(p.Backstory) == "" && strings.TrimSpace(p.Body) == "" &&
		len(p.Tools) == 0 && len(p.Skills) == 0 && len(p.Rules) == 0
}

// TeamProfile is the part of a team definition the rule compiler and its
// fingerprint read.
type TeamProfile struct {
	Goal    string
	Members []string
}

// IsZero reports whether the profile carries no definition at all.
func (p TeamProfile) IsZero() bool {
	return strings.TrimSpace(p.Goal) == "" && len(p.Members) == 0
}

// ExtractionRule is the compiled per-scope extraction rule: guidance for the
// summarizer about what to record for one agent or team. It is a file under
// .rules/, not a knowledge entry: it never enters Load, the index or search.
type ExtractionRule struct {
	SchemaVersion string
	Scope         string
	Owner         string
	Fingerprint   string
	GeneratedAt   string
	Body          string
}

// RuleState records what happened to one owner's rule during a learn pass.
type RuleState struct {
	Scope       string `json:"scope"`
	Owner       string `json:"owner"`
	Status      string `json:"status"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Rule compilation outcomes reported in LearnSessionResult.Rules.
const (
	RuleStatusReused    = "reused"
	RuleStatusCompiled  = "compiled"
	RuleStatusUnchanged = "unchanged"
	RuleStatusFailed    = "failed"
)

// RulePath returns the workspace-relative path of one extraction rule file.
func RulePath(root, scope, owner string) string {
	return filepath.Join(root, ".rules", ruleScopeDir(scope), owner+".md")
}

func ruleScopeDir(scope string) string {
	if scope == "team" {
		return "teams"
	}
	return "agents"
}

// ruleHistoryPath keeps the previous version of one rule beside the live tree.
// The scope is part of the path because an agent and a team may share an id.
func ruleHistoryPath(root, scope, owner string) string {
	return filepath.Join(root, ".rules", ".history", ruleScopeDir(scope), owner+".md")
}

// ruleFingerprint hashes the inputs a compiled rule depends on together with
// the engine rules version. Map encoding is deterministic (encoding/json sorts
// map keys), so the same inputs always yield the same digest.
func ruleFingerprint(scope string, agent AgentProfile, team TeamProfile) string {
	hashText := func(value string) string {
		sum := sha256.Sum256([]byte(strings.TrimSpace(value)))
		return hex.EncodeToString(sum[:])
	}
	payload := map[string]any{
		"scope":                scope,
		"engine_rules_version": engineRulesVersion,
	}
	if scope == "team" {
		members := append([]string(nil), team.Members...)
		sort.Strings(members)
		payload["goal"] = strings.TrimSpace(team.Goal)
		payload["members"] = members
	} else {
		payload["goal"] = strings.TrimSpace(agent.Goal)
		payload["role"] = strings.TrimSpace(agent.Role)
		payload["backstory"] = strings.TrimSpace(agent.Backstory)
		payload["body_sha256"] = hashText(agent.Body)
		payload["tools"] = sortedCopy(agent.Tools)
		payload["skills"] = sortedCopy(agent.Skills)
		payload["rules"] = sortedCopy(agent.Rules)
	}
	encoded, _ := json.Marshal(payload)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func sortedCopy(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	sort.Strings(out)
	return out
}

// LoadRule reads one extraction rule. A missing or unparsable file is reported
// as (nil, nil): a broken rule file must not fail a learn pass, it is treated
// as absent so the rule is recompiled.
func LoadRule(files storage.FileStore, root, scope, owner string) (*ExtractionRule, error) {
	if files == nil {
		return nil, errors.New("knowledge rule: file store is required")
	}
	path := RulePath(root, scope, owner)
	data, err := files.Read(path)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var meta struct {
		SchemaVersion string `yaml:"schema_version"`
		Scope         string `yaml:"scope"`
		Owner         string `yaml:"owner"`
		Fingerprint   string `yaml:"fingerprint"`
		GeneratedAt   string `yaml:"generated_at"`
	}
	body, err := parseFrontmatterTolerant(data, &meta)
	if err != nil {
		return nil, nil
	}
	// A file with no YAML frontmatter at all parses as pure body; treat it as
	// absent so a hand-broken rule is recompiled instead of used verbatim.
	if meta.Fingerprint == "" && meta.GeneratedAt == "" && !strings.HasPrefix(strings.TrimSpace(string(data)), "---") {
		return nil, nil
	}
	rule := &ExtractionRule{
		SchemaVersion: meta.SchemaVersion,
		Scope:         meta.Scope,
		Owner:         meta.Owner,
		Fingerprint:   meta.Fingerprint,
		GeneratedAt:   meta.GeneratedAt,
		Body:          strings.TrimSpace(string(body)),
	}
	if rule.Scope == "" {
		rule.Scope = scope
	}
	if rule.Owner == "" {
		rule.Owner = owner
	}
	return rule, nil
}

// SaveRule writes one extraction rule atomically through the file store. An
// existing rule is copied to .rules/.history/<scope>/<owner>.md first so the
// previous compiled version stays recoverable after an overwrite.
func SaveRule(files storage.FileStore, root string, rule ExtractionRule) error {
	if files == nil {
		return errors.New("knowledge rule: file store is required")
	}
	if rule.Scope != "agent" && rule.Scope != "team" {
		return fmt.Errorf("knowledge rule: invalid scope %q", rule.Scope)
	}
	if err := storage.ValidatePathSegment("rule owner", rule.Owner); err != nil {
		return err
	}
	path := RulePath(root, rule.Scope, rule.Owner)
	if files.Exists(path) {
		if previous, err := files.Read(path); err == nil {
			if err := files.Write(ruleHistoryPath(root, rule.Scope, rule.Owner), previous); err != nil {
				return fmt.Errorf("backup knowledge rule %s: %w", path, err)
			}
		}
	}
	var b strings.Builder
	b.WriteString("---\n")
	if rule.SchemaVersion != "" {
		b.WriteString("schema_version: " + rule.SchemaVersion + "\n")
	}
	b.WriteString("scope: " + rule.Scope + "\n")
	b.WriteString("owner: " + rule.Owner + "\n")
	b.WriteString("fingerprint: " + rule.Fingerprint + "\n")
	b.WriteString("generated_at: " + rule.GeneratedAt + "\n")
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(rule.Body))
	b.WriteString("\n")
	return files.Write(path, []byte(b.String()))
}

// ruleCompileSystemPrompt asks the model for the per-scope extraction rule.
// The compiled rule is advisory text appended to the summarizer prompt after
// the built-in rules, so it only covers what is specific to this scope.
const ruleCompileSystemPrompt = `You write an extraction rule for one scope of a knowledge summarizer: a short guide telling the summarizer what knowledge from sessions is worth recording for this agent or team, and where it belongs.

Return ONLY Markdown, no code fences, no frontmatter, at most 800 characters, with these sections:
## 该记什么
## 不该记什么
## 落层倾向
## 粒度与写法

Fixed constraints (always include them):
- Selection criteria (all three must pass; if any fails, do not record, never downgrade to fact): C1 cross-session reusable (holds in another session, on another day, for another agent); C2 verifiable source (a file:line, config key, command, record name or field name); C3 a conclusion, not raw material (a reader can act on it — a rule, threshold, constraint or pitfall — not one output dump or a field list readable from the code).
- Layering, in order until the first match: goal-independent -> flow; only one agent -> agent; only one team -> team; undecidable after all steps -> do not record (no fallback to flow).
- An extraction rule may only narrow or refine the built-in rules, never loosen them: C1-C3 take precedence.
- One entry per durable fact; when the fact already exists, update it instead of adding a near-synonym entry.
- Reuse an existing topic; never create a near-synonym topic for the same subject.
- Keep each entry body at most 800 characters; at most 20 entries per batch; at most 30 entries per topic.
- Secret, token, password or personal private data must never be recorded.
`

// CompileRule asks the model for the extraction rule of one scope. The input is
// the scope definition only: the previous rule text is never fed back, so a
// drifted rule cannot reinforce itself.
func (s *DigestService) CompileRule(ctx context.Context, scope, owner string, agent AgentProfile, team TeamProfile, model string) (string, error) {
	if s == nil || s.provider == nil {
		return "", errors.New("knowledge rule compile requires a model provider")
	}
	var b strings.Builder
	b.WriteString("Scope: ")
	b.WriteString(scope)
	b.WriteString("\nOwner: ")
	b.WriteString(owner)
	if scope == "team" {
		b.WriteString("\nGoal: ")
		b.WriteString(strings.TrimSpace(team.Goal))
		b.WriteString("\nMembers: ")
		b.WriteString(strings.Join(sortedCopy(team.Members), ", "))
	} else {
		b.WriteString("\nGoal: ")
		b.WriteString(strings.TrimSpace(agent.Goal))
		b.WriteString("\nRole: ")
		b.WriteString(strings.TrimSpace(agent.Role))
		b.WriteString("\nBackstory: ")
		b.WriteString(strings.TrimSpace(agent.Backstory))
		b.WriteString("\nTools: ")
		b.WriteString(strings.Join(sortedCopy(agent.Tools), ", "))
		b.WriteString("\nSkills: ")
		b.WriteString(strings.Join(sortedCopy(agent.Skills), ", "))
		b.WriteString("\nRules: ")
		b.WriteString(strings.Join(sortedCopy(agent.Rules), ", "))
	}
	messages := []types.Message{
		{Role: "system", Content: ruleCompileSystemPrompt},
		{Role: "user", Content: b.String()},
	}
	maxOutputTokens := 1024
	temperature := 0.0
	config := types.ModelConfig{Model: model, MaxOutputTokens: &maxOutputTokens, Temperature: &temperature}
	resp, err := s.provider.Chat(ctx, messages, nil, config)
	if err != nil {
		return "", fmt.Errorf("compile extraction rule: %w", err)
	}
	if resp == nil {
		return "", errors.New("compile extraction rule: nil response")
	}
	text := strings.TrimSpace(stripCodeFence(resp.Text))
	if text == "" {
		return "", errors.New("compile extraction rule: empty response")
	}
	return text, nil
}

// normalizeRuleBody collapses whitespace so a recompile that only changes
// layout does not rewrite the rule file.
func normalizeRuleBody(body string) string {
	return strings.Join(strings.Fields(body), " ")
}
