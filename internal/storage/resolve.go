package storage

import (
	"context"
)

// ResolveEventPayload returns a copy of payload with every blob reference
// replaced by its body (checkpoint messages and message lists). It is the
// read-side counterpart of externalizeEventPayload, used where the caller asked
// for the payload body (fields=full or fields=blob). The original payload is
// not modified: the replay cache holds it for other readers.
//
// A blob that cannot be read is left as the reference: a missing body must not
// take the whole page down.
func ResolveEventPayload(fs FileStore, sessionID string, payload map[string]any) map[string]any {
	if fs == nil || payload == nil {
		return payload
	}
	blobs := NewBlobStore(fs)
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		out[key] = value
	}
	for _, key := range []string{"call_result", "team_result"} {
		container, ok := payload[key].(map[string]any)
		if !ok {
			continue
		}
		resolved := resolveContainer(blobs, sessionID, container)
		out[key] = resolved
	}
	return out
}

func resolveContainer(blobs *BlobStore, sessionID string, container map[string]any) map[string]any {
	out := make(map[string]any, len(container))
	for key, value := range container {
		out[key] = value
	}
	if checkpoint, ok := container["checkpoint"].(map[string]any); ok {
		out["checkpoint"] = resolveCheckpoint(blobs, sessionID, checkpoint)
	}
	if ref, ok := container[PayloadMarker].(string); ok && ref != "" {
		if _, has := container["messages"]; !has {
			// DecodeBlob streams the body through json.Decoder: the resolved
			// page never buffers the multi-megabyte messages JSON whole.
			var messages []any
			if err := blobs.DecodeBlob(context.Background(), sessionID, ref, &messages); err == nil {
				out["messages"] = messages
			}
		}
	}
	if calls, ok := container["call_results"].(map[string]any); ok {
		resolved := make(map[string]any, len(calls))
		for id, raw := range calls {
			if call, ok := raw.(map[string]any); ok {
				resolved[id] = resolveContainer(blobs, sessionID, call)
				continue
			}
			resolved[id] = raw
		}
		out["call_results"] = resolved
	}
	return out
}

func resolveCheckpoint(blobs *BlobStore, sessionID string, checkpoint map[string]any) map[string]any {
	ref, ok := checkpoint[PayloadMarker].(string)
	if !ok || ref == "" {
		return checkpoint
	}
	if _, has := checkpoint["messages"]; has {
		return checkpoint
	}
	var messages []any
	if err := blobs.DecodeBlob(context.Background(), sessionID, ref, &messages); err != nil {
		return checkpoint
	}
	out := make(map[string]any, len(checkpoint)+1)
	for key, value := range checkpoint {
		out[key] = value
	}
	out["messages"] = messages
	return out
}
