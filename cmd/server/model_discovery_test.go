package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// writeModelsConfig replaces the generated models.json so a test can control
// the provider registry, including the providers[] section.
func writeModelsConfig(t *testing.T, root, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, ".agents", "models.json"), []byte(body), 0o644))
}

// catalogServer serves a fixed /models catalog and counts requests, so tests can
// tell a cache hit from a fresh fetch.
func catalogServer(t *testing.T, requests *int) *httptest.Server {
	t.Helper()
	payload := `{"data":[
	  {"id":"model-a","limit":{"input":100000,"output":8000},
	   "capabilities":{"tools":{"supported":true},"reasoning":{"supported":true}}},
	  {"id":"no-tools","limit":{"input":100000},"capabilities":{"tools":{"supported":false}}}
	]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if requests != nil {
			*requests++
		}
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	return server
}

// TestBuildProviderDiscoversModelsWithoutStaticEntries covers the dynamic-only
// case: models[] is empty and every profile comes from the catalog.
func TestBuildProviderDiscoversModelsWithoutStaticEntries(t *testing.T) {
	server := catalogServer(t, nil)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gw/model-a",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models", "name_prefix": "gw/"}
	  }],
	  "models": []
	}`, server.URL, server.URL))
	withChdir(t, root)

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.NoError(t, err)
	require.Equal(t, "gw/model-a", provider.DefaultModel())

	profile, ok := provider.Profiles()["gw/model-a"]
	require.True(t, ok, "discovered model must be registered")
	require.Equal(t, 100000, profile.MaxInputTokens)
	require.Equal(t, 8000, profile.MaxOutputTokens)

	// The catalog entry that cannot call tools is dropped by default: an agent
	// backed by it would fail on its first tool call.
	_, ok = provider.Profiles()["gw/no-tools"]
	require.False(t, ok, "a model without tool support must not be registered by default")
}

// TestBuildProviderDiscoveredModelInheritsTemplateHeaders covers the inheritance
// the provider template is for: a header the whole provider needs reaches the
// models it discovered, not only the ones declared in models[].
func TestBuildProviderDiscoveredModelInheritsTemplateHeaders(t *testing.T) {
	server := catalogServer(t, nil)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gw/model-a",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "headers": {"x-opencode-session": "{{session_id}}"},
	    "discovery": {"enabled": true, "models_url": "%s/models", "name_prefix": "gw/"}
	  }],
	  "models": []
	}`, server.URL, server.URL))
	withChdir(t, root)

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.NoError(t, err)

	profile, ok := provider.Profiles()["gw/model-a"]
	require.True(t, ok, "discovered model must be registered")
	require.Equal(t, "{{session_id}}", profile.Headers["x-opencode-session"],
		"a discovered model inherits the template's headers")
}

// TestBuildProviderStaticEntryPinsDiscoveredModel covers the mixed case: the
// discovered model supplies what the static entry leaves out, and the static
// values win where both are set.
func TestBuildProviderStaticEntryPinsDiscoveredModel(t *testing.T) {
	server := catalogServer(t, nil)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gw/model-a",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models", "name_prefix": "gw/"}
	  }],
	  "models": [
	    {"name": "gw/model-a", "provider_ref": "gw", "maxOutputTokens": 128000, "fallback": ["gw/no-tools"]}
	  ]
	}`, server.URL, server.URL))
	withChdir(t, root)

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.NoError(t, err)

	profile, ok := provider.Profiles()["gw/model-a"]
	require.True(t, ok)
	require.Equal(t, 128000, profile.MaxOutputTokens, "the static value must win")
	require.Equal(t, 100000, profile.MaxInputTokens, "the catalog value must fill the gap")
	require.Equal(t, []string{"gw/no-tools"}, profile.Fallback)
}

// TestBuildProviderModelOverrideCanNameDiscoveredModel verifies --model resolves
// against the merged pool, not only against models.json entries.
func TestBuildProviderModelOverrideCanNameDiscoveredModel(t *testing.T) {
	server := catalogServer(t, nil)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gpt-4o",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models", "name_prefix": "gw/"}
	  }],
	  "models": [
	    {"name": "gpt-4o", "base_url": "https://api.example.com/v1", "api_key": "sk-static"}
	  ]
	}`, server.URL, server.URL))
	withChdir(t, root)

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "gw/model-a")
	require.NoError(t, err)
	require.Equal(t, "gw/model-a", provider.DefaultModel())
}

// TestBuildProviderDiscoveryFailPolicyStopsStartup covers on_error: fail, the
// setting that makes a broken catalog a startup error instead of a warning.
func TestBuildProviderDiscoveryFailPolicyStopsStartup(t *testing.T) {
	unreachable := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := unreachable.URL
	unreachable.Close()

	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gpt-4o",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models", "on_error": "fail", "cache_ttl_seconds": -1}
	  }],
	  "models": [
	    {"name": "gpt-4o", "base_url": "https://api.example.com/v1", "api_key": "sk-static"}
	  ]
	}`, deadURL, deadURL))
	withChdir(t, root)

	_, _, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "model discovery failed")
}

// TestBuildProviderDiscoveryStaticOnlyKeepsStaticModels is the default policy:
// an unreachable catalog must not stop the engine.
func TestBuildProviderDiscoveryStaticOnlyKeepsStaticModels(t *testing.T) {
	unreachable := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := unreachable.URL
	unreachable.Close()

	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gpt-4o",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models", "timeout_ms": 500, "cache_ttl_seconds": -1}
	  }],
	  "models": [
	    {"name": "gpt-4o", "base_url": "https://api.example.com/v1", "api_key": "sk-static"}
	  ]
	}`, deadURL, deadURL))
	withChdir(t, root)

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.NoError(t, err)
	require.Equal(t, "gpt-4o", provider.DefaultModel())
}

// TestBuildProviderDiscoverySwitchDisablesDiscovery covers HERON_MODEL_DISCOVERY,
// the operator switch for hosts that cannot reach the provider.
func TestBuildProviderDiscoverySwitchDisablesDiscovery(t *testing.T) {
	requests := 0
	server := catalogServer(t, &requests)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gpt-4o",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models"}
	  }],
	  "models": [
	    {"name": "gpt-4o", "base_url": "https://api.example.com/v1", "api_key": "sk-static"}
	  ]
	}`, server.URL, server.URL))
	withChdir(t, root)
	t.Setenv("HERON_MODEL_DISCOVERY", "off")

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.NoError(t, err)
	require.Equal(t, 0, requests, "the switch must prevent catalog requests")
	_, ok := provider.Profiles()["gw/model-a"]
	require.False(t, ok)
}

// TestResolveModelsSecondStartUsesCache verifies the catalog is not fetched again
// while the cache is fresh.
func TestResolveModelsSecondStartUsesCache(t *testing.T) {
	requests := 0
	server := catalogServer(t, &requests)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gw/model-a",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "test-key",
	    "discovery": {"enabled": true, "models_url": "%s/models", "name_prefix": "gw/"}
	  }],
	  "models": []
	}`, server.URL, server.URL))
	withChdir(t, root)

	_, _, err := resolveModels(context.Background(), "")
	require.NoError(t, err)
	require.Equal(t, 1, requests)

	models, reports, err := resolveModels(context.Background(), "")
	require.NoError(t, err)
	require.Equal(t, 1, requests, "a fresh cache must not re-request the catalog")
	require.Equal(t, "cache", reports[0].Source)
	require.NotEmpty(t, models.Models)
}

// TestResolveModelsRejectsEmptyPoolKeepsReasonInMessage verifies the failure
// explains why no model is available.
func TestResolveModelsRejectsEmptyPoolKeepsReasonInMessage(t *testing.T) {
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, `{"model": "", "models": []}`)
	withChdir(t, root)

	_, _, err := resolveModels(context.Background(), "")
	require.Error(t, err)
	require.Contains(t, err.Error(), "no models[] entries")
}

// TestResolveModelsRejectsUnknownProviderRef verifies a typo in provider_ref is
// an error rather than a silently unconfigured profile.
func TestResolveModelsRejectsUnknownProviderRef(t *testing.T) {
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, `{
	  "model": "gpt-4o",
	  "providers": [{"name": "gw", "base_url": "https://api.example.com/v1"}],
	  "models": [{"name": "gpt-4o", "provider_ref": "gq", "api_key": "k"}]
	}`)
	withChdir(t, root)

	_, _, err := resolveModels(context.Background(), "")
	require.Error(t, err)
	require.Contains(t, err.Error(), `unknown provider "gq"`)
}

// TestResolveModelsDiscoversProvidersConcurrently verifies provider catalogs are
// fetched in parallel. Serially, three unreachable providers would each pay
// their own timeout before the engine could start.
func TestResolveModelsDiscoversProvidersConcurrently(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":[{"id":"model-a","limit":{"input":100000}}]}`))
	}))
	defer slow.Close()

	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "a/model-a",
	  "providers": [
	    {"name":"a","base_url":"%s/a/v1","api_key":"k","discovery":{"enabled":true,"models_url":"%s/models","name_prefix":"a/"}},
	    {"name":"b","base_url":"%s/b/v1","api_key":"k","discovery":{"enabled":true,"models_url":"%s/models","name_prefix":"b/"}},
	    {"name":"c","base_url":"%s/c/v1","api_key":"k","discovery":{"enabled":true,"models_url":"%s/models","name_prefix":"c/"}}
	  ],
	  "models": []
	}`, slow.URL, slow.URL, slow.URL, slow.URL, slow.URL, slow.URL))
	withChdir(t, root)

	start := time.Now()
	models, reports, err := resolveModels(context.Background(), "")
	elapsed := time.Since(start)

	require.NoError(t, err)
	require.Len(t, models.Models, 3)
	require.Len(t, reports, 3)
	// Three 500ms catalogs: ~500ms in parallel, ~1500ms serially. The bound sits
	// between them with room for scheduling noise.
	require.Less(t, elapsed, 1100*time.Millisecond,
		"provider catalogs must be fetched concurrently, took %s", elapsed)
}

// TestBuildProviderMissingTemplateKeyDoesNotBorrowEnvKey covers the credential
// rule for a discovered model: a template whose ${VAR} is unset must leave the
// key empty, not silently send OPENAI_API_KEY to the template's host.
func TestBuildProviderMissingTemplateKeyDoesNotBorrowEnvKey(t *testing.T) {
	server := catalogServer(t, nil)
	root := setupMinimalProject(t)
	writeModelsConfig(t, root, fmt.Sprintf(`{
	  "model": "gpt-4o",
	  "providers": [{
	    "name": "gw",
	    "protocol": "openai_chat",
	    "base_url": "%s/v1",
	    "api_key": "${HERON_TEST_UNSET_KEY}",
	    "discovery": {"enabled": true, "models_url": "%s/models", "name_prefix": "gw/"}
	  }],
	  "models": [
	    {"name": "gpt-4o", "base_url": "https://api.example.com/v1", "api_key": "sk-static"}
	  ]
	}`, server.URL, server.URL))
	withChdir(t, root)
	t.Setenv("OPENAI_API_KEY", "sk-must-not-leak")
	require.NoError(t, os.Unsetenv("HERON_TEST_UNSET_KEY"))

	_, provider, err := buildProvider(context.Background(), ".agents/flows/default.yml", "")
	require.NoError(t, err)
	profile, ok := provider.Profiles()["gw/model-a"]
	require.True(t, ok)
	require.Empty(t, profile.APIKey, "an unset ${VAR} must not fall back to another provider's key")
}
