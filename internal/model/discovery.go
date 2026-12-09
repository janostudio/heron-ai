package model

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// Defaults for providers[].discovery. They are exported so the docs and the
// CLI report can state the effective value instead of restating a magic number.
const (
	DefaultDiscoveryTimeout   = 5 * time.Second
	DefaultDiscoveryCacheTTL  = 24 * time.Hour
	DefaultDiscoveryMaxModels = 64
)

// DiscoveryPolicy.OnError values.
const (
	// DiscoveryOnErrorStaticOnly keeps the engine bootable when a provider
	// catalog cannot be read: the static entries still load and the failure is
	// reported as a warning.
	DiscoveryOnErrorStaticOnly = "static_only"
	// DiscoveryOnErrorFail turns a failed catalog into a startup error, for
	// deployments that would rather be down than run with a partial model pool.
	DiscoveryOnErrorFail = "fail"
)

// maxCatalogBytes caps how much of a catalog response is buffered. Catalogs are
// small (a few hundred entries); anything larger is a misconfigured endpoint and
// must not be able to make the engine allocate without bound before a single
// model is registered.
const maxCatalogBytes = 4 << 20

// DiscoveredModel is one catalog entry normalised to the fields the registry
// understands.
//
// This — not ModelProfile — is what the cache stores. Filtering, defaults and
// overrides are applied on every start, so editing include/exclude/overrides
// takes effect immediately instead of after the cache expires, and a cached
// catalog never carries credentials.
type DiscoveredModel struct {
	ID               string `json:"id"`
	ContextTokens    int    `json:"context_tokens,omitempty"`
	InputTokens      int    `json:"input_tokens,omitempty"`
	OutputTokens     int    `json:"output_tokens,omitempty"`
	ToolCall         *bool  `json:"tool_call,omitempty"`
	Reasoning        *bool  `json:"reasoning,omitempty"`
	StructuredOutput *bool  `json:"structured_output,omitempty"`
	Temperature      *bool  `json:"temperature,omitempty"`
	Images           *bool  `json:"images,omitempty"`
	ChatBaseURL      string `json:"chat_base_url,omitempty"`
	// Type is the catalog's own classification (chat, embedding, image, video,
	// realtime, transcription, decision). Only "chat" models answer a chat
	// request; registering the others would produce a profile that fails on its
	// first call.
	Type string `json:"type,omitempty"`
	// APIFamily is the wire protocol the provider serves this model on:
	// chat-completions, messages, responses, generate-content, embeddings,
	// images, systemone. Two models can both be "chat" and still need different
	// paths and payloads.
	APIFamily string `json:"api_family,omitempty"`
	// FamilyBaseURL is the endpoint that family lives under, as the catalog
	// reports it. It is authoritative: the same host serves
	// /openai/v1, /anthropic/v1 and /google/v1beta.
	FamilyBaseURL string `json:"family_base_url,omitempty"`
	// Cost is the provider's published price, per million tokens. Nil when the
	// catalog did not publish one.
	Cost *types.ModelCost `json:"cost,omitempty"`
}

// convertCost translates the provider's nested price object into the shape the
// page renders. Absent pieces stay absent: "$0" and "not published" are
// different statements and the page has to be able to tell them apart.
func convertCost(wire *struct {
	Text *struct {
		Input  *wirePrice `json:"input"`
		Output *wirePrice `json:"output"`
	} `json:"text"`
}) *types.ModelCost {
	if wire == nil || wire.Text == nil {
		return nil
	}
	price := func(source *wirePrice) *types.ModelTokenPrice {
		if source == nil {
			return nil
		}
		out := &types.ModelTokenPrice{Price: source.Price}
		if source.Cache != nil {
			out.CacheRead = source.Cache.Read
		}
		for _, override := range source.Overrides {
			converted := types.ModelCostOverride{Price: override.Price}
			if override.When != nil && override.When.Context != nil {
				converted.WhenContextGT = override.When.Context.GT
			}
			if override.Cache != nil {
				converted.CacheRead = override.Cache.Read
			}
			out.Overrides = append(out.Overrides, converted)
		}
		return out
	}
	return &types.ModelCost{Text: &types.ModelTextCost{
		Input:  price(wire.Text.Input),
		Output: price(wire.Text.Output),
	}}
}

// DiscoveryDropCounts records why catalog entries did not become profiles. The
// numbers are what --check-config prints, so "why is model X missing?" is
// answered without reading logs.
type DiscoveryDropCounts struct {
	NoID      int `json:"no_id,omitempty"`
	NoContext int `json:"no_context,omitempty"`
	Include   int `json:"include,omitempty"`
	Exclude   int `json:"exclude,omitempty"`
	ToolCall  int `json:"tool_call,omitempty"`
	MinTokens int `json:"min_tokens,omitempty"`
	Truncated int `json:"truncated,omitempty"`
	// UnsupportedType counts entries that are not chat models at all, and
	// UnsupportedAPI counts chat models served on a protocol this engine does not
	// speak. Keeping them separate is what makes "why is gpt-5.5 missing" a one
	// line answer instead of a puzzle.
	UnsupportedType int `json:"unsupported_type,omitempty"`
	UnsupportedAPI  int `json:"unsupported_api,omitempty"`
}

// Total reports how many entries were dropped for any reason.
func (c DiscoveryDropCounts) Total() int {
	return c.NoID + c.NoContext + c.Include + c.Exclude + c.ToolCall + c.MinTokens +
		c.Truncated + c.UnsupportedType + c.UnsupportedAPI
}

// DiscoveryReport describes one provider's discovery outcome.
type DiscoveryReport struct {
	Provider string
	// Source is disabled, cache, cache-stale, network, or error.
	Source  string
	Fetched int
	Kept    int
	Dropped DiscoveryDropCounts
	// Err is the catalog failure that was survived (static_only) or that
	// stopped startup (fail).
	Err     error
	Elapsed time.Duration
}

// Summary renders the one-line report used by --check-config.
func (r DiscoveryReport) Summary() string {
	var parts []string
	parts = append(parts, fmt.Sprintf("source=%s fetched=%d kept=%d", r.Source, r.Fetched, r.Kept))
	if dropped := r.Dropped; dropped.Total() > 0 {
		var reasons []string
		if dropped.Include > 0 {
			reasons = append(reasons, fmt.Sprintf("include -%d", dropped.Include))
		}
		if dropped.Exclude > 0 {
			reasons = append(reasons, fmt.Sprintf("exclude -%d", dropped.Exclude))
		}
		if dropped.ToolCall > 0 {
			reasons = append(reasons, fmt.Sprintf("require_tool_call -%d", dropped.ToolCall))
		}
		if dropped.MinTokens > 0 {
			reasons = append(reasons, fmt.Sprintf("min_input_tokens -%d", dropped.MinTokens))
		}
		if dropped.NoContext > 0 {
			reasons = append(reasons, fmt.Sprintf("no_context -%d", dropped.NoContext))
		}
		if dropped.NoID > 0 {
			reasons = append(reasons, fmt.Sprintf("no_id -%d", dropped.NoID))
		}
		if dropped.Truncated > 0 {
			reasons = append(reasons, fmt.Sprintf("max_models -%d", dropped.Truncated))
		}
		// Two gates that used to be invisible: a catalog full of image and
		// embedding models looked like a catalog whose names did not match.
		if dropped.UnsupportedType > 0 {
			reasons = append(reasons, fmt.Sprintf("unsupported_type -%d", dropped.UnsupportedType))
		}
		if dropped.UnsupportedAPI > 0 {
			reasons = append(reasons, fmt.Sprintf("unsupported_api -%d", dropped.UnsupportedAPI))
		}
		parts = append(parts, strings.Join(reasons, " "))
	}
	parts = append(parts, fmt.Sprintf("elapsed=%s", r.Elapsed.Round(time.Millisecond)))
	if r.Err != nil {
		parts = append(parts, "error="+r.Err.Error())
	}
	return strings.Join(parts, " ")
}

// DiscoveryResult pairs one provider's profiles with the report describing how
// they were obtained.
type DiscoveryResult struct {
	Provider string
	Models   []types.ModelProfile
	Report   DiscoveryReport
	// Catalog is what the provider actually returned, before any filter. The
	// page reports it because "which models does this provider offer" and "which
	// ones did this deployment keep" are different questions, and only the second
	// one is answerable from the registry.
	Catalog []DiscoveredModel
}

// Discoverer fetches provider catalogs, filters them into registry profiles and
// keeps a cache so a restart does not pay another round trip.
//
// The zero value is usable: no cache, default HTTP client, discovery disabled
// only when Disabled is set.
type Discoverer struct {
	// Client overrides the HTTP client. Tests use it to reach an httptest
	// server; production leaves it nil so each provider's timeout_ms applies.
	Client *http.Client
	Cache  *DiscoveryCache
	// Disabled turns discovery off for every provider (see
	// HERON_MODEL_DISCOVERY). An operator switch beats per-provider config
	// because the usual reason to disable is "this machine cannot reach the
	// network", which is not a property of one provider.
	Disabled bool
	// Now is injectable so cache TTL behaviour is testable without sleeping.
	Now func() time.Time
}

func (d *Discoverer) now() time.Time {
	if d != nil && d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Discover resolves one provider's catalog into profiles.
//
// It never returns an error: a failed catalog is reported through
// DiscoveryResult.Report so the caller can decide between static_only and fail
// with the whole picture in hand.
func (d *Discoverer) Discover(ctx context.Context, tpl types.ProviderTemplate) DiscoveryResult {
	start := d.now()
	result := DiscoveryResult{
		Provider: tpl.Name,
		Report:   DiscoveryReport{Provider: tpl.Name},
	}
	policy := tpl.Discovery

	result.Report.Source = "disabled"
	if policy == nil || !policy.Enabled {
		return result
	}
	if d != nil && d.Disabled {
		return result
	}

	modelsURL, err := resolveModelsURL(tpl, policy)
	if err != nil {
		result.Report.Source = "error"
		result.Report.Err = err
		result.Report.Elapsed = d.now().Sub(start)
		return result
	}

	catalog, source, fetchErr := d.catalog(ctx, tpl, modelsURL)
	result.Report.Source = source
	result.Report.Fetched = len(catalog)
	result.Report.Err = fetchErr

	profiles, dropped := BuildProfiles(catalog, tpl, policy)
	result.Models = profiles
	result.Catalog = catalog
	result.Report.Kept = len(profiles)
	result.Report.Dropped = dropped
	result.Report.Elapsed = d.now().Sub(start)

	if fetchErr != nil {
		level := logging.Warn
		if policyOnError(policy) == DiscoveryOnErrorFail {
			level = logging.Error
		}
		level("model catalog unavailable", map[string]any{
			"provider": tpl.Name,
			"url":      modelsURL,
			"source":   source,
			"error":    fetchErr.Error(),
		})
	}
	return result
}

// catalog returns the provider's entries, preferring a fresh cache and falling
// back to a stale one when the network fails.
func (d *Discoverer) catalog(ctx context.Context, tpl types.ProviderTemplate, modelsURL string) ([]DiscoveredModel, string, error) {
	// A negative TTL means "never use the cache", which has to cover all three
	// uses: reading a fresh entry, falling back to a stale one, and writing the
	// fetched result back.
	cacheEnabled := d.Cache != nil && !policyCacheDisabled(tpl.Discovery)
	if cacheEnabled {
		if models, fetchedAt, ok := d.Cache.Lookup(tpl.Name, tpl.BaseURL, modelsURL); ok {
			ttl := policyCacheTTL(tpl.Discovery)
			if ttl > 0 && d.now().Sub(fetchedAt) < ttl {
				return models, "cache", nil
			}
		}
	}

	models, err := d.fetch(ctx, tpl, modelsURL)
	if err != nil {
		if cacheEnabled {
			if cached, _, ok := d.Cache.Lookup(tpl.Name, tpl.BaseURL, modelsURL); ok {
				// Serving a stale catalog is strictly better than serving none:
				// the entries are still the provider's models, and the failure
				// is reported so the caller can see the catalog is out of date.
				return cached, "cache-stale", err
			}
		}
		return nil, "error", err
	}

	if cacheEnabled {
		if err := d.Cache.Store(tpl.Name, tpl.BaseURL, modelsURL, models); err != nil {
			// A cache write failure must not fail discovery: the catalog was
			// read successfully, and the next start simply pays another request.
			logging.Warn("model catalog cache write failed", map[string]any{
				"provider": tpl.Name,
				"error":    err.Error(),
			})
		}
	}
	return models, "network", nil
}

// fetch performs one catalog request and normalises the response.
func (d *Discoverer) fetch(ctx context.Context, tpl types.ProviderTemplate, modelsURL string) ([]DiscoveredModel, error) {
	// The client is copied rather than mutated: a caller that injects one keeps
	// its own redirect policy, and the catalog rules stay scoped to this request.
	client := &http.Client{Timeout: policyRequestTimeout(tpl.Discovery)}
	if d.Client != nil {
		copied := *d.Client
		client = &copied
	}
	if base, err := url.Parse(strings.TrimSpace(tpl.BaseURL)); err == nil && base.Host != "" {
		client.CheckRedirect = catalogRedirectCheck(base, tpl.Name)
	}
	reqCtx := ctx
	if client.Timeout == 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, policyRequestTimeout(tpl.Discovery))
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build catalog request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(tpl.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request catalog: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		// The body is deliberately not echoed: an error page from a
		// misconfigured gateway can be arbitrarily large, and this message is
		// printed at startup.
		return nil, fmt.Errorf("catalog request returned HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes))
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	return parseCatalog(data)
}

// resolveModelsURL derives and validates the catalog endpoint.
//
// The host check is a credential rule, not tidiness: the request carries the
// provider's API key, so a models_url pointing at another host would leak the
// key to whoever owns that host. Scheme is checked for the same reason — an
// https provider must not be probed over plaintext.
func resolveModelsURL(tpl types.ProviderTemplate, policy *types.DiscoveryPolicy) (string, error) {
	base := strings.TrimSpace(tpl.BaseURL)
	if base == "" {
		return "", fmt.Errorf("provider %q enables discovery but has no base_url", tpl.Name)
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("provider %q has an invalid base_url %q: %w", tpl.Name, base, err)
	}
	if baseURL.Host == "" {
		return "", fmt.Errorf("provider %q base_url %q has no host", tpl.Name, base)
	}

	raw := strings.TrimSpace(policy.ModelsURL)
	if raw == "" {
		raw = strings.TrimRight(base, "/") + "/models"
	}
	modelsURL, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("provider %q has an invalid models_url %q: %w", tpl.Name, raw, err)
	}
	if modelsURL.Host == "" {
		return "", fmt.Errorf("provider %q models_url %q has no host", tpl.Name, raw)
	}
	if err := validateCatalogTarget(modelsURL, baseURL, tpl.Name); err != nil {
		return "", err
	}
	return modelsURL.String(), nil
}

// validateCatalogTarget applies the credential rules to one URL the catalog
// request would reach.
//
// It runs on the configured URLs and again on every redirect hop: the Go client
// strips Authorization on a cross-host redirect but keeps it on a same-host
// https→http downgrade, so validating only the configured URL would leave the
// key reachable through a redirect the provider controls.
func validateCatalogTarget(target, base *url.URL, provider string) error {
	if !strings.EqualFold(target.Host, base.Host) {
		return fmt.Errorf(
			"provider %q catalog target host %q does not match base_url host %q: the API key is only sent to the provider's own host",
			provider, target.Host, base.Host,
		)
	}
	if strings.EqualFold(base.Scheme, "https") && !strings.EqualFold(target.Scheme, "https") {
		return fmt.Errorf(
			"provider %q catalog target %q downgrades an https base_url to %q",
			provider, target.String(), target.Scheme,
		)
	}
	return nil
}

// catalogRedirectCheck re-applies validateCatalogTarget to each redirect hop.
func catalogRedirectCheck(base *url.URL, provider string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return fmt.Errorf("provider %q catalog request redirected %d times", provider, len(via))
		}
		return validateCatalogTarget(req.URL, base, provider)
	}
}

// catalogEntry mirrors the catalog fields the registry can use. Pointers keep
// "the provider did not say" distinguishable from an explicit false/zero, which
// is what lets a capability stay unknown instead of silently unsupported.
type catalogEntry struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	RecommendedAPI string `json:"recommended_api"`
	Name           string `json:"name"`
	Limit          *struct {
		Context *int `json:"context"`
		Input   *int `json:"input"`
		Output  *int `json:"output"`
	} `json:"limit"`
	Capabilities *struct {
		Tools *struct {
			Supported *bool `json:"supported"`
		} `json:"tools"`
		Reasoning *struct {
			Supported *bool `json:"supported"`
		} `json:"reasoning"`
		StructuredOutput *bool `json:"structured_output"`
		Temperature      *bool `json:"temperature"`
	} `json:"capabilities"`
	Modalities *struct {
		Input []string `json:"input"`
	} `json:"modalities"`
	API map[string]struct {
		BaseURL string `json:"base_url"`
	} `json:"api"`
	// Cost is the provider's price list, per million tokens. The nested shape is
	// the one in use; fields are pointers so "absent" stays distinguishable from
	// a real zero.
	Cost *struct {
		Text *struct {
			Input  *wirePrice `json:"input"`
			Output *wirePrice `json:"output"`
		} `json:"text"`
	} `json:"cost"`
}

type wirePrice struct {
	Price float64 `json:"price"`
	Cache *struct {
		Read float64 `json:"read"`
	} `json:"cache"`
	Overrides []struct {
		When *struct {
			Context *struct {
				GT int `json:"gt"`
			} `json:"context"`
		} `json:"when"`
		Price float64 `json:"price"`
		Cache *struct {
			Read float64 `json:"read"`
		} `json:"cache"`
	} `json:"overrides"`
}

// parseCatalog accepts the shapes providers actually return: the OpenAI-style
// {"data": [...]} envelope, the {"models": [...]} variant some gateways use,
// and a bare array.
func parseCatalog(data []byte) ([]DiscoveredModel, error) {
	var envelope struct {
		Data   []catalogEntry `json:"data"`
		Models []catalogEntry `json:"models"`
	}
	trimmed := strings.TrimSpace(string(data))
	if err := json.Unmarshal(data, &envelope); err == nil {
		// A declared-but-empty list is an empty catalog, not an unreadable one:
		// nil means the field was absent, an empty non-nil slice means the
		// provider returned nothing.
		if envelope.Data != nil {
			return normalizeCatalog(envelope.Data), nil
		}
		if envelope.Models != nil {
			return normalizeCatalog(envelope.Models), nil
		}
	}
	var bare []catalogEntry
	if err := json.Unmarshal(data, &bare); err == nil {
		return normalizeCatalog(bare), nil
	}
	summary := trimmed
	if len(summary) > 120 {
		summary = summary[:120] + "…"
	}
	return nil, fmt.Errorf("catalog response is not a recognised model list: %s", summary)
}

func normalizeCatalog(entries []catalogEntry) []DiscoveredModel {
	out := make([]DiscoveredModel, 0, len(entries))
	for _, entry := range entries {
		model := DiscoveredModel{
			ID:            strings.TrimSpace(entry.ID),
			Type:          strings.ToLower(strings.TrimSpace(entry.Type)),
			ChatBaseURL:   chatCompletionsBaseURL(entry),
			APIFamily:     catalogFamily(entry),
			FamilyBaseURL: familyBaseURL(entry),
			Cost:          convertCost(entry.Cost),
		}
		if entry.Limit != nil {
			model.ContextTokens = intValue(entry.Limit.Context)
			model.InputTokens = intValue(entry.Limit.Input)
			model.OutputTokens = intValue(entry.Limit.Output)
		}
		if entry.Capabilities != nil {
			if entry.Capabilities.Tools != nil {
				model.ToolCall = entry.Capabilities.Tools.Supported
			}
			if entry.Capabilities.Reasoning != nil {
				model.Reasoning = entry.Capabilities.Reasoning.Supported
			}
			model.StructuredOutput = entry.Capabilities.StructuredOutput
			model.Temperature = entry.Capabilities.Temperature
		}
		if entry.Modalities != nil {
			model.Images = containsString(entry.Modalities.Input, "image")
		}
		out = append(out, model)
	}
	return out
}

// chatCompletionsBaseURL reads api["chat-completions"].base_url when the
// catalog advertises one; providers that do not are simply left to the
// template's base_url.
func chatCompletionsBaseURL(entry catalogEntry) string {
	return strings.TrimSpace(entry.API["chat-completions"].BaseURL)
}

// protocolForFamily maps a catalog API family to the protocol this engine speaks.
// An empty result means the family needs a transport the engine does not have
// (Responses, Gemini generateContent, embeddings, images, decisions), which is a
// reason to skip the model rather than to send it a chat request.
func protocolForFamily(family string) string {
	switch family {
	case "chat-completions":
		return "openai_chat"
	case "messages":
		return "anthropic_messages"
	case "responses":
		return "openai_responses"
	default:
		return ""
	}
}

// catalogFamilyOrdering decides which family to report when a model advertises
// several. The order is fixed so the same catalog always yields the same answer:
// map iteration is not.
var catalogFamilyOrdering = []string{
	"chat-completions", "messages", "responses", "generate-content", "interactions",
}

// catalogFamily names the wire protocol the provider serves this model on.
//
// recommended_api is the provider's own answer and wins; the api map is the
// fallback for catalogs that do not carry it.
func catalogFamily(entry catalogEntry) string {
	if family := strings.TrimSpace(entry.RecommendedAPI); family != "" {
		return family
	}
	for _, family := range catalogFamilyOrdering {
		if _, ok := entry.API[family]; ok {
			return family
		}
	}
	return ""
}

// familyBaseURL is the endpoint that family lives under.
func familyBaseURL(entry catalogEntry) string {
	family := catalogFamily(entry)
	if family == "" {
		return ""
	}
	return strings.TrimSpace(entry.API[family].BaseURL)
}

// BuildProfiles turns a cached or freshly fetched catalog into registry
// profiles under one provider's policy.
//
// The catalog is sorted by id first: providers reorder their listing between
// releases, and max_models truncation over an unstable order would silently
// swap which models a deployment has.
func BuildProfiles(catalog []DiscoveredModel, tpl types.ProviderTemplate, policy *types.DiscoveryPolicy) ([]types.ModelProfile, DiscoveryDropCounts) {
	var dropped DiscoveryDropCounts
	requireToolCall := true
	maxModels := DefaultDiscoveryMaxModels
	prefix := ""
	var include, exclude []string
	var minInputTokens int
	if policy != nil {
		if policy.RequireToolCall != nil {
			requireToolCall = *policy.RequireToolCall
		}
		if policy.MaxModels > 0 {
			maxModels = policy.MaxModels
		}
		prefix = policy.NamePrefix
		include = policy.Include
		exclude = policy.Exclude
		minInputTokens = policy.MinInputTokens
	}

	ordered := make([]DiscoveredModel, len(catalog))
	copy(ordered, catalog)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })

	profiles := make([]types.ModelProfile, 0, len(ordered))
	for _, entry := range ordered {
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			dropped.NoID++
			continue
		}
		// Type first: an image or embedding model can advertise a context window
		// and tools and still never answer a chat request. Registering it would
		// produce a profile that fails on its first call instead of at load.
		if entry.Type != "" && entry.Type != "chat" {
			dropped.UnsupportedType++
			continue
		}
		// Then the wire protocol. "chat" models are served on four different
		// families here; only two of them are protocols this engine speaks.
		if entry.APIFamily != "" && protocolForFamily(entry.APIFamily) == "" {
			dropped.UnsupportedAPI++
			continue
		}
		if len(include) > 0 && !matchesAnyPattern(include, id) {
			dropped.Include++
			continue
		}
		if matchesAnyPattern(exclude, id) {
			dropped.Exclude++
			continue
		}
		if requireToolCall && entry.ToolCall != nil && !*entry.ToolCall {
			dropped.ToolCall++
			continue
		}
		inputTokens := entry.InputTokens
		if inputTokens <= 0 {
			inputTokens = entry.ContextTokens
		}
		if inputTokens <= 0 {
			// Context capacity is the denominator of every context ratio in the
			// runtime; a profile without it cannot be budgeted, so it is not a
			// usable model entry.
			dropped.NoContext++
			continue
		}
		if minInputTokens > 0 && inputTokens < minInputTokens {
			dropped.MinTokens++
			continue
		}
		if len(profiles) >= maxModels {
			dropped.Truncated++
			continue
		}
		profiles = append(profiles, profileFromCatalog(entry, tpl, inputTokens, prefix))
	}

	if policy != nil {
		if policy.Defaults != nil {
			for i := range profiles {
				profiles[i] = patchDiscovered(profiles[i], *policy.Defaults)
			}
		}
		for i := range profiles {
			if override, ok := policy.Overrides[profiles[i].ID]; ok {
				profiles[i] = patchDiscovered(profiles[i], override)
			}
		}
	}
	return profiles, dropped
}

func profileFromCatalog(entry DiscoveredModel, tpl types.ProviderTemplate, inputTokens int, prefix string) types.ModelProfile {
	// A provider serves chat-completions, messages and the rest under different
	// paths, so the family decides both the protocol and the endpoint. The
	// template is the fallback for catalogs that do not report a family.
	protocol := tpl.Protocol
	baseURL := firstNonEmptyString(tpl.BaseURL, entry.ChatBaseURL)
	if family := protocolForFamily(entry.APIFamily); family != "" {
		protocol = family
		baseURL = firstNonEmptyString(entry.FamilyBaseURL, tpl.BaseURL, entry.ChatBaseURL)
	}

	profile := types.ModelProfile{
		ID:                       entry.ID,
		Name:                     prefix + entry.ID,
		Protocol:                 protocol,
		BaseURL:                  baseURL,
		APIKey:                   tpl.APIKey,
		MaxInputTokens:           inputTokens,
		MaxOutputTokens:          entry.OutputTokens,
		SupportsToolCall:         entry.ToolCall,
		SupportsReasoning:        entry.Reasoning,
		SupportsStructuredOutput: entry.StructuredOutput,
		SupportsTemperature:      entry.Temperature,
		SupportsImages:           entry.Images,
		// Recording the origin keeps a profile traceable back to the template
		// that produced it, which is what makes a reported model name
		// actionable.
		ProviderRef: tpl.Name,
	}
	return profile
}

// patchDiscovered applies a policy default/override to a discovered profile.
//
// Name and ID are not patchable here on purpose: Defaults applies to every
// entry, so an overridable Name would collapse the whole catalog onto one key.
// Pinning a different wire id stays available through a static models[] entry,
// where the intent is unambiguous.
func patchDiscovered(base, patch types.ModelProfile) types.ModelProfile {
	patch.Name = base.Name
	patch.ID = base.ID
	patch.ProviderRef = base.ProviderRef
	return overlayProfile(base, patch)
}

// matchesAnyPattern reports whether value matches at least one glob. An empty
// pattern list matches nothing, which is what makes an absent exclude list mean
// "exclude nothing" rather than "exclude everything".
func matchesAnyPattern(patterns []string, value string) bool {
	if len(patterns) == 0 {
		return false
	}
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if ok, err := path.Match(pattern, value); err == nil && ok {
			return true
		}
		if pattern == value {
			return true
		}
	}
	return false
}

func policyRequestTimeout(p *types.DiscoveryPolicy) time.Duration {
	if p == nil || p.TimeoutMS <= 0 {
		return DefaultDiscoveryTimeout
	}
	return time.Duration(p.TimeoutMS) * time.Millisecond
}

func policyCacheTTL(p *types.DiscoveryPolicy) time.Duration {
	if p == nil {
		return DefaultDiscoveryCacheTTL
	}
	if p.CacheTTLSeconds < 0 {
		// Negative means "never cache", which is what a caller wants while
		// iterating on include/exclude against a live provider.
		return 0
	}
	if p.CacheTTLSeconds == 0 {
		return DefaultDiscoveryCacheTTL
	}
	return time.Duration(p.CacheTTLSeconds) * time.Second
}

// policyCacheDisabled reports whether the policy opted out of the cache
// entirely (cache_ttl_seconds < 0).
func policyCacheDisabled(p *types.DiscoveryPolicy) bool {
	return p != nil && p.CacheTTLSeconds < 0
}

func policyOnError(p *types.DiscoveryPolicy) string {
	if p == nil || strings.TrimSpace(p.OnError) == "" {
		return DiscoveryOnErrorStaticOnly
	}
	if strings.EqualFold(strings.TrimSpace(p.OnError), DiscoveryOnErrorFail) {
		return DiscoveryOnErrorFail
	}
	return DiscoveryOnErrorStaticOnly
}

func intValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func containsString(values []string, target string) *bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			result := true
			return &result
		}
	}
	return nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
