package model

import (
	"fmt"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// MergeReport explains how static and discovered profiles were combined.
type MergeReport struct {
	// Static and Dynamic count the inputs before merging.
	Static  int
	Dynamic int
	// Overridden lists discovered models that a static entry pinned. This is
	// the intended way to freeze parameters, so it is reported as information,
	// not as a conflict.
	Overridden []string
	// Dropped lists names that appeared twice within one source. Static
	// duplicates are dropped so a typo cannot silently shadow the first
	// definition; discovered duplicates are dropped because the catalog is
	// supposed to be unique by id.
	Dropped []string
}

// ApplyProviderTemplates fills each profile's connection settings from the
// providers[] entry named by provider_ref.
//
// Inheritance is field by field, with the profile winning: a profile that
// spells out base_url keeps it while still inheriting the template's api_key.
// A profile without provider_ref is returned untouched, which is what keeps a
// models.json written before providers[] existed behaving identically.
func ApplyProviderTemplates(profiles []types.ModelProfile, templates []types.ProviderTemplate) ([]types.ModelProfile, error) {
	if len(templates) == 0 {
		return profiles, nil
	}
	index := make(map[string]types.ProviderTemplate, len(templates))
	for _, template := range templates {
		name := strings.TrimSpace(template.Name)
		if name == "" {
			return nil, fmt.Errorf("providers[] entry requires a name")
		}
		if _, exists := index[name]; exists {
			return nil, fmt.Errorf("providers[] declares %q twice", name)
		}
		index[name] = template
	}

	result := make([]types.ModelProfile, len(profiles))
	copy(result, profiles)
	for i := range result {
		ref := strings.TrimSpace(result[i].ProviderRef)
		if ref == "" {
			continue
		}
		template, ok := index[ref]
		if !ok {
			return nil, fmt.Errorf("model %q references unknown provider %q", modelName(result[i]), ref)
		}
		// Headers merge key by key with the profile winning: a template carries
		// what the whole provider needs, one model may add or override its own.
		if len(template.Headers) > 0 {
			merged := make(map[string]string, len(template.Headers)+len(result[i].Headers))
			for name, value := range template.Headers {
				merged[name] = value
			}
			for name, value := range result[i].Headers {
				merged[name] = value
			}
			result[i].Headers = merged
		}
		if result[i].Protocol == "" {
			result[i].Protocol = template.Protocol
		}
		if result[i].BaseURL == "" {
			result[i].BaseURL = template.BaseURL
		}
		if result[i].APIKey == "" {
			result[i].APIKey = template.APIKey
		}
		if result[i].Provider == "" {
			result[i].Provider = template.Protocol
		}
	}
	return result, nil
}

// ApplyProviderHeaders merges each profile's headers with the template named by
// provider_ref, key by key, with the profile winning.
//
// It is separate from ApplyProviderTemplates because a profile built from a
// discovery catalog already carries resolved connection settings: applying the
// template again would put an unresolved ${VAR} back into an api_key whose
// resolution had already happened, or revive a key the provider does not have.
// Headers carry no credentials, so they can be merged on their own.
func ApplyProviderHeaders(profiles []types.ModelProfile, templates []types.ProviderTemplate) []types.ModelProfile {
	if len(templates) == 0 {
		return profiles
	}
	index := make(map[string]types.ProviderTemplate, len(templates))
	for _, template := range templates {
		name := strings.TrimSpace(template.Name)
		if name == "" {
			continue
		}
		index[name] = template
	}

	result := make([]types.ModelProfile, len(profiles))
	copy(result, profiles)
	for i := range result {
		template, ok := index[strings.TrimSpace(result[i].ProviderRef)]
		if !ok || len(template.Headers) == 0 {
			continue
		}
		merged := make(map[string]string, len(template.Headers)+len(result[i].Headers))
		for name, value := range template.Headers {
			merged[name] = value
		}
		for name, value := range result[i].Headers {
			merged[name] = value
		}
		result[i].Headers = merged
	}
	return result
}

// MergeProfiles combines the two model sources into the flat list the router
// expects.
//
// Static entries come first, in file order, and are never reordered: models.json
// without a "model" field selects models[0] as the default, so putting a
// discovered model in front would silently change which model a deployment runs.
// Discovered entries follow, sorted by name for determinism.
//
// A static entry that shares a name with a discovered one is the pinning case:
// the static profile is the base and the discovered fields only fill what the
// static entry left unset. Implementing it as "override wins where non-zero"
// keeps every "not configured" value (0, "", nil) from erasing what the catalog
// declared.
func MergeProfiles(static, dynamic []types.ModelProfile) ([]types.ModelProfile, MergeReport) {
	report := MergeReport{Static: len(static), Dynamic: len(dynamic)}
	merged := make([]types.ModelProfile, 0, len(static)+len(dynamic))
	position := make(map[string]int, len(static)+len(dynamic))

	for _, profile := range static {
		name := modelName(profile)
		if name == "" {
			report.Dropped = append(report.Dropped, "<unnamed static profile>")
			continue
		}
		if _, exists := position[name]; exists {
			report.Dropped = append(report.Dropped, name)
			continue
		}
		profile.Name = name
		position[name] = len(merged)
		merged = append(merged, profile)
	}

	ordered := make([]types.ModelProfile, len(dynamic))
	copy(ordered, dynamic)
	sort.SliceStable(ordered, func(i, j int) bool { return modelName(ordered[i]) < modelName(ordered[j]) })

	for _, profile := range ordered {
		name := modelName(profile)
		if name == "" {
			report.Dropped = append(report.Dropped, "<unnamed discovered profile>")
			continue
		}
		profile.Name = name
		if index, exists := position[name]; exists {
			// The discovered profile is the base and the static entry is the
			// patch, because a patch only replaces fields it actually set. The
			// result stays at the static entry's position so file order — and
			// therefore the implicit default model — is preserved.
			merged[index] = overlayProfile(profile, merged[index])
			report.Overridden = append(report.Overridden, name)
			continue
		}
		position[name] = len(merged)
		merged = append(merged, profile)
	}
	return merged, report
}

// overlayProfile returns base with every field the override explicitly set
// replaced. A field the override left at its zero value is not "set to zero" —
// it is "not configured" — so the base value survives.
//
// Stream and OnlyReasoning are plain bools, so an explicit false cannot be
// expressed here; a profile that must disable them has to be the source of
// truth rather than a patch.
func overlayProfile(base, override types.ModelProfile) types.ModelProfile {
	result := base
	if override.ID != "" {
		result.ID = override.ID
	}
	if override.Name != "" {
		result.Name = override.Name
	}
	if override.ProviderRef != "" {
		result.ProviderRef = override.ProviderRef
	}
	if override.Provider != "" {
		result.Provider = override.Provider
	}
	if override.Protocol != "" {
		result.Protocol = override.Protocol
	}
	if override.BaseURL != "" {
		result.BaseURL = override.BaseURL
	}
	if override.ModelsURL != "" {
		result.ModelsURL = override.ModelsURL
	}
	if override.APIKey != "" {
		result.APIKey = override.APIKey
	}
	if override.MaxAllowedSize != 0 {
		result.MaxAllowedSize = override.MaxAllowedSize
	}
	if override.MaxInputTokens != 0 {
		result.MaxInputTokens = override.MaxInputTokens
	}
	if override.MaxOutputTokens != 0 {
		result.MaxOutputTokens = override.MaxOutputTokens
	}
	if override.MaxTokens != 0 {
		result.MaxTokens = override.MaxTokens
	}
	if override.Stream {
		result.Stream = true
	}
	if override.Temperature != nil {
		result.Temperature = override.Temperature
	}
	if override.TopP != nil {
		result.TopP = override.TopP
	}
	if override.TopK != nil {
		result.TopK = override.TopK
	}
	if override.RepetitionPenalty != nil {
		result.RepetitionPenalty = override.RepetitionPenalty
	}
	if override.OnlyReasoning {
		result.OnlyReasoning = true
	}
	if override.PromptCache {
		result.PromptCache = true
	}
	if override.Reasoning != nil {
		result.Reasoning = override.Reasoning
	}
	result.SupportsImages = overlayBool(result.SupportsImages, override.SupportsImages)
	result.SupportsAudio = overlayBool(result.SupportsAudio, override.SupportsAudio)
	result.SupportsVideo = overlayBool(result.SupportsVideo, override.SupportsVideo)
	result.SupportsDocuments = overlayBool(result.SupportsDocuments, override.SupportsDocuments)
	result.SupportsReasoning = overlayBool(result.SupportsReasoning, override.SupportsReasoning)
	if len(override.ReasoningEfforts) > 0 {
		result.ReasoningEfforts = override.ReasoningEfforts
	}
	result.SupportsToolCall = overlayBool(result.SupportsToolCall, override.SupportsToolCall)
	result.SupportsTemperature = overlayBool(result.SupportsTemperature, override.SupportsTemperature)
	result.SupportsTopP = overlayBool(result.SupportsTopP, override.SupportsTopP)
	result.SupportsTopK = overlayBool(result.SupportsTopK, override.SupportsTopK)
	result.SupportsRepetitionPenalty = overlayBool(result.SupportsRepetitionPenalty, override.SupportsRepetitionPenalty)
	result.SupportsStructuredOutput = overlayBool(result.SupportsStructuredOutput, override.SupportsStructuredOutput)
	if len(override.Fallback) > 0 {
		result.Fallback = override.Fallback
	}
	if override.CooldownSeconds != 0 {
		result.CooldownSeconds = override.CooldownSeconds
	}
	return result
}

func overlayBool(base, override *bool) *bool {
	if override != nil {
		return override
	}
	return base
}
