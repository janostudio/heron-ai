package model

import (
	"fmt"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// MergeProfileDefaults applies the selected model's defaults first and then
// applies the Agent/request values on top. The Agent config is intentionally
// sparse: nil means "not configured", while a non-nil pointer is an explicit
// override (including zero).
func MergeProfileDefaults(profile types.ModelProfile, override types.ModelConfig) types.ModelConfig {
	result := override

	if result.Model == "" {
		result.Model = modelName(profile)
	}
	if result.Provider == "" {
		result.Provider = profile.Provider
	}
	if result.BaseURL == "" {
		result.BaseURL = profile.BaseURL
	}
	if result.APIKey == "" {
		result.APIKey = profile.APIKey
	}
	if result.MaxInputTokens <= 0 {
		result.MaxInputTokens = profile.MaxInputTokens
	}
	if result.Temperature == nil {
		result.Temperature = profile.Temperature
	}
	if result.TopP == nil {
		result.TopP = profile.TopP
	}
	if result.TopK == nil {
		result.TopK = profile.TopK
	}
	if result.RepetitionPenalty == nil {
		result.RepetitionPenalty = profile.RepetitionPenalty
	}
	if result.Reasoning == nil {
		result.Reasoning = profile.Reasoning
	}
	if !namesReasoning(result.Reasoning) && acceptsDefaultReasoningEffort(profile) {
		reasoning := types.ReasoningConfig{}
		if result.Reasoning != nil {
			reasoning = *result.Reasoning
		}
		reasoning.Effort = configuredReasoningEffort
		result.Reasoning = &reasoning
	}
	if result.OutputTokenLimit() == nil {
		value := profile.MaxOutputTokens
		if value <= 0 {
			value = profile.MaxTokens
		}
		if value <= 0 || value > defaultOutputTokens {
			value = defaultOutputTokens
		}
		result.MaxOutputTokens = &value
	}

	return result
}

// defaultMaxOutputTokens is the engine-wide output cap applied to every model
// whose own cap is wider, so the default does not differ per model. Reasoning
// tokens share this budget with the visible reply: a cap sized for prose alone
// can end a turn before any answer appears. models.json's
// default_max_output_tokens replaces it at load time.
const defaultMaxOutputTokens = 32000

var defaultOutputTokens = defaultMaxOutputTokens

// SetDefaultMaxOutputTokens overrides the engine-wide output cap with the value
// models.json declares. A non-positive value keeps the built-in default.
func SetDefaultMaxOutputTokens(limit int) {
	if limit > 0 {
		defaultOutputTokens = limit
	}
}

// DefaultMaxOutputTokens reports the engine-wide output cap in effect.
func DefaultMaxOutputTokens() int { return defaultOutputTokens }

// defaultReasoningEffort is the effort a reasoning model uses when neither the
// Agent nor the model profile names one. It is sent only to models that declare
// reasoning support and accept the level, so a model without reasoning never
// receives it. models.json's default_reasoning_effort replaces it at load time.
const defaultReasoningEffort = "medium"

var configuredReasoningEffort = defaultReasoningEffort

// SetDefaultReasoningEffort overrides the default reasoning effort. An empty
// value keeps the built-in default.
func SetDefaultReasoningEffort(effort string) {
	if strings.TrimSpace(effort) != "" {
		configuredReasoningEffort = strings.TrimSpace(effort)
	}
}

// DefaultReasoningEffort reports the reasoning effort used when a call names none.
func DefaultReasoningEffort() string { return configuredReasoningEffort }

// namesReasoning reports whether the config says anything about how hard to
// reason: an explicit effort, or an explicit request to turn reasoning off.
func namesReasoning(cfg *types.ReasoningConfig) bool {
	if cfg == nil {
		return false
	}
	if strings.TrimSpace(cfg.Effort) != "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "none", "off", "disabled":
		return true
	}
	return false
}

// acceptsDefaultReasoningEffort reports whether the model reasons and accepts
// the configured default level.
func acceptsDefaultReasoningEffort(profile types.ModelProfile) bool {
	if configuredReasoningEffort == "" {
		return false
	}
	supports := profile.OnlyReasoning || (profile.SupportsReasoning != nil && *profile.SupportsReasoning)
	if !supports {
		return false
	}
	if len(profile.ReasoningEfforts) == 0 {
		return true
	}
	return reasoningEffortDeclared(profile, configuredReasoningEffort)
}

func modelName(profile types.ModelProfile) string {
	if strings.TrimSpace(profile.Name) != "" {
		return profile.Name
	}
	return profile.ID
}

// requestModelName returns the model identifier to send on the wire. The
// profile ID is authoritative when present; otherwise it falls back to the
// display/match name so legacy profiles without an explicit ID keep working.
func requestModelName(profile types.ModelProfile) string {
	if strings.TrimSpace(profile.ID) != "" {
		return profile.ID
	}
	return modelName(profile)
}

func profileProtocol(profile types.ModelProfile, override types.ModelConfig) string {
	value := strings.ToLower(strings.TrimSpace(profile.Protocol))
	if value == "" {
		value = strings.ToLower(strings.TrimSpace(profile.Provider))
	}
	if value == "" && strings.TrimSpace(override.Provider) != "" {
		value = strings.ToLower(strings.TrimSpace(override.Provider))
	}

	switch value {
	case "responses", "openai_responses":
		return "openai_responses"
	case "anthropic", "anthropic_messages", "messages":
		return "anthropic_messages"
	case "openai", "openai_chat", "openai-compatible", "openai_compatible", "chat":
		return "openai_chat"
	default:
		// Existing models.json files only have an OpenAI-compatible endpoint.
		// Keep that format as the safe backwards-compatible default.
		return "openai_chat"
	}
}

func validateProfile(profile types.ModelProfile) error {
	if strings.TrimSpace(modelName(profile)) == "" {
		return fmt.Errorf("model profile requires id or name")
	}
	if strings.TrimSpace(profile.BaseURL) == "" {
		return fmt.Errorf("model %q requires base_url", modelName(profile))
	}
	return nil
}
