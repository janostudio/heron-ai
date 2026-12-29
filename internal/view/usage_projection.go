package view

import (
	"encoding/json"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// projectUsagePayload copies a model response payload with its usage replaced
// by the same fields plus cache_reported and cache_hit_rate from
// TokenUsage.CacheHitRate, so every client of the web UI reads the cache state
// Go computed instead of deriving its own rule from the counters.
//
// The input payload is never mutated: it may belong to a shared event.
func projectUsagePayload(payload map[string]any) map[string]any {
	if payload == nil {
		return payload
	}
	raw, ok := payload["usage"]
	if !ok || raw == nil {
		return payload
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return payload
	}
	var usage types.TokenUsage
	if err := json.Unmarshal(encoded, &usage); err != nil {
		return payload
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil || fields == nil {
		fields = map[string]any{}
	}
	rate, reported := usage.CacheHitRate()
	projected := make(map[string]any, len(fields)+2)
	for key, value := range fields {
		projected[key] = value
	}
	projected["cache_reported"] = reported
	projected["cache_hit_rate"] = rate
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		out[key] = value
	}
	out["usage"] = projected
	return out
}

// withProjectedUsage returns the event with a projected usage payload, and the
// event unchanged when it carries no model response usage.
func withProjectedUsage(event storage.SessionEvent) storage.SessionEvent {
	if event.Type != types.EventAgentModelResponse || event.Payload == nil {
		return event
	}
	if _, ok := event.Payload["usage"]; !ok {
		return event
	}
	event.Payload = projectUsagePayload(event.Payload)
	return event
}
