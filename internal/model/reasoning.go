package model

import (
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// ReasoningEffortOff reports whether an effort value means "do not reason".
//
// "default" counts as off: a value the model's registry entry never named would
// otherwise travel to the provider, where the failure arrives one turn later
// with the model name several layers away from the configuration that asked for
// it.
func ReasoningEffortOff(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "off", "none", "default":
		return true
	}
	return false
}

// reasoningModelName is the name a user recognises in an error message.
func reasoningModelName(profile types.ModelProfile) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return profile.ID
}

// ValidateReasoning refuses a reasoning configuration the model cannot honour.
//
// This is the single copy of the rule. The configuration page calls it when it
// saves a model or an effort, and every provider calls it before building a
// request: the page is not the only way in — models.json, AGENT.md and the
// settings overrides all reach the same configuration without touching the page,
// and those are the paths that used to fail at the provider instead.
func ValidateReasoning(profile types.ModelProfile, reasoning *types.ReasoningConfig) error {
	if reasoning == nil {
		return nil
	}
	name := reasoningModelName(profile)
	effort := strings.TrimSpace(reasoning.Effort)
	off := effort != "" && ReasoningEffortOff(effort)

	if profile.SupportsReasoning != nil && !*profile.SupportsReasoning {
		if effort != "" && !off {
			return fmt.Errorf("model %s does not take a reasoning effort; leave it unset", name)
		}
		return nil
	}
	if off {
		if profile.OnlyReasoning {
			return fmt.Errorf("model %s always reasons; it cannot be turned off", name)
		}
		return nil
	}
	if effort == "" || len(profile.ReasoningEfforts) == 0 {
		return nil
	}
	for _, allowed := range profile.ReasoningEfforts {
		if strings.EqualFold(strings.TrimSpace(allowed), effort) {
			return nil
		}
	}
	return fmt.Errorf("model %s accepts %s, not %q", name, strings.Join(profile.ReasoningEfforts, "/"), effort)
}

// ApplyReasoningPolicy is the fixed prelude every provider runs after merging
// profile defaults and before building a request. A request to turn reasoning
// off is first reduced to "send nothing" when the model cannot honour it (the
// returned warning says what was dropped); what remains is then validated
// against the model's declared effort values, where a mismatch is an error
// rather than a request the provider would reject.
func ApplyReasoningPolicy(profile types.ModelProfile, cfg *types.ModelConfig) (string, error) {
	normalized, warning := NormalizeReasoning(profile, cfg.Reasoning)
	cfg.Reasoning = normalized
	return warning, ValidateReasoning(profile, cfg.Reasoning)
}

// NormalizeReasoning drops a "turn reasoning off" request that the model cannot
// honour, and returns a sentence saying what it dropped.
//
// Refusing the turn would be wrong: the requests that carry this intent are the
// engine's own — a structured routing agent asks for a cheap call — and failing
// them would break a configuration that never asked to disable reasoning. The
// alternative is to stop sending the parameter (a model that only reasons keeps
// reasoning) and to say so, because sending a "none" the model rejects is
// exactly the bug this replaces.
func NormalizeReasoning(profile types.ModelProfile, reasoning *types.ReasoningConfig) (*types.ReasoningConfig, string) {
	if reasoning == nil || !profile.OnlyReasoning {
		return reasoning, ""
	}
	normalized := *reasoning
	var dropped []string
	if effort := strings.TrimSpace(reasoning.Effort); effort != "" && ReasoningEffortOff(effort) {
		normalized.Effort = ""
		dropped = append(dropped, fmt.Sprintf("effort=%q", reasoning.Effort))
	}
	switch strings.ToLower(strings.TrimSpace(reasoning.Type)) {
	case "none", "disabled", "off":
		normalized.Type = ""
		dropped = append(dropped, fmt.Sprintf("type=%q", reasoning.Type))
	}
	if len(dropped) == 0 {
		return reasoning, ""
	}
	return &normalized, fmt.Sprintf("model %s always reasons; ignored %s instead of sending it",
		reasoningModelName(profile), strings.Join(dropped, " and "))
}
