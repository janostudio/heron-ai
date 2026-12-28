package storage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Archiving packs the jsonl layers but leaves the blob directory as it is:
// blobs are already gzip-compressed and content addressed, and the archived
// conversation still has to open them. Deleting the session directory removes
// them with the rest of the tree.
func TestArchiveKeepsBlobsAndDirectoryDeleteRemovesThem(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := NewFileStore(root)
	writer := NewJSONLSessionWriter(store)
	const sessionID = "fs_blob_archive"
	event := bigCheckpointEvent(sessionID, 1, strings.Repeat("x", 4000))
	_, err := writer.Append(ctx, sessionID, LayerFlow, event)
	require.NoError(t, err)

	blobsDir := filepath.Join(root, ".agents", "data", "sessions", sessionID, "blobs")
	entries, err := os.ReadDir(blobsDir)
	require.NoError(t, err)
	require.NotEmpty(t, entries, "the checkpoint body was externalised")

	// Archive the flow layer the way setSessionArchived does.
	flowPath := ".agents/data/sessions/" + sessionID + "/flow.jsonl"
	require.NoError(t, PackLayer(store, flowPath))
	require.True(t, store.Exists(flowPath+PackedSuffix))

	// The blob is still there and still readable.
	require.DirExists(t, blobsDir)
	replay, err := writer.Replay(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 1)
	checkpoint := replay.Events[0].Payload["call_result"].(map[string]any)["checkpoint"].(map[string]any)
	ref, ok := checkpoint[PayloadMarker].(string)
	require.True(t, ok)
	resolved := ResolveEventPayload(store, sessionID, replay.Events[0].Payload)
	restored := resolved["call_result"].(map[string]any)["checkpoint"].(map[string]any)
	require.Contains(t, restored, "messages", "an archived session still opens its blob")

	// Deleting the session directory removes the blobs with it.
	require.NoError(t, RemoveSessionDirectory(store, sessionID))
	require.NoDirExists(t, blobsDir)
	require.NotEmpty(t, ref)
}

// A blob reference that no longer resolves (a deleted blob) degrades to the
// metadata: the summary payload is still valid and readable.
func TestMissingBlobLeavesTheReferenceInPlace(t *testing.T) {
	store := NewFileStore(t.TempDir())
	payload := map[string]any{
		"call_result": map[string]any{
			"status": "completed",
			"checkpoint": map[string]any{
				"id":             "ck_1",
				PayloadMarker:    "sha256:" + "0000000000000000000000000000000000000000000000000000000000000000",
				"messages_count": 2,
				"messages_bytes": 100,
			},
		},
	}
	resolved := ResolveEventPayload(store, "fs_missing_blob", payload)
	checkpoint := resolved["call_result"].(map[string]any)["checkpoint"].(map[string]any)
	require.NotContains(t, checkpoint, "messages")
	require.Equal(t, "ck_1", checkpoint["id"])
	require.Equal(t, 2, checkpoint["messages_count"])

	// A payload with no blob reference is returned unchanged.
	plain := map[string]any{"reply": "ok"}
	require.Equal(t, plain, ResolveEventPayload(store, "fs_x", plain))
}
