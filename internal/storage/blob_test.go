package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func bigCheckpointEvent(sessionID string, seq int64, body string) SessionEvent {
	messages := []any{
		map[string]any{"role": "user", "content": body},
		map[string]any{"role": "assistant", "content": body + "-reply"},
	}
	return SessionEvent{
		EventHeader: types.EventHeader{
			Seq: seq, Type: types.EventAgentTurnCompleted, FlowSessionID: sessionID,
			FlowTurnID: "ft_1", CallTurnID: "tt_1:worker",
		},
		Payload: map[string]any{
			"call_result": map[string]any{
				"status": "completed",
				"reply":  "ok",
				"checkpoint": map[string]any{
					"id":            "ck_1",
					"status":        "waiting_input",
					"pending_input": map[string]any{"question": "q"},
					"messages":      messages,
				},
			},
		},
	}
}

// 56 turns writing the same large checkpoint collapse to one blob file and a
// directory far smaller than the inline form.
func TestBlobStoreDeduplicatesRepeatedCheckpoints(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := NewFileStore(root)
	writer := NewJSONLSessionWriter(store)
	const sessionID = "fs_blob_dedup"
	body := strings.Repeat("checkpoint-body-", 2000) // ~32KB per message

	dirBytes := func() int64 {
		var total int64
		_ = filepath.Walk(filepath.Join(root, ".agents", "data", "sessions", sessionID),
			func(_ string, info os.FileInfo, err error) error {
				if err == nil && info != nil && !info.IsDir() {
					total += info.Size()
				}
				return nil
			})
		return total
	}
	for i := 1; i <= 56; i++ {
		_, err := writer.Append(ctx, sessionID, LayerFlow, bigCheckpointEvent(sessionID, int64(i), body))
		require.NoError(t, err)
	}
	// One unique content => one blob file.
	blobsDir := filepath.Join(root, ".agents", "data", "sessions", sessionID, "blobs")
	blobFiles := 0
	_ = filepath.Walk(blobsDir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			blobFiles++
		}
		return nil
	})
	require.Equal(t, 1, blobFiles, "repeated checkpoint bodies are stored once")

	// The directory stays far below the inline form (56 copies of the body).
	inline := int64(56) * int64(2*len(body))
	require.Less(t, dirBytes(), inline/10, "deduplicated session is under 10% of the inline form")

	// The blob opens back byte-identical to the original messages JSON.
	blobStore := NewBlobStore(store)
	original, err := json.Marshal(bigCheckpointEvent(sessionID, 1, body).Payload["call_result"].(map[string]any)["checkpoint"].(map[string]any)["messages"])
	require.NoError(t, err)
	refs := 0
	_ = filepath.Walk(blobsDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() {
			base := strings.TrimSuffix(info.Name(), BlobSuffix)
			got, readErr := blobStore.ReadBlob(ctx, sessionID, "sha256:"+base)
			require.NoError(t, readErr)
			require.True(t, bytes.Equal(original, got), "blob body must round-trip byte for byte")
			refs++
		}
		return nil
	})
	require.Equal(t, 1, refs)

	// The replay carries the reference, not the messages body.
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 56)
	call := replay.Events[0].Payload["call_result"].(map[string]any)
	checkpoint := call["checkpoint"].(map[string]any)
	require.Contains(t, checkpoint, PayloadMarker)
	require.NotContains(t, checkpoint, "messages")
	require.Equal(t, "ck_1", checkpoint["id"])
	require.NotNil(t, checkpoint["pending_input"], "the small pending fields stay inline")
}

// A blob larger than MaxBlobBytes yields the cap error instead of being read
// into memory: the caller keeps the metadata.
func TestBlobStoreRefusesOversizedBody(t *testing.T) {
	ctx := context.Background()
	store := NewFileStore(t.TempDir())
	blobs := NewBlobStore(store)
	// Write an oversized blob directly (Put hashes the bytes; a 64MB+1 buffer is
	// fine in a test process).
	oversized := bytes.Repeat([]byte("x"), MaxBlobBytes+1)
	ref, err := blobs.Put(ctx, "fs_big_blob", oversized)
	require.NoError(t, err)
	_, err = blobs.ReadBlob(ctx, "fs_big_blob", ref.SHA)
	require.ErrorIs(t, err, ErrBlobTooLarge)
	// The reference is still intact metadata for the caller.
	require.True(t, strings.HasPrefix(ref.SHA, "sha256:"))
}

// The per-layer byte offset index reads exactly the rows the replay holds.
func TestLayerIndexReadMatchesReplay(t *testing.T) {
	ctx := context.Background()
	store := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(store)
	const sessionID = "fs_index_range"
	for i := 1; i <= 20; i++ {
		_, err := writer.Append(ctx, sessionID, LayerFlow, SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowSessionID: sessionID, FlowTurnID: "ft_1"},
			Payload:     map[string]any{"input": strings.Repeat("x", i*200)},
		})
		require.NoError(t, err)
	}
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 20)

	got, err := writer.ReadEventsRange(ctx, sessionID, LayerFlow, 5, 12)
	require.NoError(t, err)
	require.Len(t, got, 8)
	for i, event := range got {
		require.Equal(t, replay.Events[4+i].Seq, event.Seq)
		require.Equal(t, replay.Events[4+i].Payload["input"], event.Payload["input"])
	}
	require.Equal(t, replay.Events[4].Seq, got[0].Seq)
}

// A session without the v2 marker (an old session) keeps its inline payloads
// and no index file: its read path is byte-for-byte what it was.
func TestOldSessionStaysInlineWithoutIndex(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := NewFileStore(root)
	const sessionID = "fs_old_layout"
	path := filepath.Join(".agents", "data", "sessions", sessionID, "flow.jsonl")
	event := bigCheckpointEvent(sessionID, 1, strings.Repeat("y", 4000))
	line, err := json.Marshal(event)
	require.NoError(t, err)
	require.NoError(t, store.Write(path, append(line, '\n')))

	writer := NewJSONLSessionWriter(store)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 1)
	call := replay.Events[0].Payload["call_result"].(map[string]any)
	checkpoint := call["checkpoint"].(map[string]any)
	require.Contains(t, checkpoint, "messages", "an old session keeps its inline messages")
	require.NotContains(t, checkpoint, PayloadMarker)
	require.False(t, store.Exists(path+LayerIndexSuffix), "an old session is never rewritten")
}

// Resolving a payload turns the reference back into the messages body without
// touching the stored payload.
func TestResolveEventPayloadRestoresBlobBody(t *testing.T) {
	ctx := context.Background()
	store := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(store)
	const sessionID = "fs_resolve"
	_, err := writer.Append(ctx, sessionID, LayerFlow, bigCheckpointEvent(sessionID, 1, strings.Repeat("z", 4000)))
	require.NoError(t, err)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	stored := replay.Events[0].Payload
	resolved := resolveForTest(store, sessionID, stored)
	checkpoint := resolved["call_result"].(map[string]any)["checkpoint"].(map[string]any)
	require.Contains(t, checkpoint, "messages")
	require.Len(t, checkpoint["messages"], 2)
	// The stored payload is unchanged (the replay cache is shared).
	require.NotContains(t, stored["call_result"].(map[string]any)["checkpoint"].(map[string]any), "messages")
}

// resolveForTest resolves a payload with no page-level budget: the tests that
// only check the body round trip use this.
func resolveForTest(store FileStore, sessionID string, payload map[string]any) map[string]any {
	resolved, _ := ResolveEventPayload(context.Background(), store, sessionID, payload, nil)
	return resolved
}

// A page budget is shared across payloads: one body that fits expands, and the
// next one leaves its reference in place and reports the omitted path.
func TestResolveEventPayloadBudgetSpansPayloads(t *testing.T) {
	ctx := context.Background()
	store := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(store)
	const sessionID = "fs_resolve_budget"
	_, err := writer.Append(ctx, sessionID, LayerFlow, bigCheckpointEvent(sessionID, 1, strings.Repeat("b", 4000)))
	require.NoError(t, err)
	_, err = writer.Append(ctx, sessionID, LayerFlow, bigCheckpointEvent(sessionID, 2, strings.Repeat("c", 4000)))
	require.NoError(t, err)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 2)

	field := replay.Events[0].Payload["call_result"].(map[string]any)["checkpoint"].(map[string]any)
	size, ok := payloadByteCount(field["messages_bytes"])
	require.True(t, ok, "externalised checkpoint carries its byte count")
	budget := NewBlobBudget(size)

	first, omittedFirst := ResolveEventPayload(ctx, store, sessionID, replay.Events[0].Payload, budget)
	require.Empty(t, omittedFirst)
	require.Contains(t, first["call_result"].(map[string]any)["checkpoint"].(map[string]any), "messages")

	second, omittedSecond := ResolveEventPayload(ctx, store, sessionID, replay.Events[1].Payload, budget)
	require.Equal(t, []string{"call_result.checkpoint.messages"}, omittedSecond)
	require.NotContains(t, second["call_result"].(map[string]any)["checkpoint"].(map[string]any), "messages",
		"a body that does not fit the remaining budget stays a reference")

	// A tiny budget refuses even the first body.
	tiny, omittedTiny := ResolveEventPayload(ctx, store, sessionID, replay.Events[0].Payload, NewBlobBudget(16))
	require.Equal(t, []string{"call_result.checkpoint.messages"}, omittedTiny)
	require.NotContains(t, tiny["call_result"].(map[string]any)["checkpoint"].(map[string]any), "messages")
}
