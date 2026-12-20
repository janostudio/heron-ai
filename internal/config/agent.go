package config

import (
	"fmt"
	"strings"

	"github.com/adrg/frontmatter"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func (l *ConfigLoader) loadAgent(path string) (*types.AgentConfig, error) {
	data, err := l.fileStore.Read(path)
	if err != nil {
		return nil, err
	}

	var agent types.AgentConfig
	body, err := frontmatter.Parse(strings.NewReader(string(data)), &agent)
	if err != nil {
		return nil, err
	}
	agent.Body = string(body)
	if agent.Structured != nil {
		agent.Structured.Schema = normalizeFrontmatterMap(agent.Structured.Schema)
	}

	if err := validateAgentPolicy(agent); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	return &agent, nil
}

// frontmatter.Parse decodes YAML with yaml.v2, which leaves nested mappings
// as map[interface{}]interface{}. Structured output consumers (schema
// validation, retry instructions, provider response_format) type-assert
// map[string]any, so the schema is rewritten once at the load boundary.
func normalizeFrontmatterMap(schema map[string]any) map[string]any {
	if len(schema) == 0 {
		return schema
	}
	out := make(map[string]any, len(schema))
	for key, value := range schema {
		out[key] = normalizeFrontmatterValue(value)
	}
	return out
}

func normalizeFrontmatterValue(value any) any {
	switch typed := value.(type) {
	case map[interface{}]interface{}:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			name, ok := key.(string)
			if !ok {
				name = fmt.Sprint(key)
			}
			out[name] = normalizeFrontmatterValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = normalizeFrontmatterValue(item)
		}
		return out
	case []interface{}:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normalizeFrontmatterValue(item)
		}
		return out
	default:
		return value
	}
}

// validateAgentPolicy rejects configuration that no longer has an effect.
//
// Removed fields are refused rather than ignored: a key that looks like it sets
// a limit but is never read is worse than a load error, because the config
// looks applied while nothing enforces it.
func validateAgentPolicy(agent types.AgentConfig) error {
	if err := validateContextConfig(agent.Name, agent.Context); err != nil {
		return err
	}
	if timeout := strings.TrimSpace(agent.Loop.Timeout); timeout != "" {
		return fmt.Errorf(
			"loop.timeout=%q is no longer supported (agent %q): an agent turn is bounded by rounds, not by wall clock. Remove timeout — hangs are caught by the model transport timeouts, the per-tool timeout, and the no-progress guards",
			timeout, agent.Name)
	}
	if agent.Loop.MaxParallelTools > 0 {
		return fmt.Errorf(
			"loop.max_parallel_tools is removed (agent %q): concurrency is set once in settings.json as runtime.max_parallel",
			agent.Name)
	}
	if value := strings.TrimSpace(agent.Loop.ToolExecution); value != "" && value != "sequential" {
		return fmt.Errorf(
			"loop.tool_execution=%q is not supported (agent %q): read-only tool batches run in parallel by default; remove tool_execution, or set it to sequential to force one-at-a-time execution",
			value, agent.Name)
	}
	if err := rejectRemovedStuckFields(agent); err != nil {
		return err
	}
	if agent.Budget.MaxModelRounds > 0 {
		return fmt.Errorf(
			"budget.max_model_rounds is removed (agent %q): use loop.max_rounds",
			agent.Name)
	}
	if agent.Budget.MaxToolCalls > 0 {
		return fmt.Errorf(
			"budget.max_tool_calls is removed (agent %q): tool work is bounded by loop.max_rounds and runtime.max_parallel",
			agent.Name)
	}
	if wall := strings.TrimSpace(agent.Budget.MaxWallTime); wall != "" {
		return fmt.Errorf(
			"budget.max_wall_time=%q is no longer supported (agent %q): remove it and bound the work with loop.max_rounds / budget.max_input_tokens if a ceiling is needed",
			wall, agent.Name)
	}
	return nil
}

func rejectRemovedStuckFields(agent types.AgentConfig) error {
	loop := agent.Loop
	fields := []struct {
		name string
		set  bool
	}{
		{"loop.max_same_tool_calls", loop.MaxSameToolCalls > 0},
		{"loop.max_no_progress_rounds", loop.MaxNoProgressRounds > 0},
		{"loop.max_same_model_texts", loop.MaxSameModelTexts > 0},
		{"loop.max_repeated_reads", loop.MaxRepeatedReads > 0},
		{"loop.stuck_action", strings.TrimSpace(loop.StuckAction) != ""},
	}
	for _, field := range fields {
		if field.set {
			return fmt.Errorf(
				"%s is removed (agent %q): use the loop.stuck group (max_same_tool_calls / max_no_progress_rounds / max_same_model_texts / max_repeated_reads / action)",
				field.name, agent.Name)
		}
	}
	return nil
}

// validateContextConfig enforces the ordering the compaction path depends on
// and rejects the context keys that were folded into engine defaults.
func validateContextConfig(agentName string, config types.ContextConfig) error {
	removed := []struct {
		name string
		set  bool
	}{
		{"context.hard_limit_ratio", config.HardLimitRatio != 0},
		{"context.output_reserve_ratio", config.OutputReserveRatio != 0},
		{"context.tool_output_ratio", config.ToolOutputRatio != 0},
		{"context.microcompact_threshold_chars", config.MicrocompactThresholdChars != 0},
		{"context.microcompact_max_chars", config.MicrocompactMaxChars != 0},
		{"context.recent_message_groups", config.RecentMessageGroups != 0},
	}
	for _, field := range removed {
		if field.set {
			return fmt.Errorf(
				"%s is removed (agent %q): context compaction keeps only target_ratio, compaction_threshold, max_tool_output_chars and compactor; the rest use engine defaults",
				field.name, agentName)
		}
	}
	resolved := config.WithDefaults()
	if resolved.TargetRatio >= resolved.CompactionThreshold {
		return fmt.Errorf(
			"context.target_ratio=%g must stay below context.compaction_threshold=%g (agent %q): compaction cannot land above the point that triggers it",
			resolved.TargetRatio, resolved.CompactionThreshold, agentName)
	}
	return nil
}
