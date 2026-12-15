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
// returned warning says what was dropped); an effort the model does not declare
// is then fitted to that model statically — its declared default when one
// applies, otherwise no explicit effort — rather than sent or refused. What is
// left is checked by ValidateReasoning as before.
func ApplyReasoningPolicy(profile types.ModelProfile, cfg *types.ModelConfig) (string, error) {
	normalized, warning := NormalizeReasoning(profile, cfg.Reasoning)
	fitted, fitWarning := FitReasoning(profile, normalized)
	cfg.Reasoning = fitted
	warnings := []string{}
	if warning != "" {
		warnings = append(warnings, warning)
	}
	if fitWarning != "" {
		warnings = append(warnings, fitWarning)
	}
	return strings.Join(warnings, " "), ValidateReasoning(profile, cfg.Reasoning)
}

// FitReasoning fits a stored effort to the model's declared values without
// asking the provider. A declared effort is kept; an undeclared one falls back
// to the model's declared default effort when that is declared too, and
// otherwise to no explicit effort (the provider default applies).
func FitReasoning(profile types.ModelProfile, reasoning *types.ReasoningConfig) (*types.ReasoningConfig, string) {
	if reasoning == nil {
		return nil, ""
	}
	fitted, warning := FitReasoningEffort(profile, reasoning.Effort)
	if warning == "" {
		return reasoning, ""
	}
	normalized := *reasoning
	normalized.Effort = fitted
	if fitted != "" && ReasoningEffortOff(normalized.Type) {
		normalized.Type = ""
	}
	return &normalized, warning
}

// FitReasoningEffort returns the effort to use for profile in place of effort,
// plus a sentence naming the change (empty when effort already fits).
//
// Every model's registry entry is the static authority on which efforts it
// accepts; configurations written before that entry changed, or switched to a
// different model, still name the old value. Fitting them here keeps one rule
// for every entry point and avoids a turn that fails after the model was
// already selected.
func FitReasoningEffort(profile types.ModelProfile, effort string) (string, string) {
	effort = strings.TrimSpace(effort)
	if effort == "" || ReasoningEffortOff(effort) {
		return effort, ""
	}
	name := reasoningModelName(profile)
	if profile.SupportsReasoning != nil && !*profile.SupportsReasoning {
		return "", fmt.Sprintf("model %s does not take a reasoning effort; ignored effort=%q", name, effort)
	}
	if len(profile.ReasoningEfforts) == 0 || reasoningEffortDeclared(profile, effort) {
		return effort, ""
	}
	if fallback := declaredDefaultEffort(profile); fallback != "" {
		return fallback, fmt.Sprintf("model %s accepts %s; replaced effort=%q with %q",
			name, strings.Join(profile.ReasoningEfforts, "/"), effort, fallback)
	}
	return "", fmt.Sprintf("model %s accepts %s; ignored effort=%q so the model default applies",
		name, strings.Join(profile.ReasoningEfforts, "/"), effort)
}

func reasoningEffortDeclared(profile types.ModelProfile, effort string) bool {
	for _, allowed := range profile.ReasoningEfforts {
		if strings.EqualFold(strings.TrimSpace(allowed), effort) {
			return true
		}
	}
	return false
}

// declaredDefaultEffort returns profile's declared default effort when the
// model lists it among its accepted values: a default the model does not
// accept cannot rescue an undeclared effort.
func declaredDefaultEffort(profile types.ModelProfile) string {
	if profile.Reasoning == nil {
		return ""
	}
	effort := strings.TrimSpace(profile.Reasoning.Effort)
	if effort == "" || ReasoningEffortOff(effort) || !reasoningEffortDeclared(profile, effort) {
		return ""
	}
	return effort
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
