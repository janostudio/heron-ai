package storage

import (
	"context"
	"encoding/json"
	"fmt"
)

// FormatMarker is the file inside a session directory that marks the v2 layout
// (blob references + byte offset indexes). A session without it keeps the old
// inline layout: it is only read, never migrated or rewritten (D-1).
const FormatMarker = "format"

// FormatV2 is the marker content of a session written with externally stored
// payload bodies.
const FormatV2 = "v2"

// IsV2Session reports whether a session directory carries the v2 marker.
func IsV2Session(fs FileStore, sessionID string) bool {
	if fs == nil {
		return false
	}
	base, err := SessionDirectory(sessionID)
	if err != nil {
		return false
	}
	data, err := fs.Read(base + "/" + FormatMarker)
	if err != nil {
		return false
	}
	return string(data) == FormatV2+"\n" || string(data) == FormatV2
}

// ensureV2Format marks a session as v2 when it is written to for the first
// time. A session that already has events but no marker is an old one: it
// stays old, so the same session can never be half new and half old.
func ensureV2Format(fs FileStore, sessionID string) (bool, error) {
	if fs == nil {
		return false, nil
	}
	base, err := SessionDirectory(sessionID)
	if err != nil {
		return false, err
	}
	if fs.Exists(base + "/" + FormatMarker) {
		return IsV2Session(fs, sessionID), nil
	}
	// Any existing layer file means the session predates the marker: keep it old.
	for _, name := range []string{"flow.jsonl", "team.jsonl", "agent.jsonl"} {
		if fs.Exists(base+"/"+name) || fs.Exists(base+"/"+name+PackedSuffix) {
			return false, nil
		}
	}
	if err := fs.Write(base+"/"+FormatMarker, []byte(FormatV2+"\n")); err != nil {
		return false, err
	}
	return true, nil
}

// externalizeEventPayload replaces large inline message lists inside an event
// payload with a blob reference. It returns true when something was moved.
//
// Only the bodies that dominate the log are moved: the checkpoint messages of
// call and team results. Everything else stays inline, so a reader of the
// event still sees the same fields either way.
func externalizeEventPayload(ctx context.Context, store *BlobStore, sessionID string, payload map[string]any) (bool, error) {
	if payload == nil || store == nil {
		return false, nil
	}
	changed := false
	for _, key := range []string{"call_result", "team_result"} {
		container, ok := payload[key].(map[string]any)
		if !ok {
			continue
		}
		moved, err := externalizeContainer(ctx, store, sessionID, container)
		if err != nil {
			return changed, err
		}
		changed = changed || moved
	}
	return changed, nil
}

func externalizeContainer(ctx context.Context, store *BlobStore, sessionID string, container map[string]any) (bool, error) {
	changed := false
	if checkpoint, ok := container["checkpoint"].(map[string]any); ok {
		moved, err := externalizeMessages(ctx, store, sessionID, checkpoint)
		if err != nil {
			return changed, err
		}
		changed = changed || moved
	}
	if messages, ok := container["messages"].([]any); ok {
		moved, err := replaceMessages(ctx, store, sessionID, container, messages)
		if err != nil {
			return changed, err
		}
		changed = changed || moved
	}
	// team_result carries one CallResult per call under call_results.
	if calls, ok := container["call_results"].(map[string]any); ok {
		for _, raw := range calls {
			call, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			moved, err := externalizeContainer(ctx, store, sessionID, call)
			if err != nil {
				return changed, err
			}
			changed = changed || moved
		}
	}
	return changed, nil
}

// externalizeMessages moves a checkpoint's messages list into a blob.
func externalizeMessages(ctx context.Context, store *BlobStore, sessionID string, checkpoint map[string]any) (bool, error) {
	messages, ok := checkpoint["messages"].([]any)
	if !ok {
		return false, nil
	}
	return replaceMessages(ctx, store, sessionID, checkpoint, messages)
}

// replaceMessages writes the messages list as a blob and leaves the reference
// in its place. The write is not best-effort: a failure returns the error so
// the caller does not silently write the huge inline payload instead.
func replaceMessages(ctx context.Context, store *BlobStore, sessionID string, target map[string]any, messages []any) (bool, error) {
	if len(messages) == 0 {
		return false, nil
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return false, fmt.Errorf("marshal checkpoint messages: %w", err)
	}
	if len(encoded) < BlobThreshold {
		return false, nil
	}
	ref, err := store.Put(ctx, sessionID, encoded)
	if err != nil {
		return false, fmt.Errorf("store checkpoint messages: %w", err)
	}
	delete(target, "messages")
	target[PayloadMarker] = ref.SHA
	target["messages_count"] = len(messages)
	target["messages_bytes"] = len(encoded)
	return true, nil
}
