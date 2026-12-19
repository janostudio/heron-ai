package storage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/pkg/types"
)

// A workspace reader needs the events of every session on one channel, each
// paired with the session it was written to; the per-session channel cannot
// answer "what changed anywhere".
func TestJSONLSessionWriterBroadcastsEverySession(t *testing.T) {
	store := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	feed, err := writer.SubscribeAll(ctx)
	require.NoError(t, err)

	_, err = writer.Append(context.Background(), "fs_one", LayerFlow, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated},
	})
	require.NoError(t, err)
	_, err = writer.Append(context.Background(), "fs_two", LayerTeam, SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventTeamTurnStarted},
	})
	require.NoError(t, err)

	seen := map[string]string{}
	for len(seen) < 2 {
		select {
		case envelope := <-feed:
			seen[envelope.SessionID] = envelope.Event.Type
		case <-time.After(2 * time.Second):
			t.Fatalf("feed delivered %v, want both sessions", seen)
		}
	}
	require.Equal(t, types.EventFlowSessionCreated, seen["fs_one"])
	require.Equal(t, types.EventTeamTurnStarted, seen["fs_two"])

	// A change with no event behind it (the archive marker) still reaches
	// workspace readers, marked so they know to recompute the row from disk.
	writer.NotifySessionChanged("fs_one")
	select {
	case envelope := <-feed:
		require.True(t, envelope.Changed)
		require.Equal(t, "fs_one", envelope.SessionID)
	case <-time.After(2 * time.Second):
		t.Fatal("feed did not deliver the change notification")
	}
}

// Closing the subscriber's context releases it: a page that closes its tab must
// not leave a channel behind that the next append keeps filling.
func TestJSONLSessionWriterDropsFeedSubscriberOnCancel(t *testing.T) {
	store := NewFileStore(t.TempDir())
	writer := NewJSONLSessionWriter(store)
	ctx, cancel := context.WithCancel(context.Background())

	feed, err := writer.SubscribeAll(ctx)
	require.NoError(t, err)
	cancel()

	deadline := time.After(2 * time.Second)
	for {
		writer.mu.Lock()
		open := len(writer.allSubs)
		writer.mu.Unlock()
		if open == 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("cancelled subscriber was not removed")
		case <-time.After(5 * time.Millisecond):
		}
	}
	_, ok := <-feed
	require.False(t, ok, "the channel of a cancelled subscriber is closed")
}
