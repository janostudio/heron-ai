package model

import (
	"net/http"
	"sort"
	"strings"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// Placeholders a configured header value may use. They exist so a header that
// needs request-specific data — a per-conversation routing id, the key, the model
// name — can be expressed in configuration instead of an adapter.
const (
	placeholderSession = "{{session_id}}"
	placeholderAPIKey  = "{{api_key}}"
	placeholderModel   = "{{model}}"
)

// applyProfileHeaders writes the headers a profile (or its provider template)
// declared.
//
// The adapters set what the protocol requires and know nothing about the rest:
// which gateways want a routing session, a referer or a tenant id changes faster
// than this file does, and every one of them used to need a code change. Sorted so
// two runs produce the same request.
func applyProfileHeaders(req *http.Request, profile types.ModelProfile, apiKey, modelName, sessionID string) {
	if req == nil || len(profile.Headers) == 0 {
		return
	}
	keys := make([]string, 0, len(profile.Headers))
	for name := range profile.Headers {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		if strings.TrimSpace(name) == "" {
			continue
		}
		value := profile.Headers[name]
		// A session template with no session would write an empty header over the
		// routing id the adapter already set, and a gateway that requires the
		// header reads that as missing. Keep the adapter's value instead.
		if sessionID == "" && strings.Contains(value, placeholderSession) {
			continue
		}
		value = strings.ReplaceAll(value, placeholderSession, sessionID)
		value = strings.ReplaceAll(value, placeholderAPIKey, apiKey)
		value = strings.ReplaceAll(value, placeholderModel, modelName)
		req.Header.Set(name, value)
	}
}
