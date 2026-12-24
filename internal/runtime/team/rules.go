package team

import (
	"context"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func renderRules(definitions map[string]types.RuleItem, names []string, agentID, teamID string) string {
	if len(definitions) == 0 || len(names) == 0 {
		return ""
	}

	var sections []string
	for _, name := range names {
		rule, ok := definitions[name]
		if !ok || !ruleVisible(rule, agentID, teamID) || strings.TrimSpace(rule.Content) == "" {
			continue
		}
		sections = append(sections, "### "+rule.ID+"\n"+strings.TrimSpace(rule.Content))
	}
	return strings.Join(sections, "\n\n")
}

// renderResidentRules renders the rules that are always in the system prompt,
// deferring body reads to the loader.
//
// Rules that declare paths are skipped here on purpose: they belong to a
// directory, not to the Agent, and rendering them unconditionally is exactly the
// cost this split exists to avoid. They are collected by conditionalRules and
// injected when a tool touches a matching path.
func (r *Runtime) renderResidentRules(ctx context.Context, definitions map[string]types.RuleItem, names []string, agentID, teamID string) string {
	if len(definitions) == 0 || len(names) == 0 {
		return ""
	}

	var sections []string
	for _, name := range names {
		rule, ok := definitions[name]
		if !ok || !ruleVisible(rule, agentID, teamID) || len(rule.Paths) > 0 {
			continue
		}

		content := strings.TrimSpace(rule.Content)
		if content == "" && rule.Path != "" && r.ruleLoader != nil {
			loaded, err := r.ruleLoader(ctx, rule.Path)
			if err != nil {
				continue
			}
			content = strings.TrimSpace(loaded)
		}
		if content == "" {
			continue
		}

		sections = append(sections, "### "+rule.ID+"\n"+content)
	}
	return strings.Join(sections, "\n\n")
}

// conditionalRules collects the referenced rules that declare paths, in the
// order the Agent lists them, with their bodies loaded.
//
// The order is the Agent's, not the filesystem's: a rule list is a document a
// human wrote, and "the security rule first" is information worth keeping when
// several rules trigger on one path.
func (r *Runtime) conditionalRules(ctx context.Context, definitions map[string]types.RuleItem, names []string, agentID, teamID string) []types.ConditionalRule {
	if len(definitions) == 0 || len(names) == 0 {
		return nil
	}
	var collected []types.ConditionalRule
	for _, name := range names {
		rule, ok := definitions[name]
		if !ok || !ruleVisible(rule, agentID, teamID) || len(rule.Paths) == 0 {
			continue
		}
		content := strings.TrimSpace(rule.Content)
		if content == "" && rule.Path != "" && r.ruleLoader != nil {
			loaded, err := r.ruleLoader(ctx, rule.Path)
			if err != nil {
				continue
			}
			content = strings.TrimSpace(loaded)
		}
		if content == "" {
			continue
		}
		collected = append(collected, types.ConditionalRule{
			ID:    rule.ID,
			Paths: append([]string(nil), rule.Paths...),
			Body:  content,
		})
	}
	return collected
}

func ruleVisible(rule types.RuleItem, agentID, teamID string) bool {
	switch rule.Scope.Type {
	case "", "all":
		return true
	case "team":
		return contains(rule.Scope.Teams, teamID)
	case "agents":
		return contains(rule.Scope.Agents, agentID)
	default:
		return false
	}
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func appendUnique(values []string, extra ...string) []string {
	seen := make(map[string]struct{}, len(values)+len(extra))
	for _, value := range values {
		seen[value] = struct{}{}
	}
	for _, value := range extra {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		values = append(values, value)
		seen[value] = struct{}{}
	}
	return values
}
