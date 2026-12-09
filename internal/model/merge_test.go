package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestApplyProviderTemplatesInheritsConnectionSettings(t *testing.T) {
	templates := []types.ProviderTemplate{
		{Name: "gw", Protocol: "openai_chat", BaseURL: "https://api.example.com/v1", APIKey: "resolved-key"},
	}
	profiles := []types.ModelProfile{
		{Name: "plain", BaseURL: "https://own.example.com/v1"},
		{Name: "via-template", ProviderRef: "gw"},
		{Name: "partial", ProviderRef: "gw", BaseURL: "https://override.example.com/v1"},
	}

	result, err := ApplyProviderTemplates(profiles, templates)
	if err != nil {
		t.Fatalf("ApplyProviderTemplates: %v", err)
	}
	if result[0].APIKey != "" {
		t.Fatalf("a profile without provider_ref must stay untouched: %+v", result[0])
	}
	if result[1].BaseURL != "https://api.example.com/v1" || result[1].APIKey != "resolved-key" || result[1].Protocol != "openai_chat" {
		t.Fatalf("template not inherited: %+v", result[1])
	}
	if result[2].BaseURL != "https://override.example.com/v1" {
		t.Fatalf("an explicit base_url must win over the template: %+v", result[2])
	}
	if result[2].APIKey != "resolved-key" {
		t.Fatalf("inheritance is per field: %+v", result[2])
	}
}

func TestApplyProviderTemplatesRejectsUnknownReference(t *testing.T) {
	profiles := []types.ModelProfile{{Name: "model-a", ProviderRef: "missing"}}
	if _, err := ApplyProviderTemplates(profiles, []types.ProviderTemplate{{Name: "gw"}}); err == nil {
		t.Fatal("expected an error for an unknown provider_ref")
	}
}

func TestMergeProfilesKeepsStaticOrderFirst(t *testing.T) {
	static := []types.ModelProfile{{Name: "static-a"}, {Name: "static-b"}}
	dynamic := []types.ModelProfile{{Name: "dynamic-c"}, {Name: "dynamic-a"}}

	merged, report := MergeProfiles(static, dynamic)
	if len(merged) != 4 {
		t.Fatalf("merged = %d", len(merged))
	}
	// models.json without a "model" field selects models[0], so static order
	// must survive the merge.
	if merged[0].Name != "static-a" || merged[1].Name != "static-b" {
		t.Fatalf("static order changed: %q, %q", merged[0].Name, merged[1].Name)
	}
	if merged[2].Name != "dynamic-a" || merged[3].Name != "dynamic-c" {
		t.Fatalf("discovered order is not deterministic: %q, %q", merged[2].Name, merged[3].Name)
	}
	if report.Static != 2 || report.Dynamic != 2 {
		t.Fatalf("report counts = %+v", report)
	}
}

func TestMergeProfilesStaticEntryPinsDiscoveredOne(t *testing.T) {
	static := []types.ModelProfile{{
		Name:            "gw/model-a",
		MaxOutputTokens: 128000,
		Fallback:        []string{"static-backup"},
	}}
	dynamic := []types.ModelProfile{{
		Name:             "gw/model-a",
		ID:               "model-a",
		Protocol:         "openai_chat",
		BaseURL:          "https://api.example.com/v1",
		MaxInputTokens:   200000,
		MaxOutputTokens:  32000,
		SupportsToolCall: boolPtr(true),
	}}

	merged, report := MergeProfiles(static, dynamic)
	if len(merged) != 1 {
		t.Fatalf("merged = %d", len(merged))
	}
	pinned := merged[0]
	if pinned.MaxOutputTokens != 128000 {
		t.Fatalf("the static value must win: %d", pinned.MaxOutputTokens)
	}
	if pinned.MaxInputTokens != 200000 || pinned.BaseURL != "https://api.example.com/v1" || pinned.SupportsToolCall == nil {
		t.Fatalf("fields the static entry left empty must come from the catalog: %+v", pinned)
	}
	if len(pinned.Fallback) != 1 {
		t.Fatalf("fallback chain lost: %+v", pinned.Fallback)
	}
	if len(report.Overridden) != 1 || report.Overridden[0] != "gw/model-a" {
		t.Fatalf("override not reported: %+v", report.Overridden)
	}
}

func TestMergeProfilesExplicitFalseFromCatalogSurvivesEmptyStaticField(t *testing.T) {
	static := []types.ModelProfile{{Name: "model-a"}}
	dynamic := []types.ModelProfile{{Name: "model-a", SupportsToolCall: boolPtr(false)}}

	merged, _ := MergeProfiles(static, dynamic)
	if merged[0].SupportsToolCall == nil || *merged[0].SupportsToolCall {
		t.Fatalf("an explicit false from the catalog must not be treated as unset: %+v", merged[0].SupportsToolCall)
	}
}

func TestMergeProfilesDropsDuplicateStaticNames(t *testing.T) {
	static := []types.ModelProfile{{Name: "dup", MaxInputTokens: 1000}, {Name: "dup", MaxInputTokens: 2000}}

	merged, report := MergeProfiles(static, nil)
	if len(merged) != 1 {
		t.Fatalf("merged = %d", len(merged))
	}
	if merged[0].MaxInputTokens != 1000 {
		t.Fatalf("the first definition must win: %d", merged[0].MaxInputTokens)
	}
	if len(report.Dropped) != 1 {
		t.Fatalf("duplicate not reported: %+v", report.Dropped)
	}
}

func TestMergeProfilesFallsBackToIDWhenNameMissing(t *testing.T) {
	static := []types.ModelProfile{{ID: "wire-model"}}
	dynamic := []types.ModelProfile{{ID: "discovered-model"}}

	merged, _ := MergeProfiles(static, dynamic)
	if len(merged) != 2 {
		t.Fatalf("merged = %d", len(merged))
	}
	if merged[0].Name != "wire-model" || merged[1].Name != "discovered-model" {
		t.Fatalf("names = %q, %q", merged[0].Name, merged[1].Name)
	}
}

func TestDiscoveryCacheRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models-cache.json")
	cache := OpenDiscoveryCache(path)

	models := []DiscoveredModel{{ID: "model-a", InputTokens: 100000, ToolCall: boolPtr(true)}}
	if err := cache.Store("gw", "https://api.example.com/v1", "https://api.example.com/v1/models", models); err != nil {
		t.Fatalf("Store: %v", err)
	}

	reopened := OpenDiscoveryCache(path)
	got, _, ok := reopened.Lookup("gw", "https://api.example.com/v1", "https://api.example.com/v1/models")
	if !ok || len(got) != 1 || got[0].ID != "model-a" {
		t.Fatalf("lookup = %+v, ok=%v", got, ok)
	}
}

func TestDiscoveryCacheInvalidatedByEndpointChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models-cache.json")
	cache := OpenDiscoveryCache(path)
	if err := cache.Store("gw", "https://api.example.com/v1", "https://api.example.com/v1/models", []DiscoveredModel{{ID: "model-a"}}); err != nil {
		t.Fatalf("Store: %v", err)
	}

	if _, _, ok := cache.Lookup("gw", "https://other.example.com/v1", "https://other.example.com/v1/models"); ok {
		t.Fatal("a repointed provider must not keep the previous catalog")
	}
}

func TestDiscoveryCacheIgnoresCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models-cache.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}

	cache := OpenDiscoveryCache(path)
	if _, _, ok := cache.Lookup("gw", "https://api.example.com/v1", "https://api.example.com/v1/models"); ok {
		t.Fatal("a corrupt cache must be ignored, not trusted")
	}
	// The cache is an optimisation: a corrupt file must not stop the next write.
	if err := cache.Store("gw", "https://api.example.com/v1", "https://api.example.com/v1/models", []DiscoveredModel{{ID: "model-a"}}); err != nil {
		t.Fatalf("Store after corrupt read: %v", err)
	}
}

func TestDiscoveryCacheNeverStoresCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models-cache.json")
	cache := OpenDiscoveryCache(path)
	if err := cache.Store("gw", "https://api.example.com/v1", "https://api.example.com/v1/models",
		[]DiscoveredModel{{ID: "model-a", InputTokens: 1000}}); err != nil {
		t.Fatalf("Store: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if strings.Contains(string(data), "api_key") {
		t.Fatalf("cache must not carry credentials: %s", data)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("cache is not valid JSON: %v", err)
	}
}
