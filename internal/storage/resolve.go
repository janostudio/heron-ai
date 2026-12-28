package storage

import (
	"context"
	"encoding/json"
	"math"
)

// BlobBudget bounds how many decompressed bytes one response may expand across
// blobs. A nil budget means no page-level cap (the per-blob limit still holds).
type BlobBudget struct {
	remaining int64
}

// NewBlobBudget returns a budget of limit decompressed bytes.
func NewBlobBudget(limit int64) *BlobBudget {
	if limit < 0 {
		limit = 0
	}
	return &BlobBudget{remaining: limit}
}

// take reserves n bytes when they fit and reports whether it did.
func (b *BlobBudget) take(n int64) bool {
	if b == nil {
		return true
	}
	if n < 0 || n > b.remaining {
		return false
	}
	b.remaining -= n
	return true
}

// refund returns bytes reserved by take when the decode did not complete.
func (b *BlobBudget) refund(n int64) {
	if b == nil {
		return
	}
	b.remaining += n
}

// payloadByteCount reads a payload's recorded body size, which is the
// decompressed JSON byte length replaceMessages stored beside the reference.
func payloadByteCount(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 || math.Trunc(typed) != typed {
			return 0, false
		}
		return int64(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

// ResolveEventPayload returns a copy of payload with every blob reference
// replaced by its body (checkpoint messages and message lists). It is the
// read-side counterpart of externalizeEventPayload, used where the caller asked
// for the payload body (fields=full or fields=blob). The original payload is
// not modified: the replay cache holds it for other readers.
//
// The returned paths name the bodies left as references (the page budget ran
// out or the blob could not be read); a missing body must not take the whole
// page down. A nil budget leaves the per-blob limit as the only cap.
func ResolveEventPayload(
	ctx context.Context,
	fs FileStore,
	sessionID string,
	payload map[string]any,
	budget *BlobBudget,
) (map[string]any, []string) {
	if fs == nil || payload == nil {
		return payload, nil
	}
	blobs := NewBlobStore(fs)
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		out[key] = value
	}
	var omitted []string
	for _, key := range []string{"call_result", "team_result"} {
		container, ok := payload[key].(map[string]any)
		if !ok {
			continue
		}
		resolved, paths := resolveContainer(ctx, blobs, sessionID, container, key, budget)
		out[key] = resolved
		omitted = append(omitted, paths...)
	}
	return out, omitted
}

func resolveContainer(
	ctx context.Context,
	blobs *BlobStore,
	sessionID string,
	container map[string]any,
	prefix string,
	budget *BlobBudget,
) (map[string]any, []string) {
	out := make(map[string]any, len(container))
	for key, value := range container {
		out[key] = value
	}
	var omitted []string
	if checkpoint, ok := container["checkpoint"].(map[string]any); ok {
		resolved, paths := resolveCheckpoint(ctx, blobs, sessionID, checkpoint, prefix+".checkpoint.messages", budget)
		out["checkpoint"] = resolved
		omitted = append(omitted, paths...)
	}
	if ref, ok := container[PayloadMarker].(string); ok && ref != "" {
		if _, has := container["messages"]; !has {
			// DecodeBlob streams the body through json.Decoder: the resolved
			// page never buffers the multi-megabyte messages JSON whole.
			if messages, ok := decodeBlobBody(ctx, blobs, sessionID, ref, container["messages_bytes"], budget); ok {
				out["messages"] = messages
			} else {
				omitted = append(omitted, prefix+".messages")
			}
		}
	}
	if calls, ok := container["call_results"].(map[string]any); ok {
		resolved := make(map[string]any, len(calls))
		for id, raw := range calls {
			if call, ok := raw.(map[string]any); ok {
				next, paths := resolveContainer(ctx, blobs, sessionID, call, prefix+".call_results."+id, budget)
				resolved[id] = next
				omitted = append(omitted, paths...)
				continue
			}
			resolved[id] = raw
		}
		out["call_results"] = resolved
	}
	return out, omitted
}

func resolveCheckpoint(
	ctx context.Context,
	blobs *BlobStore,
	sessionID string,
	checkpoint map[string]any,
	path string,
	budget *BlobBudget,
) (map[string]any, []string) {
	ref, ok := checkpoint[PayloadMarker].(string)
	if !ok || ref == "" {
		return checkpoint, nil
	}
	if _, has := checkpoint["messages"]; has {
		return checkpoint, nil
	}
	messages, ok := decodeBlobBody(ctx, blobs, sessionID, ref, checkpoint["messages_bytes"], budget)
	if !ok {
		return checkpoint, []string{path}
	}
	out := make(map[string]any, len(checkpoint)+1)
	for key, value := range checkpoint {
		out[key] = value
	}
	out["messages"] = messages
	return out, nil
}

// decodeBlobBody reserves the body's recorded size from the page budget before
// streaming it out, so one request cannot expand several blobs past the cap.
func decodeBlobBody(
	ctx context.Context,
	blobs *BlobStore,
	sessionID string,
	ref string,
	sizeValue any,
	budget *BlobBudget,
) (any, bool) {
	if err := contextErr(ctx); err != nil {
		return nil, false
	}
	size, known := payloadByteCount(sizeValue)
	if budget != nil {
		if !known || !budget.take(size) {
			return nil, false
		}
	}
	var messages []any
	if err := blobs.DecodeBlob(ctx, sessionID, ref, &messages); err != nil {
		if known {
			budget.refund(size)
		}
		return nil, false
	}
	return messages, true
}
