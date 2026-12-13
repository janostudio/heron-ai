package storage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

func packedSession(t *testing.T) (*JSONLSessionWriter, string) {
	t.Helper()
	writer := NewJSONLSessionWriter(NewFileStore(t.TempDir()))
	sessionID := "fs_pack"
	for i, input := range []string{"第一问", "第二问"} {
		_, err := writer.Append(context.Background(), sessionID, LayerFlow, SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
			Payload:     map[string]any{"input": input, "n": i},
		})
		require.NoError(t, err)
	}
	return writer, sessionID
}

func TestPackLayerKeepsTheConversationReadable(t *testing.T) {
	writer, sessionID := packedSession(t)
	path := ".agents/data/sessions/" + sessionID + "/flow.jsonl"

	before, err := writer.Replay(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, before.Events, 2)

	require.NoError(t, PackLayer(writer.fileStore, path))
	assert.False(t, writer.fileStore.Exists(path), "the plain log is gone")
	assert.True(t, writer.fileStore.Exists(path+PackedSuffix), "the packed one is there")

	// A fresh writer is the case that matters: nothing in memory knows the log
	// was compressed.
	fresh := NewJSONLSessionWriter(writer.fileStore)
	after, err := fresh.Replay(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, after.Events, 2)
	assert.Equal(t, before.Events[0].Seq, after.Events[0].Seq)
	assert.Equal(t, before.Events[1].Seq, after.Events[1].Seq)
}

func TestAppendExpandsAPackedLogFirst(t *testing.T) {
	writer, sessionID := packedSession(t)
	path := ".agents/data/sessions/" + sessionID + "/flow.jsonl"
	require.NoError(t, PackLayer(writer.fileStore, path))

	// A packed conversation is archived, not finished: appending to it must not
	// start a second file and strand the history behind the compressed one.
	fresh := NewJSONLSessionWriter(writer.fileStore)
	_, err := fresh.Append(context.Background(), sessionID, LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: sessionID},
		Payload:     map[string]any{"input": "第三问"},
	})
	require.NoError(t, err)

	assert.True(t, writer.fileStore.Exists(path), "the log is expanded again")
	assert.False(t, writer.fileStore.Exists(path+PackedSuffix), "and the packed copy is gone")

	replay, err := NewJSONLSessionWriter(writer.fileStore).Replay(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, replay.Events, 3, "the earlier events survive the append")
}

func TestUnpackLayerRestoresTheOriginalLog(t *testing.T) {
	writer, sessionID := packedSession(t)
	path := ".agents/data/sessions/" + sessionID + "/flow.jsonl"
	original, err := writer.fileStore.Read(path)
	require.NoError(t, err)

	require.NoError(t, PackLayer(writer.fileStore, path))
	require.NoError(t, UnpackLayer(writer.fileStore, path))

	restored, err := writer.fileStore.Read(path)
	require.NoError(t, err)
	assert.Equal(t, original, restored)
	assert.False(t, writer.fileStore.Exists(path+PackedSuffix))
}

func TestPackLayerLeavesAMissingLogAlone(t *testing.T) {
	writer := NewJSONLSessionWriter(NewFileStore(t.TempDir()))
	assert.NoError(t, PackLayer(writer.fileStore, ".agents/data/sessions/fs_missing/flow.jsonl"))
}
