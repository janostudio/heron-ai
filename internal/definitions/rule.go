package definitions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// CreateRuleRequest is one `create_rule` call.
type CreateRuleRequest struct {
	Mode Mode
	Spec map[string]any
}

// ruleSpecKeys are the fields a create_rule spec may carry.
var ruleSpecKeys = map[string]struct{}{
	"id": {}, "name": {}, "content": {}, "body_edits": {},
	"scope": {}, "paths": {}, "agent": {},
}

// CreateRule writes .agents/rules/<id>.md (or the agent-private
// .agents/agents/<agent>/rules/<id>.md when spec.agent is set) and publishes
// the reloaded tree.
func (w *Writer) CreateRule(ctx context.Context, req CreateRuleRequest) (*ApplyResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	root, flowPath, cur, err := w.prepare()
	if err != nil {
		return nil, err
	}

	id, err := specName(req.Spec)
	if err != nil {
		return nil, err
	}
	if err := validateDefinitionName(id, "rule"); err != nil {
		return nil, err
	}
	if err := checkUnknownSpecKeys(req.Spec, ruleSpecKeys, "create_rule"); err != nil {
		return nil, err
	}

	agentID := strings.TrimSpace(stringField(req.Spec, "agent"))
	if agentID != "" {
		if err := validateDefinitionName(agentID, "agent"); err != nil {
			return nil, err
		}
		if _, ok := cur.Agents[agentID]; !ok {
			return nil, fmt.Errorf("rule %q targets agent %q, which does not exist: create the agent first", id, agentID)
		}
	}

	relPath := ruleFilePath(id, agentID)
	_, exists := cur.Rules[id]
	fileExists := fileExistsUnder(root, relPath)

	if req.Mode == ModeUpsert {
		if !exists {
			return nil, fmt.Errorf("rule %q does not exist: use mode create to add it", id)
		}
		located, locatedAgent, ok := existingRuleLocation(root, cur, id)
		if !ok {
			return nil, fmt.Errorf("rule %q is loaded but its file was not found under the config root", id)
		}
		if agentID != "" && agentID != locatedAgent {
			if locatedAgent == "" {
				return nil, fmt.Errorf("rule %q is a global rule at .agents/%s: omit spec.agent to edit it", id, filepath.ToSlash(located))
			}
			return nil, fmt.Errorf("rule %q is defined at .agents/%s under agent %q: pass agent=%s to edit it", id, filepath.ToSlash(located), locatedAgent, locatedAgent)
		}
		relPath = located
		fileExists = true
	} else {
		if exists || fileExists {
			return nil, fmt.Errorf("rule %q already exists: use mode upsert to modify it", id)
		}
	}

	document, content, err := prepareRuleDocument(root, relPath, id, req.Spec, exists)
	if err != nil {
		return nil, err
	}
	decoded, err := decodeRuleDocument(document, content)
	if err != nil {
		return nil, fmt.Errorf("rule %q: %w", id, err)
	}
	// The loader only warns about paths that can never match; a spec that
	// declares one is rejected here so the rule is never written in a state
	// where it silently never applies.
	if warning := config.RulePathConfigWarning(decoded); warning != "" {
		return nil, errors.New(warning)
	}
	if err := checkRuleScope(decoded.Scope); err != nil {
		return nil, fmt.Errorf("rule %q: %w", id, err)
	}

	data, err := renderRuleDocument(document, content)
	if err != nil {
		return nil, fmt.Errorf("rule %q: %w", id, err)
	}

	plan := &WritePlan{}
	if err := plan.Add(WriteOp{
		Path:       relPath,
		Data:       data,
		Mode:       pickWriteMode(fileExists),
		CreatesDir: true,
	}); err != nil {
		return nil, err
	}

	result := &ApplyResult{Action: "create_rule", Mode: modeLabel(exists || fileExists)}
	if err := w.apply(ctx, root, flowPath, plan, result); err != nil {
		return nil, err
	}
	return result, nil
}

func ruleFilePath(id, agentID string) string {
	if agentID == "" {
		return filepath.Join("rules", id+".md")
	}
	return filepath.Join("agents", agentID, "rules", id+".md")
}

func fileExistsUnder(root, rel string) bool {
	info, err := os.Stat(filepath.Join(root, rel))
	return err == nil && !info.IsDir()
}

// existingRuleLocation resolves where a loaded rule actually lives under the
// config root, relative to the config root, plus the owning agent when the rule
// is stored in an agent-private directory.
//
// RuleItem.Path is whatever the loader saw (absolute or relative to its base),
// and a rule file's name does not have to equal its id (the loader takes the
// frontmatter id first), so an upsert must resolve the loaded location instead
// of guessing rules/<id>.md.
func existingRuleLocation(root string, cur *types.Definitions, id string) (rel, agent string, ok bool) {
	rule, exists := cur.Rules[id]
	if !exists {
		return "", "", false
	}
	if candidate, found := configRelativeRulePath(root, rule.Path); found && fileExistsUnder(root, candidate) {
		return candidate, agentOfRulePath(candidate), true
	}
	global := filepath.Join("rules", id+".md")
	if fileExistsUnder(root, global) {
		return global, "", true
	}
	for _, name := range sortedKeys(cur.Agents) {
		private := filepath.Join("agents", name, "rules", id+".md")
		if fileExistsUnder(root, private) {
			return private, name, true
		}
	}
	return "", "", false
}

func configRelativeRulePath(root, path string) (string, bool) {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return "", false
	}
	if filepath.IsAbs(clean) {
		rel, err := filepath.Rel(root, clean)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false
		}
		return filepath.Clean(rel), true
	}
	clean = filepath.Clean(clean)
	prefix := ".agents" + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return strings.TrimPrefix(clean, prefix), true
	}
	return clean, true
}

func agentOfRulePath(rel string) string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 4 && parts[0] == "agents" && parts[2] == "rules" && parts[3] != "" {
		return parts[1]
	}
	return ""
}

func stringField(spec map[string]any, key string) string {
	value, _ := spec[key].(string)
	return value
}

// prepareRuleDocument assembles the frontmatter map and body for a rule file.
// content is the rule text (`content` in the raw spec is a body directive, not
// a frontmatter field).
func prepareRuleDocument(
	root, relPath, id string,
	spec map[string]any,
	exists bool,
) (map[string]any, string, error) {
	var base map[string]any
	content := ""
	if exists {
		raw, err := os.ReadFile(filepath.Join(root, relPath))
		if err != nil {
			return nil, "", fmt.Errorf("read rule %q: %w", id, err)
		}
		front, existingBody, err := frontmatterAndBody(raw)
		if err != nil {
			return nil, "", fmt.Errorf("decode rule %q: %w", id, err)
		}
		base = front
		content = existingBody
	} else {
		base = map[string]any{}
	}

	overlay := make(map[string]any, len(spec))
	for key, value := range spec {
		switch key {
		case "content", bodyEditsKey, "agent", "name":
			continue
		}
		overlay[key] = deepCopyValue(value)
	}
	merged := deepMergeMap(base, overlay)
	merged["id"] = id

	if rawContent, ok := spec["content"]; ok && rawContent != nil {
		text, ok := rawContent.(string)
		if !ok {
			return nil, "", errors.New("spec.content must be a string")
		}
		content = text
	}
	if rawEdits, ok := spec[bodyEditsKey]; ok && rawEdits != nil {
		if rawContent, ok := spec["content"]; ok && rawContent != nil {
			return nil, "", fmt.Errorf("spec.content and spec.%s cannot be combined: pass the whole content or the edits, not both", bodyEditsKey)
		}
		if !exists {
			return nil, "", fmt.Errorf(
				"spec.%s requires an existing rule definition: %q has no content to edit (create it with spec.content first)",
				bodyEditsKey, id)
		}
		edits, err := parseBodyEdits(rawEdits)
		if err != nil {
			return nil, "", err
		}
		content, err = applyBodyEdits(content, edits, id)
		if err != nil {
			return nil, "", err
		}
	}
	return merged, strings.TrimSpace(content), nil
}

func decodeRuleDocument(document map[string]any, content string) (types.RuleItem, error) {
	var rule types.RuleItem
	if err := decodeInto(document, &rule); err != nil {
		return types.RuleItem{}, fmt.Errorf("frontmatter: %w", err)
	}
	if rule.ID == "" {
		rule.ID, _ = document["id"].(string)
	}
	rule.Content = content
	return rule, nil
}

// checkRuleScope rejects a scope type the runtime never matches. An empty
// type is accepted as the default (`all`, see ruleVisible in runtime/team).
func checkRuleScope(scope types.Scope) error {
	switch scope.Type {
	case "", "all", "team", "agents":
		return nil
	default:
		return fmt.Errorf("invalid scope.type %q (want all, team or agents)", scope.Type)
	}
}

// renderRuleDocument writes a rule file: YAML frontmatter from the merged
// document followed by the rule content.
func renderRuleDocument(document map[string]any, content string) ([]byte, error) {
	encoded, err := marshalYAML(document)
	if err != nil {
		return nil, fmt.Errorf("encode frontmatter: %w", err)
	}
	var builder strings.Builder
	builder.WriteString("---\n")
	builder.Write(encoded)
	builder.WriteString("---\n")
	if strings.TrimSpace(content) != "" {
		builder.WriteString("\n")
		builder.WriteString(strings.Trim(content, "\n"))
		builder.WriteString("\n")
	}
	return []byte(builder.String()), nil
}
