package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/heron-ai/heron-engine/internal/config"
	"github.com/heron-ai/heron-engine/internal/model"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func buildProvider(ctx context.Context, flowPath, modelOverride string, capture ...*ModelsConfig) (*types.Definitions, *model.ProviderRouter, error) {
	loader := config.NewConfigLoader(".")
	definitions, err := loader.LoadDefinitions(ctx, config.DefinitionsLoadRequest{
		FlowPath: flowPath,
	})
	if err != nil {
		return nil, nil, err
	}
	printConditionalRules(definitions)

	models, _, err := resolveModels(ctx, modelOverride)
	if err != nil {
		return nil, nil, err
	}
	if len(capture) > 0 && capture[0] != nil {
		*capture[0] = *models
	}
	defaultProfile, err := resolveModelProfile(models)
	if err != nil {
		return nil, nil, err
	}
	if defaultProfile.APIKey == "" {
		return nil, nil, fmt.Errorf("API key for default model %q is not set", defaultProfile.Name)
	}

	provider, err := model.NewProviderRouter(models.Model, models.Models)
	if err != nil {
		return nil, nil, fmt.Errorf("build model providers: %w", err)
	}
	return definitions, provider, nil
}

type ModelsConfig struct {
	Model string `json:"model"`
	// DefaultMaxOutputTokens overrides the engine-wide cap a model call carries
	// when neither the Agent nor the model profile sets one. Absent keeps the
	// built-in default.
	DefaultMaxOutputTokens int `json:"default_max_output_tokens,omitempty"`
	// DefaultReasoningEffort overrides the effort a reasoning model uses when
	// neither the Agent nor the model profile names one. Absent keeps the
	// built-in default.
	DefaultReasoningEffort string `json:"default_reasoning_effort,omitempty"`
	// Providers declares the connection settings shared by models that name it
	// through provider_ref, and optionally the catalog to discover models from.
	Providers []types.ProviderTemplate `json:"providers,omitempty"`
	Models    []types.ModelProfile     `json:"models"`
	// Discovery is what each provider's catalog returned. It is resolved, not
	// read: no file may set it, which is why it has no JSON name.
	Discovery []types.DiscoverySnapshot `json:"-"`
	// Origins says where each registered model came from: written in models[],
	// discovered from a catalog, or both. Without it a model picker cannot show
	// that two entries with the same shape arrived by different routes.
	Origins map[string]string `json:"-"`
	// Capabilities are the non-chat models a tool can call. They are kept apart
	// from Models because a video or embedding model registered as a chat profile
	// would fail on its first turn.
	Capabilities []types.CapabilityModel `json:"-"`
}

// discoveryCachePath is where a fetched catalog is kept between starts. It sits
// under .agents/data/ because that tree is already the runtime's scratch space
// and is gitignored.
var discoveryCachePath = filepath.Join(".agents", "data", "models-cache.json")

func loadModelsConfig() (*ModelsConfig, error) {
	data, err := os.ReadFile(filepath.Join(".agents", "models.json"))
	if err != nil {
		return nil, err
	}
	var config ModelsConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	model.SetDefaultMaxOutputTokens(config.DefaultMaxOutputTokens)
	model.SetDefaultReasoningEffort(config.DefaultReasoningEffort)
	return &config, nil
}

// resolveModels turns .agents/models.json into the flat profile list the router
// needs: templates expanded, catalogs discovered, both sources merged.
//
// Discovery runs for every provider that enables it, in parallel, before the
// merge. Serially would pay one timeout per provider on start-up, so three
// unreachable providers would delay every command by fifteen seconds.
//
// The returned reports describe what each provider contributed, including the
// failures that were survived; callers print them rather than logging twice.
func resolveModels(ctx context.Context, modelOverride string) (*ModelsConfig, []model.DiscoveryReport, error) {
	models, err := loadModelsConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("load .agents/models.json: %w", err)
	}

	// Template keys are resolved before discovery because the catalog request
	// authenticates with them. The resolved value is kept in a copy: profiles
	// inherit the template's original spelling, so a `${VAR}` that is not set
	// stays "not set" instead of silently borrowing OPENAI_API_KEY from the
	// environment and sending it to whatever host the template points at.
	discoveryProviders := make([]types.ProviderTemplate, len(models.Providers))
	copy(discoveryProviders, models.Providers)
	for i := range discoveryProviders {
		discoveryProviders[i].APIKey = resolveAPIKey(discoveryProviders[i].APIKey, envAPIKeyForProtocol(discoveryProviders[i].Protocol))
	}

	staticProfiles, err := model.ApplyProviderTemplates(models.Models, models.Providers)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve providers[]: %w", err)
	}
	// Static keys resolve exactly once, after inheritance, so an inherited
	// `${VAR}` is expanded while a profile that declares no key at all still
	// gets the provider-scoped environment fallback it always had.
	for i := range staticProfiles {
		staticProfiles[i].APIKey = resolveAPIKey(staticProfiles[i].APIKey, apiKeyFallbackFor(staticProfiles[i]))
	}

	discoverer := &model.Discoverer{
		Cache:    model.OpenDiscoveryCache(discoveryCachePath),
		Disabled: discoveryDisabled(),
	}
	discovered, reports, snapshots := discoverCatalogs(ctx, discoverer, discoveryProviders)

	// Discovered profiles already carry the resolved template key, so they are
	// not resolved again: a second pass would turn "template key missing" into
	// "fall back to another provider's key".
	merged, _ := model.MergeProfiles(staticProfiles, discovered)
	// Discovered profiles are built from the catalog alone, so the template's
	// headers are merged into them here: a header the whole provider needs — a
	// routing-session id, a tenant id — has to reach the models it discovered,
	// not only the ones declared in models[].
	merged = model.ApplyProviderHeaders(merged, models.Providers)
	if err := enforceDiscoveryPolicy(models.Providers, reports); err != nil {
		return nil, reports, err
	}
	if len(merged) == 0 {
		return nil, reports, fmt.Errorf("models.json has no models: no models[] entries and none discovered (%s)", describeDiscovery(reports))
	}

	models.Models = merged
	models.Discovery = snapshots
	models.Origins = modelOrigins(staticProfiles, discovered)
	models.Capabilities = buildCapabilities(discoveryProviders, snapshots)
	if strings.TrimSpace(modelOverride) != "" {
		models.Model = modelOverride
	}
	return models, reports, nil
}

// discoverCatalogs runs every enabled provider's discovery concurrently and
// returns the discovered profiles in provider order.
//
// Provider order is part of the result: two providers that serve the same model
// id produce two distinct names only when name_prefix is set, and the later one
// must lose predictably rather than by goroutine scheduling.
func discoverCatalogs(ctx context.Context, discoverer *model.Discoverer, providers []types.ProviderTemplate) ([]types.ModelProfile, []model.DiscoveryReport, []types.DiscoverySnapshot) {
	results := make([]model.DiscoveryResult, len(providers))
	var wg sync.WaitGroup
	for i, template := range providers {
		wg.Add(1)
		go func(index int, template types.ProviderTemplate) {
			defer wg.Done()
			results[index] = discoverer.Discover(ctx, template)
		}(i, template)
	}
	wg.Wait()

	profiles := make([]types.ModelProfile, 0, len(providers))
	reports := make([]model.DiscoveryReport, 0, len(providers))
	snapshots := make([]types.DiscoverySnapshot, 0, len(providers))
	seen := make(map[string]int, len(providers))
	for _, result := range results {
		if result.Provider == "" && len(result.Models) == 0 {
			continue
		}
		reports = append(reports, result.Report)
		snapshots = append(snapshots, discoverySnapshot(result))
		for _, profile := range result.Models {
			seen[profile.Name]++
			if seen[profile.Name] > 1 {
				// Duplicate names across providers are a configuration conflict:
				// the router indexes by name, so only the first can win.
				report := result.Report
				report.Err = fmt.Errorf("model %q is served by more than one provider; only the first wins (set discovery.name_prefix to keep both)", profile.Name)
				reports[len(reports)-1] = report
				continue
			}
			profiles = append(profiles, profile)
		}
	}
	return profiles, reports, snapshots
}

// buildCapabilities turns non-chat catalog entries into something a tool can
// call: a name, the surface it lives on, the endpoint, and the provider key.
func buildCapabilities(providers []types.ProviderTemplate, snapshots []types.DiscoverySnapshot) []types.CapabilityModel {
	keys := make(map[string]string, len(providers))
	for _, provider := range providers {
		keys[provider.Name] = provider.APIKey
	}

	var out []types.CapabilityModel
	for _, snapshot := range snapshots {
		key := keys[snapshot.Provider]
		for _, entry := range snapshot.Catalog {
			if entry.Type == "" || entry.Type == "chat" {
				continue
			}
			// Without a family endpoint there is nothing to call: the provider
			// listed the model but not the surface that serves it.
			if entry.APIFamily == "" || entry.FamilyBaseURL == "" {
				continue
			}
			out = append(out, types.CapabilityModel{
				Name:      entry.ID,
				Type:      entry.Type,
				APIFamily: entry.APIFamily,
				BaseURL:   entry.FamilyBaseURL,
				APIKey:    key,
			})
		}
	}
	return out
}

// modelOrigins labels each registered model by how it got into the registry.
func modelOrigins(staticProfiles, discovered []types.ModelProfile) map[string]string {
	origins := make(map[string]string, len(staticProfiles)+len(discovered))
	for _, profile := range staticProfiles {
		origins[profile.Name] = "static"
	}
	for _, profile := range discovered {
		if origins[profile.Name] == "static" {
			origins[profile.Name] = "static+discovery"
			continue
		}
		origins[profile.Name] = "discovery"
	}
	return origins
}

// discoverySnapshot flattens one provider's result into the shape the page
// renders: the counts, the reasons entries were dropped, and the catalog itself.
func discoverySnapshot(result model.DiscoveryResult) types.DiscoverySnapshot {
	snapshot := types.DiscoverySnapshot{
		Provider:  result.Provider,
		Source:    result.Report.Source,
		Fetched:   result.Report.Fetched,
		Kept:      result.Report.Kept,
		ElapsedMS: result.Report.Elapsed.Milliseconds(),
		Dropped: map[string]int{
			"no_id":            result.Report.Dropped.NoID,
			"no_context":       result.Report.Dropped.NoContext,
			"include":          result.Report.Dropped.Include,
			"exclude":          result.Report.Dropped.Exclude,
			"tool_call":        result.Report.Dropped.ToolCall,
			"min_input_tokens": result.Report.Dropped.MinTokens,
			"max_models":       result.Report.Dropped.Truncated,
			"unsupported_type": result.Report.Dropped.UnsupportedType,
			"unsupported_api":  result.Report.Dropped.UnsupportedAPI,
		},
	}
	if result.Report.Err != nil {
		snapshot.Error = result.Report.Err.Error()
	}
	for _, entry := range result.Catalog {
		snapshot.Catalog = append(snapshot.Catalog, types.CatalogModel{
			ID:            entry.ID,
			Type:          entry.Type,
			APIFamily:     entry.APIFamily,
			FamilyBaseURL: entry.FamilyBaseURL,
			ContextTokens: entry.ContextTokens,
			OutputTokens:  entry.OutputTokens,
			ToolCall:      entry.ToolCall,
			Cost:          entry.Cost,
		})
	}
	return snapshot
}

// enforceDiscoveryPolicy turns a catalog failure into a startup error for
// providers configured with on_error: fail.
//
// A stale cache does not count as a failure: the model pool is complete, only
// possibly out of date, and refusing to start on that basis would make a
// transient network blip indistinguishable from a broken configuration.
func enforceDiscoveryPolicy(providers []types.ProviderTemplate, reports []model.DiscoveryReport) error {
	policies := make(map[string]types.ProviderTemplate, len(providers))
	for _, provider := range providers {
		policies[provider.Name] = provider
	}
	for _, report := range reports {
		if report.Err == nil || report.Source != "error" {
			continue
		}
		provider, ok := policies[report.Provider]
		if !ok || provider.Discovery == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(provider.Discovery.OnError), model.DiscoveryOnErrorFail) {
			continue
		}
		return fmt.Errorf("provider %q model discovery failed: %w", report.Provider, report.Err)
	}
	return nil
}

// describeDiscovery condenses the reports into the clause the "no models"
// error needs, so the reason a pool is empty is in the message itself.
func describeDiscovery(reports []model.DiscoveryReport) string {
	if len(reports) == 0 {
		return "no providers[] discovery configured"
	}
	parts := make([]string, 0, len(reports))
	for _, report := range reports {
		detail := report.Provider + " " + report.Source
		if report.Err != nil {
			detail += ": " + report.Err.Error()
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, "; ")
}

// discoveryDisabled reports whether the operator turned catalog discovery off
// for this machine.
//
// The switch exists because the usual reason to disable discovery is the host
// (an air-gapped build, a CI job that must not depend on a third party), which
// no single provider's configuration can express.
func discoveryDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("HERON_MODEL_DISCOVERY"))) {
	case "off", "false", "0", "disabled":
		return true
	default:
		return false
	}
}

// envAPIKeyForProtocol maps a template's protocol to the environment variable
// used when the template declares no api_key.
func envAPIKeyForProtocol(protocol string) string {
	return apiKeyFallbackFor(types.ModelProfile{Protocol: protocol})
}

func resolveModelProfile(config *ModelsConfig) (types.ModelProfile, error) {
	if config == nil || len(config.Models) == 0 {
		return types.ModelProfile{}, fmt.Errorf("models.json has no models")
	}
	selected := strings.TrimSpace(config.Model)
	if selected != "" {
		for _, item := range config.Models {
			if item.Name == selected {
				return item, nil
			}
		}
		return types.ModelProfile{}, fmt.Errorf(
			"model %q not found in the model registry: no models[] entry and nothing discovered with that name",
			selected,
		)
	}
	return config.Models[0], nil
}

// apiKeyFallbackFor maps a model profile to the environment variable that
// should be used as its API key fallback when the profile does not declare one.
// The mapping is provider-aware so a key for one provider is never injected
// into a model of another provider (for example OPENAI_API_KEY must not leak
// into an Anthropic model). Unknown or ambiguous providers get no fallback.
func apiKeyFallbackFor(profile types.ModelProfile) string {
	switch profileProtocol(profile) {
	case "anthropic":
		return os.Getenv("ANTHROPIC_API_KEY")
	case "openai":
		return os.Getenv("OPENAI_API_KEY")
	default:
		return ""
	}
}

// profileProtocol classifies a model profile into a canonical protocol name
// using the same rules as the provider router (Protocol first, then Provider,
// defaulting to openai for backwards compatibility).
func profileProtocol(profile types.ModelProfile) string {
	value := strings.ToLower(strings.TrimSpace(profile.Protocol))
	if value == "" {
		value = strings.ToLower(strings.TrimSpace(profile.Provider))
	}

	switch value {
	case "anthropic", "anthropic_messages", "messages":
		return "anthropic"
	case "openai", "openai_chat", "openai-compatible", "openai_compatible", "chat":
		return "openai"
	default:
		// Existing models.json files only have an OpenAI-compatible endpoint.
		// Keep that format as the safe backwards-compatible default.
		return "openai"
	}
}

func resolveAPIKey(configured, fallback string) string {
	if strings.HasPrefix(configured, "${") && strings.HasSuffix(configured, "}") {
		if value := os.Getenv(strings.TrimSuffix(strings.TrimPrefix(configured, "${"), "}")); value != "" {
			return value
		}
		// An explicit environment reference must not silently fall back to a
		// key for another provider (for example ANTHROPIC_API_KEY -> the
		// process's OPENAI_API_KEY).
		return ""
	}
	if configured != "" {
		return configured
	}
	return fallback
}
