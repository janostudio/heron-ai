package model

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// discoveryCacheVersion isolates an incompatible on-disk layout. A file written
// by another version is ignored rather than migrated: the cache is an
// optimisation, so dropping it costs one request and nothing else.
// Version 2 added type and api_family to each entry. A version-1 file carries
// neither, so every entry would look like an untyped chat model and the filters
// that depend on the type would silently stop working — ignoring the old file and
// paying one catalog request is the correct outcome.
const discoveryCacheVersion = 2

// DiscoveryCache stores the last catalog each provider returned.
//
// It holds DiscoveredModel entries, never ModelProfile ones: a profile carries
// api_key, and a cache file in the workspace would then be a second place the
// credential leaks to. Filters and defaults are re-applied to the cached
// catalog on every start, so editing them does not require a cache miss.
type DiscoveryCache struct {
	path string

	mu     sync.Mutex
	file   discoveryCacheFile
	loaded bool
}

type discoveryCacheFile struct {
	Version   int                            `json:"version"`
	Providers map[string]discoveryCacheEntry `json:"providers,omitempty"`
}

type discoveryCacheEntry struct {
	FetchedAt time.Time         `json:"fetched_at"`
	BaseURL   string            `json:"base_url,omitempty"`
	ModelsURL string            `json:"models_url,omitempty"`
	Models    []DiscoveredModel `json:"models,omitempty"`
}

// OpenDiscoveryCache returns a cache backed by path. A nil cache is valid and
// simply never hits.
func OpenDiscoveryCache(path string) *DiscoveryCache {
	return &DiscoveryCache{
		path: path,
		file: discoveryCacheFile{Version: discoveryCacheVersion, Providers: map[string]discoveryCacheEntry{}},
	}
}

// Lookup returns the cached catalog for one provider.
//
// The endpoint check is not defensive noise: a deployment that repoints a
// provider must not keep running the previous provider's model list, because
// the model names would still resolve and fail only at request time.
func (c *DiscoveryCache) Lookup(provider, baseURL, modelsURL string) ([]DiscoveredModel, time.Time, bool) {
	if c == nil || c.path == "" {
		return nil, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLoaded()

	entry, ok := c.file.Providers[provider]
	if !ok || len(entry.Models) == 0 {
		return nil, time.Time{}, false
	}
	if entry.BaseURL != baseURL || entry.ModelsURL != modelsURL {
		return nil, time.Time{}, false
	}
	return entry.Models, entry.FetchedAt, true
}

// Store records one provider's catalog and persists the file.
func (c *DiscoveryCache) Store(provider, baseURL, modelsURL string, models []DiscoveredModel) error {
	if c == nil || c.path == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLoaded()

	if c.file.Providers == nil {
		c.file.Providers = map[string]discoveryCacheEntry{}
	}
	c.file.Version = discoveryCacheVersion
	c.file.Providers[provider] = discoveryCacheEntry{
		FetchedAt: time.Now(),
		BaseURL:   baseURL,
		ModelsURL: modelsURL,
		Models:    models,
	}
	return c.saveLocked()
}

func (c *DiscoveryCache) ensureLoaded() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.file.Providers == nil {
		c.file.Providers = map[string]discoveryCacheEntry{}
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		// A missing cache is the normal first-run state. Any other read error
		// has the same consequence — no cache — and must not stop startup.
		return
	}
	var file discoveryCacheFile
	if err := json.Unmarshal(data, &file); err != nil || file.Version != discoveryCacheVersion {
		return
	}
	if file.Providers == nil {
		file.Providers = map[string]discoveryCacheEntry{}
	}
	c.file = file
}

// saveLocked writes the cache through a temporary file so a crash mid-write
// leaves the previous catalog readable instead of a truncated JSON document.
func (c *DiscoveryCache) saveLocked() error {
	data, err := json.MarshalIndent(c.file, "", "  ")
	if err != nil {
		return fmt.Errorf("encode model catalog cache: %w", err)
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create model catalog cache dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".models-cache-*.json")
	if err != nil {
		return fmt.Errorf("create model catalog cache file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write model catalog cache: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close model catalog cache: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return fmt.Errorf("chmod model catalog cache: %w", err)
	}
	if err := os.Rename(tmpName, c.path); err != nil {
		return fmt.Errorf("replace model catalog cache: %w", err)
	}
	return nil
}
