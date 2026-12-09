package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestParseCatalogOpenAIShape(t *testing.T) {
	body := `{
	  "object": "list",
	  "data": [
	    {
	      "id": "model-a",
	      "limit": {"context": 200000, "input": 160000, "output": 32000},
	      "capabilities": {
	        "tools": {"supported": true},
	        "reasoning": {"supported": true},
	        "structured_output": true,
	        "temperature": false
	      },
	      "modalities": {"input": ["text", "image"]},
	      "api": {"chat-completions": {"base_url": "https://gateway.example.com/openai/v1"}}
	    }
	  ]
	}`

	models, err := parseCatalog([]byte(body))
	if err != nil {
		t.Fatalf("parseCatalog: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(models))
	}
	got := models[0]
	if got.ID != "model-a" {
		t.Fatalf("id = %q", got.ID)
	}
	if got.ContextTokens != 200000 || got.InputTokens != 160000 || got.OutputTokens != 32000 {
		t.Fatalf("limits = %+v", got)
	}
	if got.ToolCall == nil || !*got.ToolCall {
		t.Fatalf("tool call capability not captured: %+v", got.ToolCall)
	}
	if got.Temperature == nil || *got.Temperature {
		t.Fatalf("temperature=false must be kept as an explicit false: %+v", got.Temperature)
	}
	if got.Images == nil || !*got.Images {
		t.Fatalf("image modality not captured: %+v", got.Images)
	}
	if got.ChatBaseURL != "https://gateway.example.com/openai/v1" {
		t.Fatalf("chat base_url = %q", got.ChatBaseURL)
	}
}

func TestParseCatalogBareArray(t *testing.T) {
	models, err := parseCatalog([]byte(`[{"id": "model-a"}, {"id": "model-b"}]`))
	if err != nil {
		t.Fatalf("parseCatalog: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(models))
	}
}

func TestParseCatalogRejectsUnknownShape(t *testing.T) {
	if _, err := parseCatalog([]byte(`{"error": "nope"}`)); err == nil {
		t.Fatal("expected an error for an unrecognised catalog shape")
	}
}

func TestBuildProfilesDropsEntriesThePolicyRejects(t *testing.T) {
	catalog := []DiscoveredModel{
		{ID: "keep-me", InputTokens: 100000, ToolCall: boolPtr(true)},
		{ID: "no-context", ToolCall: boolPtr(true)},
		{ID: "no-tools", InputTokens: 100000, ToolCall: boolPtr(false)},
		{ID: "tiny", InputTokens: 1000, ToolCall: boolPtr(true)},
		{ID: "excluded-model", InputTokens: 100000, ToolCall: boolPtr(true)},
		{ID: "", InputTokens: 100000},
	}
	policy := &types.DiscoveryPolicy{
		Enabled:        true,
		Include:        []string{"keep-*", "no-*", "tiny", "excluded-*"},
		Exclude:        []string{"excluded-*"},
		MinInputTokens: 64000,
	}

	profiles, dropped := BuildProfiles(catalog, types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"}, policy)

	if len(profiles) != 1 || profiles[0].Name != "keep-me" {
		t.Fatalf("kept = %+v", profiles)
	}
	if dropped.NoContext != 1 {
		t.Fatalf("no_context drops = %d", dropped.NoContext)
	}
	if dropped.ToolCall != 1 {
		t.Fatalf("tool call drops = %d", dropped.ToolCall)
	}
	if dropped.MinTokens != 1 {
		t.Fatalf("min token drops = %d", dropped.MinTokens)
	}
	if dropped.Exclude != 1 {
		t.Fatalf("exclude drops = %d", dropped.Exclude)
	}
	if dropped.NoID != 1 {
		t.Fatalf("no id drops = %d", dropped.NoID)
	}
}

func TestBuildProfilesIncludeFilterIsCaseSensitiveGlob(t *testing.T) {
	catalog := []DiscoveredModel{
		{ID: "kimi-k3", InputTokens: 100000, ToolCall: boolPtr(true)},
		{ID: "other-model", InputTokens: 100000, ToolCall: boolPtr(true)},
	}
	profiles, dropped := BuildProfiles(catalog, types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"},
		&types.DiscoveryPolicy{Enabled: true, Include: []string{"kimi-*"}})

	if len(profiles) != 1 || profiles[0].ID != "kimi-k3" {
		t.Fatalf("kept = %+v", profiles)
	}
	if dropped.Include != 1 {
		t.Fatalf("include drops = %d", dropped.Include)
	}
}

func TestBuildProfilesTruncatesDeterministically(t *testing.T) {
	catalog := []DiscoveredModel{
		{ID: "c", InputTokens: 100000},
		{ID: "a", InputTokens: 100000},
		{ID: "b", InputTokens: 100000},
	}
	policy := &types.DiscoveryPolicy{Enabled: true, MaxModels: 2}

	profiles, dropped := BuildProfiles(catalog, types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"}, policy)

	if len(profiles) != 2 {
		t.Fatalf("kept = %d", len(profiles))
	}
	if profiles[0].ID != "a" || profiles[1].ID != "b" {
		t.Fatalf("truncation must follow id order, got %q, %q", profiles[0].ID, profiles[1].ID)
	}
	if dropped.Truncated != 1 {
		t.Fatalf("truncated = %d", dropped.Truncated)
	}
}

func TestBuildProfilesAppliesDefaultsAndOverrides(t *testing.T) {
	catalog := []DiscoveredModel{
		{ID: "model-a", InputTokens: 100000, OutputTokens: 8000, ToolCall: boolPtr(true)},
	}
	policy := &types.DiscoveryPolicy{
		Enabled:    true,
		NamePrefix: "gw/",
		Defaults: &types.ModelProfile{
			MaxOutputTokens: 32000,
			Stream:          true,
		},
		Overrides: map[string]types.ModelProfile{
			"model-a": {MaxOutputTokens: 128000, Reasoning: &types.ReasoningConfig{Effort: "high"}},
		},
	}

	profiles, _ := BuildProfiles(catalog, types.ProviderTemplate{Name: "p", Protocol: "openai_chat", BaseURL: "https://api.example.com/v1"}, policy)
	if len(profiles) != 1 {
		t.Fatalf("kept = %d", len(profiles))
	}
	got := profiles[0]
	if got.Name != "gw/model-a" {
		t.Fatalf("name prefix not applied: %q", got.Name)
	}
	if got.ID != "model-a" {
		t.Fatalf("wire id must stay the catalog id: %q", got.ID)
	}
	if got.MaxOutputTokens != 128000 {
		t.Fatalf("override must win over defaults: %d", got.MaxOutputTokens)
	}
	if !got.Stream {
		t.Fatal("defaults were not applied")
	}
	if got.Reasoning == nil || got.Reasoning.Effort != "high" {
		t.Fatalf("override reasoning not applied: %+v", got.Reasoning)
	}
}

func TestBuildProfilesDefaultsCannotRenameEveryEntry(t *testing.T) {
	catalog := []DiscoveredModel{
		{ID: "model-a", InputTokens: 100000},
		{ID: "model-b", InputTokens: 100000},
	}
	policy := &types.DiscoveryPolicy{
		Enabled:  true,
		Defaults: &types.ModelProfile{Name: "same"},
	}

	profiles, _ := BuildProfiles(catalog, types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"}, policy)
	if len(profiles) != 2 {
		t.Fatalf("kept = %d", len(profiles))
	}
	if profiles[0].Name == profiles[1].Name {
		t.Fatalf("defaults must not collapse names: %q, %q", profiles[0].Name, profiles[1].Name)
	}
}

func TestResolveModelsURLRules(t *testing.T) {
	policy := &types.DiscoveryPolicy{Enabled: true}

	if _, err := resolveModelsURL(types.ProviderTemplate{Name: "p"}, policy); err == nil {
		t.Fatal("expected an error when base_url is missing")
	}

	derived, err := resolveModelsURL(types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"}, policy)
	if err != nil {
		t.Fatalf("derive models url: %v", err)
	}
	if derived != "https://api.example.com/v1/models" {
		t.Fatalf("derived = %q", derived)
	}

	crossHost := &types.DiscoveryPolicy{Enabled: true, ModelsURL: "https://attacker.example.net/models"}
	if _, err := resolveModelsURL(types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"}, crossHost); err == nil {
		t.Fatal("a models_url on another host must be rejected: the request carries the API key")
	}

	downgrade := &types.DiscoveryPolicy{Enabled: true, ModelsURL: "http://api.example.com/models"}
	if _, err := resolveModelsURL(types.ProviderTemplate{Name: "p", BaseURL: "https://api.example.com/v1"}, downgrade); err == nil {
		t.Fatal("an https provider must not be probed over plaintext")
	}
}

// newTestDiscoverer wires a Discoverer to a test server the way production is
// wired: the cache is optional and the client comes from the server so the
// request reaches it.
func newTestDiscoverer(server *httptest.Server, cache *DiscoveryCache) *Discoverer {
	return &Discoverer{Client: server.Client(), Cache: cache}
}

func catalogTemplate(server *httptest.Server) types.ProviderTemplate {
	return types.ProviderTemplate{
		Name:     "gw",
		Protocol: "openai_chat",
		BaseURL:  server.URL + "/v1",
		APIKey:   "test-key",
		Discovery: &types.DiscoveryPolicy{
			Enabled:   true,
			ModelsURL: server.URL + "/models",
		},
	}
}

func TestDiscoverReadsNetworkThenServesFromCache(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","limit":{"input":100000},"capabilities":{"tools":{"supported":true}}}]}`))
	}))
	defer server.Close()

	cache := OpenDiscoveryCache(filepath.Join(t.TempDir(), "models-cache.json"))
	discoverer := newTestDiscoverer(server, cache)

	first := discoverer.Discover(context.Background(), catalogTemplate(server))
	if first.Report.Source != "network" || len(first.Models) != 1 {
		t.Fatalf("first discovery = %+v (%d models)", first.Report, len(first.Models))
	}

	second := discoverer.Discover(context.Background(), catalogTemplate(server))
	if second.Report.Source != "cache" {
		t.Fatalf("second discovery source = %q", second.Report.Source)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("a cache hit must not re-request: %d requests", got)
	}
}

func TestDiscoverFallsBackToStaleCacheWhenCatalogFails(t *testing.T) {
	var fail int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.LoadInt32(&fail) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","limit":{"input":100000}}]}`))
	}))

	cache := OpenDiscoveryCache(filepath.Join(t.TempDir(), "models-cache.json"))
	now := time.Now()
	discoverer := &Discoverer{Client: server.Client(), Cache: cache, Now: func() time.Time { return now }}

	if first := discoverer.Discover(context.Background(), catalogTemplate(server)); first.Report.Source != "network" {
		t.Fatalf("first discovery source = %q", first.Report.Source)
	}

	// Past the default TTL the cache is no longer fresh, so the next start
	// re-requests; that request fails and the stale catalog is what keeps the
	// model pool complete.
	now = now.Add(48 * time.Hour)
	atomic.StoreInt32(&fail, 1)

	result := discoverer.Discover(context.Background(), catalogTemplate(server))
	if result.Report.Source != "cache-stale" {
		t.Fatalf("stale fallback source = %q", result.Report.Source)
	}
	if len(result.Models) != 1 {
		t.Fatalf("stale cache must still yield the cached models, got %d", len(result.Models))
	}
	if result.Report.Err == nil {
		t.Fatal("a stale fallback must still report the failure that caused it")
	}
	server.Close()
}

func TestDiscoverReportsFailureWithoutCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad key"}`))
	}))
	defer server.Close()

	discoverer := newTestDiscoverer(server, OpenDiscoveryCache(filepath.Join(t.TempDir(), "models-cache.json")))
	result := discoverer.Discover(context.Background(), catalogTemplate(server))

	if result.Report.Source != "error" {
		t.Fatalf("source = %q", result.Report.Source)
	}
	if result.Report.Err == nil || !strings.Contains(result.Report.Err.Error(), "401") {
		t.Fatalf("error = %v", result.Report.Err)
	}
	if strings.Contains(result.Report.Err.Error(), "test-key") {
		t.Fatalf("the API key must not appear in the error: %v", result.Report.Err)
	}
	if len(result.Models) != 0 {
		t.Fatalf("a failed catalog must contribute nothing, got %d models", len(result.Models))
	}
}

func TestDiscoverDisabledSkipsEverything(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
	}))
	defer server.Close()

	discoverer := newTestDiscoverer(server, nil)
	discoverer.Disabled = true

	result := discoverer.Discover(context.Background(), catalogTemplate(server))
	if result.Report.Source != "disabled" || len(result.Models) != 0 {
		t.Fatalf("result = %+v", result.Report)
	}
	if atomic.LoadInt32(&requests) != 0 {
		t.Fatal("a disabled discoverer must not issue requests")
	}
}

func TestDiscoverWithoutPolicyIsDisabled(t *testing.T) {
	discoverer := &Discoverer{}
	template := types.ProviderTemplate{Name: "gw", BaseURL: "https://api.example.com/v1"}

	if result := discoverer.Discover(context.Background(), template); result.Report.Source != "disabled" {
		t.Fatalf("source = %q", result.Report.Source)
	}
}

func TestParseCatalogEmptyListIsEmptyNotError(t *testing.T) {
	models, err := parseCatalog([]byte(`{"object":"list","data":[]}`))
	if err != nil {
		t.Fatalf("an empty catalog is still a valid catalog: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("expected no entries, got %d", len(models))
	}
}

func TestProfilesFromCatalogRecordTheirProvider(t *testing.T) {
	profiles, _ := BuildProfiles(
		[]DiscoveredModel{{ID: "model-a", InputTokens: 1000}},
		types.ProviderTemplate{Name: "gw", BaseURL: "https://api.example.com/v1"},
		nil,
	)
	if len(profiles) != 1 || profiles[0].ProviderRef != "gw" {
		t.Fatalf("provider ref = %+v", profiles)
	}
}

func TestDiscoverRejectsCrossHostRedirect(t *testing.T) {
	var leaked int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			atomic.AddInt32(&leaked, 1)
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer other.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/models", http.StatusFound)
	}))
	defer server.Close()

	discoverer := newTestDiscoverer(server, nil)
	result := discoverer.Discover(context.Background(), catalogTemplate(server))

	if result.Report.Source != "error" {
		t.Fatalf("a cross-host redirect must fail discovery, source = %q", result.Report.Source)
	}
	if atomic.LoadInt32(&leaked) != 0 {
		t.Fatal("the API key must never reach the redirect target's host")
	}
}

func TestDiscoverNeverCachesWhenTTLIsNegative(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","limit":{"input":100000}}]}`))
	}))
	defer server.Close()

	cachePath := filepath.Join(t.TempDir(), "models-cache.json")
	cache := OpenDiscoveryCache(cachePath)
	discoverer := newTestDiscoverer(server, cache)

	template := catalogTemplate(server)
	template.Discovery.CacheTTLSeconds = -1

	for i := 0; i < 2; i++ {
		if result := discoverer.Discover(context.Background(), template); result.Report.Source != "network" {
			t.Fatalf("run %d source = %q", i, result.Report.Source)
		}
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("cache_ttl_seconds=-1 must not cache, %d requests", got)
	}
	if _, err := os.Stat(cachePath); err == nil {
		t.Fatal("cache_ttl_seconds=-1 must not write a cache file")
	}
}

func catalogTemplateFor(t *testing.T) types.ProviderTemplate {
	t.Helper()
	return types.ProviderTemplate{Name: "gw", BaseURL: "https://api.example.com/openai/v1"}
}

// TestBuildProfilesSkipsNonChatModels covers the catalog's own classification:
// an image or embedding model can advertise a context window and still never
// answer a chat request.
func TestBuildProfilesSkipsNonChatModels(t *testing.T) {
	profiles, dropped := BuildProfiles([]DiscoveredModel{
		{ID: "chat-a", Type: "chat", APIFamily: "chat-completions", InputTokens: 1000},
		{ID: "image-a", Type: "image", APIFamily: "images", InputTokens: 1000},
		{ID: "embed-a", Type: "embedding", APIFamily: "embeddings", InputTokens: 1000},
	}, catalogTemplateFor(t), nil)

	require.Len(t, profiles, 1)
	require.Equal(t, "chat-a", profiles[0].ID)
	require.Equal(t, 2, dropped.UnsupportedType)
}

// TestBuildProfilesSkipsFamiliesThisEngineCannotSpeak is the second gate. The
// engine speaks three protocols now; generateContent and the non-chat API
// surfaces are the ones it still cannot call.
func TestBuildProfilesSkipsFamiliesThisEngineCannotSpeak(t *testing.T) {
	profiles, dropped := BuildProfiles([]DiscoveredModel{
		{ID: "open-model", Type: "chat", APIFamily: "chat-completions", InputTokens: 1000},
		{ID: "gpt-model", Type: "chat", APIFamily: "responses", InputTokens: 1000,
			FamilyBaseURL: "https://api.example.com/openai/v1"},
		{ID: "gemini-model", Type: "chat", APIFamily: "generate-content", InputTokens: 1000},
	}, catalogTemplateFor(t), nil)

	require.Len(t, profiles, 2)
	require.Equal(t, 1, dropped.UnsupportedAPI)

	byID := map[string]types.ModelProfile{}
	for _, profile := range profiles {
		byID[profile.ID] = profile
	}
	require.Equal(t, "openai_responses", byID["gpt-model"].Protocol,
		"a Responses model keeps its own protocol instead of being called as chat")
}

// TestBuildProfilesTakesProtocolAndEndpointFromTheFamily: the same host serves
// /openai/v1 and /anthropic/v1, so the family decides both.
func TestBuildProfilesTakesProtocolAndEndpointFromTheFamily(t *testing.T) {
	profiles, _ := BuildProfiles([]DiscoveredModel{
		{ID: "claude-model", Type: "chat", APIFamily: "messages", InputTokens: 1000,
			FamilyBaseURL: "https://api.example.com/anthropic/v1"},
		{ID: "open-model", Type: "chat", APIFamily: "chat-completions", InputTokens: 1000,
			FamilyBaseURL: "https://api.example.com/openai/v1"},
	}, catalogTemplateFor(t), nil)

	require.Len(t, profiles, 2)
	byID := map[string]types.ModelProfile{}
	for _, profile := range profiles {
		byID[profile.ID] = profile
	}
	require.Equal(t, "anthropic_messages", byID["claude-model"].Protocol)
	require.Equal(t, "https://api.example.com/anthropic/v1", byID["claude-model"].BaseURL)
	require.Equal(t, "openai_chat", byID["open-model"].Protocol)
	require.Equal(t, "https://api.example.com/openai/v1", byID["open-model"].BaseURL)
}

// TestBuildProfilesKeepsTemplateWhenCatalogSaysNothing covers a gateway that
// reports no type and no api map: the discovered model still uses the provider
// template, which is how discovery behaved before families were read.
func TestBuildProfilesKeepsTemplateWhenCatalogSaysNothing(t *testing.T) {
	profiles, dropped := BuildProfiles([]DiscoveredModel{
		{ID: "plain-model", InputTokens: 1000},
	}, types.ProviderTemplate{Name: "gw", Protocol: "openai_chat", BaseURL: "https://api.example.com/v1"}, nil)

	require.Len(t, profiles, 1)
	require.Equal(t, "openai_chat", profiles[0].Protocol)
	require.Equal(t, "https://api.example.com/v1", profiles[0].BaseURL)
	require.Zero(t, dropped.UnsupportedType+dropped.UnsupportedAPI)
}

func TestParseCatalogReadsTypeAndFamily(t *testing.T) {
	models, err := parseCatalog([]byte(`{"data":[
	  {"id":"kimi-k3","type":"chat","recommended_api":"chat-completions",
	   "api":{"chat-completions":{"base_url":"https://api.example.com/openai/v1"}},"limit":{"input":200000}},
	  {"id":"jev-1.14","type":"decision","recommended_api":"systemone",
	   "api":{"systemone":{"base_url":"https://api.example.com/systemone/v1"}},"limit":{"input":1000}}
	]}`))
	require.NoError(t, err)
	require.Len(t, models, 2)

	byID := map[string]DiscoveredModel{}
	for _, entry := range models {
		byID[entry.ID] = entry
	}
	require.Equal(t, "chat", byID["kimi-k3"].Type)
	require.Equal(t, "chat-completions", byID["kimi-k3"].APIFamily)
	require.Equal(t, "https://api.example.com/openai/v1", byID["kimi-k3"].FamilyBaseURL)
	require.Equal(t, "decision", byID["jev-1.14"].Type)
	require.Equal(t, "systemone", byID["jev-1.14"].APIFamily)
}

// TestCatalogKeepsThePublishedPrice: the page shows what the provider charges,
// so the number has to survive normalization — and an absent price has to stay
// absent, because "free" and "not published" are different claims.
func TestCatalogKeepsThePublishedPrice(t *testing.T) {
	models, err := parseCatalog([]byte(`{"data":[
	  {"id":"paid","type":"chat","limit":{"context":1000},
	   "cost":{"text":{"input":{"price":0.15,"cache":{"read":0.003}},"output":{"price":0.6}}},
	   "api":{"chat-completions":{"base_url":"https://api.example.com/v1"}}},
	  {"id":"tiered","type":"chat","limit":{"context":1000},
	   "cost":{"text":{"output":{"price":6,"overrides":[{"when":{"context":{"gt":200000}},"price":12}]}}},
	   "api":{"chat-completions":{"base_url":"https://api.example.com/v1"}}},
	  {"id":"unpriced","type":"chat","limit":{"context":1000},
	   "api":{"chat-completions":{"base_url":"https://api.example.com/v1"}}}
	]}`))
	require.NoError(t, err)
	require.Len(t, models, 3)

	paid := models[0]
	require.NotNil(t, paid.Cost)
	require.NotNil(t, paid.Cost.Text)
	require.Equal(t, 0.15, paid.Cost.Text.Input.Price)
	require.Equal(t, 0.003, paid.Cost.Text.Input.CacheRead)
	require.Equal(t, 0.6, paid.Cost.Text.Output.Price)

	tiered := models[1]
	require.NotNil(t, tiered.Cost.Text.Output)
	require.Len(t, tiered.Cost.Text.Output.Overrides, 1)
	require.Equal(t, 200000, tiered.Cost.Text.Output.Overrides[0].WhenContextGT)
	require.Equal(t, 12.0, tiered.Cost.Text.Output.Overrides[0].Price)
	require.Nil(t, tiered.Cost.Text.Input, "no input price means the page shows nothing, not zero")

	require.Nil(t, models[2].Cost, "an unpriced entry must not look free")
}
