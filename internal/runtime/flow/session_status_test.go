package flow

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// SessionStatus must answer the exact same session row as Status for an
// ordinary session, and must fold interrupted executions the same way.
func TestSessionStatusMatchesStatus(t *testing.T) {
	ctx := context.Background()

	t.Run("idle session", func(t *testing.T) {
		writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
		rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
		writeFlowSession(t, rt, types.FlowSession{
			ID:        "fs-status",
			FlowID:    "test-flow",
			Status:    types.SessionIdle,
			CreatedAt: time.Now().UTC().Add(-time.Minute),
		})

		status, err := rt.Status(ctx, "fs-status")
		require.NoError(t, err)
		pure, err := rt.SessionStatus(ctx, "fs-status")
		require.NoError(t, err)
		require.Equal(t, status, pure, "the session row must match field for field")
	})

	t.Run("busy session", func(t *testing.T) {
		writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
		rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
		tasks := &memoryTaskStore{tasks: []types.ToolTask{{
			ID:            "task-status",
			FlowSessionID: "fs-busy",
			ToolName:      types.ToolNameTeamRun,
			Status:        types.ToolTaskRunning,
		}}}
		rt.SetTaskStore(tasks)
		writeFlowSession(t, rt, types.FlowSession{
			ID:        "fs-busy",
			FlowID:    "test-flow",
			Status:    types.SessionIdle,
			CreatedAt: time.Now().UTC().Add(-time.Minute),
		})

		status, err := rt.Status(ctx, "fs-busy")
		require.NoError(t, err)
		pure, err := rt.SessionStatus(ctx, "fs-busy")
		require.NoError(t, err)
		require.Equal(t, status, pure)
		require.Equal(t, types.SessionRunning, pure.Status)
	})

	t.Run("interrupted session", func(t *testing.T) {
		writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
		rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
		seedInterruptedTeamTurn(t, writer, "fs-interrupted", "dev", "tt_1")

		status, err := rt.Status(ctx, "fs-interrupted")
		require.NoError(t, err)
		pure, err := rt.SessionStatus(ctx, "fs-interrupted")
		require.NoError(t, err)
		require.Equal(t, status, pure, "the interrupted fold must match Status field for field")
		require.Equal(t, types.SessionInterrupted, pure.Status)
	})
}

// An earlier session payload that cannot decode is skipped; only the latest
// one decides the state. A damaged latest payload still fails the load.
func TestLoadSessionScansFromTail(t *testing.T) {
	ctx := context.Background()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)

	// Earlier entry is not a decodable session payload: it must not block.
	require.NoError(t, rt.appendSessionEvent(ctx, "fs-tail", storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated, FlowSessionID: "fs-tail"},
		Payload:     map[string]any{"session": "not-a-session"},
	}))
	require.NoError(t, rt.appendSessionEvent(ctx, "fs-tail", storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionUpdated, FlowSessionID: "fs-tail"},
		Payload: map[string]any{"session": types.FlowSession{
			ID: "fs-tail", FlowID: "test-flow", Status: types.SessionIdle,
			UpdatedAt: time.Now().UTC(),
		}},
	}))

	loaded, err := rt.loadSession(ctx, "fs-tail")
	require.NoError(t, err, "an earlier damaged session payload must not block the load")
	require.Equal(t, types.SessionIdle, loaded.Status, "the last session payload wins")

	// The latest session payload being undecodable still fails.
	require.NoError(t, rt.appendSessionEvent(ctx, "fs-tail", storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionUpdated, FlowSessionID: "fs-tail"},
		Payload:     map[string]any{"session": "not-a-session"},
	}))
	if _, err := rt.loadSession(ctx, "fs-tail"); err == nil {
		t.Fatal("a damaged latest session payload must fail")
	}
}

// SessionStatus without a recovery fold: only the session row is computed and
// the recovery payload is skipped.
func BenchmarkSessionStatus(b *testing.B) {
	ctx := context.Background()
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(b.TempDir()))
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{}, writer, nil)
	session := types.FlowSession{
		ID: "fs-bench", FlowID: "test-flow", Status: types.SessionIdle,
		CreatedAt: time.Now().UTC().Add(-time.Minute),
	}
	for i := 0; i < 50; i++ {
		if err := rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
			EventHeader: types.EventHeader{
				Type: types.EventFlowSessionUpdated, FlowSessionID: session.ID,
				FlowTurnID: "ft-bench",
			},
			Payload: map[string]any{"session": session},
		}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.SessionStatus(ctx, session.ID); err != nil {
			b.Fatal(err)
		}
	}
}

// pendingToolTeamEvents is one Team turn ended waiting on a Tool, the shape
// pendingTeamResumes decodes a team_result for.
func pendingToolTeamEvents(sessionID string) []storage.SessionEvent {
	return []storage.SessionEvent{{
		EventHeader: types.EventHeader{
			Type:          types.EventTeamTurnEnded,
			FlowSessionID: sessionID,
			FlowTurnID:    "ft_1",
			TeamID:        "dev",
			TeamTurnID:    "tt_1",
		},
		Payload: map[string]any{
			"awaiting": string(types.AwaitingTool),
			"team_result": types.TeamTurnResult{
				Turn: types.TeamTurn{ID: "tt_1", TeamID: "dev"},
				PendingToolTasks: []types.PendingToolTask{
					{CallID: "call-1", TaskID: "task-1", Status: types.TurnWaitingTool},
				},
			},
		},
	}}
}

// pendingTeamResumes decodes the large team_result payloads; a status read
// must not do that again for the same event sequence. The cache is keyed by
// lastSeq: the same seq answers from it, a newer seq re-derives.
func TestPendingTeamResumeSummariesCacheBySeq(t *testing.T) {
	rt := &Runtime{}
	events := pendingToolTeamEvents("fs_cache")

	first := rt.pendingTeamResumeSummaries("fs_cache", 7, events)
	require.Len(t, first, 1)
	require.Len(t, first[0].PendingToolTasks, 1, "the waiting task must be part of the summary")

	// The payload no longer decodes: the cached answer at seq 7 must not
	// notice, because the events it was derived from are the ones at seq 7.
	events[0].Payload["team_result"] = "not a team result"
	same := rt.pendingTeamResumeSummaries("fs_cache", 7, events)
	require.Equal(t, first, same)

	// A newer seq re-derives from the events it is given, and an empty answer
	// leaves nothing cached for that session.
	require.Empty(t, rt.pendingTeamResumeSummaries("fs_cache", 8, events))
	rt.pendingResumeMu.Lock()
	_, cached := rt.pendingResumes["fs_cache"]
	rt.pendingResumeMu.Unlock()
	require.False(t, cached, "an empty answer must not stay cached")
}

// Without a sequence number there is no cache key: the answer is derived from
// the events on every call and nothing is stored.
func TestPendingTeamResumeSummariesWithoutSeqIsNotCached(t *testing.T) {
	rt := &Runtime{}
	events := pendingToolTeamEvents("fs_cache")

	require.Len(t, rt.pendingTeamResumeSummaries("fs_cache", 0, events), 1)
	events[0].Payload["team_result"] = "not a team result"
	require.Empty(t, rt.pendingTeamResumeSummaries("fs_cache", 0, events),
		"a seq of zero must not serve a cached answer")
	rt.pendingResumeMu.Lock()
	_, cached := rt.pendingResumes["fs_cache"]
	rt.pendingResumeMu.Unlock()
	require.False(t, cached, "a seq of zero must not store an entry")
}

// Concurrent first reads of the same session all get the same answer.
func TestPendingTeamResumeSummariesConcurrentMisses(t *testing.T) {
	rt := &Runtime{}
	events := pendingToolTeamEvents("fs_cache")

	var wg sync.WaitGroup
	results := make([][]pendingTeamResumeSummary, 4)
	for index := range results {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			results[slot] = rt.pendingTeamResumeSummaries("fs_cache", 7, events)
		}(index)
	}
	wg.Wait()
	for index, result := range results {
		require.Len(t, result, 1, "goroutine %d", index)
		require.Equal(t, results[0], result)
	}
}
