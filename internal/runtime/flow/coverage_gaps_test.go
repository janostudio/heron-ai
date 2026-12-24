package flow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func TestCreateSessionAndSource(t *testing.T) {
	writer := storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir()))
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, nil)

	created, err := rt.CreateSession(context.Background(), "")
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	require.Equal(t, types.SessionCreated, created.Status)

	sourced, err := rt.CreateSessionWithSource(context.Background(), "", "im", "conv-9")
	require.NoError(t, err)
	loaded, err := rt.loadSession(context.Background(), sourced.ID)
	require.NoError(t, err)
	require.Equal(t, "im", loaded.Source)
	require.Equal(t, "conv-9", loaded.SourceRef)
}

func TestOriginOfDefaults(t *testing.T) {
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir())), nil)
	require.Equal(t, turnOriginUser, rt.originOf(types.UserInput{}))
	require.Equal(t, turnOriginEvent, rt.originOf(types.UserInput{Trigger: &types.TriggerInfo{Source: "s"}}))
	require.Equal(t, turnOriginSchedule, rt.originOf(types.UserInput{Trigger: &types.TriggerInfo{Kind: turnOriginSchedule}}))
	require.Equal(t, turnOriginEvent, rt.originOf(types.UserInput{Origin: turnOriginEvent}))
}

func TestEventConsumedUsesDedupeStore(t *testing.T) {
	files := storage.NewFileStore(t.TempDir())
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, storage.NewJSONLSessionWriter(files), nil)

	consumed, err := rt.EventConsumed(context.Background(), "src", "e1")
	require.NoError(t, err)
	require.False(t, consumed, "a runtime without a dedupe store has consumed nothing")

	dedupe := NewFileEventDedupe(files)
	rt.SetEventDedupe(dedupe)
	require.NoError(t, dedupe.Mark(context.Background(), "src", "e1", "fs-1", "ft-1"))
	consumed, err = rt.EventConsumed(context.Background(), "src", "e1")
	require.NoError(t, err)
	require.True(t, consumed)
	consumed, err = rt.EventConsumed(context.Background(), "src", "other")
	require.NoError(t, err)
	require.False(t, consumed)
}

func TestWakeupLimitsAndSameUTCDay(t *testing.T) {
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir())), nil)
	rt.SetWakeupLimits(types.WakeupLimits{MaxPending: 3})
	limits := rt.wakeupLimits()
	require.Equal(t, 3, limits.MaxPending)
	require.Equal(t, types.DefaultWakeupLimits().MaxFiresPerDay, limits.MaxFiresPerDay)

	require.True(t, sameUTCDay(time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC), time.Date(2026, 1, 2, 23, 59, 0, 0, time.UTC)))
	require.False(t, sameUTCDay(time.Date(2026, 1, 2, 23, 0, 0, 0, time.UTC), time.Date(2026, 1, 3, 0, 1, 0, 0, time.UTC)))
}

func TestRecoveryHelpersAndLimits(t *testing.T) {
	require.Equal(t, "", recoverySummary(nil))
	require.Contains(t, recoverySummary([]types.InterruptedExecution{{}, {}}), "2 interrupted")

	ref := argDispatchedBy(map[string]any{"dispatched_by": map[string]any{
		"team_session_id": "fs:desk", "call_id": "c1", "agent_turn_id": "at1",
	}})
	require.NotNil(t, ref)
	require.Equal(t, "fs:desk", ref.TeamSessionID)
	require.Equal(t, "c1", ref.CallID)
	require.Nil(t, argDispatchedBy(map[string]any{"dispatched_by": map[string]any{}}))
	require.Nil(t, argDispatchedBy(map[string]any{}))

	params := dispatchParamsArg(map[string]any{"params": map[string]any{"repo": "repo-a", "n": 2}}, "params")
	require.Equal(t, map[string]string{"repo": "repo-a", "n": "2"}, params)
	require.Equal(t, map[string]string{"a": "b"}, dispatchParamsArg(map[string]any{"params": map[string]string{"a": "b"}}, "params"))
	require.Nil(t, dispatchParamsArg(map[string]any{}, "params"))

	require.Equal(t, "", teamOfTeamSessionID("one"))
	require.Equal(t, "desk", teamOfTeamSessionID("fs:desk"))
	require.Equal(t, "desk", teamOfTeamSessionID("fs:desk:2"))

	items := []activation{
		{teamID: "verify", attempt: 2},
		{teamID: "default", attempt: 1},
		{teamID: "verify", attempt: 1},
	}
	ready, deferred := limitActivations(items, 2)
	require.Len(t, ready, 2)
	require.Len(t, deferred, 1)
	require.Equal(t, "default", ready[0].teamID)
	require.Equal(t, "verify", ready[1].teamID)
	require.Equal(t, 1, ready[1].attempt)
	require.Equal(t, 2, deferred[0].attempt)
	all, rest := limitActivations(items, 0)
	require.Len(t, all, 3)
	require.Empty(t, rest)
}

func TestTeamFailureRecordRules(t *testing.T) {
	flowTurn := types.FlowTurn{ID: "ft-1"}
	failed := teamExecution{
		activation: activation{teamID: "verify", activator: "default"},
		result: types.TeamTurnResult{
			Turn: types.TeamTurn{TeamID: "verify", StopReason: types.StopFailed},
			CallResults: map[string]types.CallResult{
				"failed-call": {Status: types.TurnFailed, Error: "boom"},
			},
			Error: "verify exploded",
		},
	}
	record := teamFailureRecord(flowTurn, failed)
	require.NotNil(t, record)
	require.Equal(t, "TeamFailureReport", record.Name)
	require.Contains(t, record.Summary, "verify")
	require.Equal(t, []string{"failed-call"}, record.Data["failed_calls"])

	require.Nil(t, teamFailureRecord(flowTurn, teamExecution{
		activation: activation{teamID: "verify", activator: "default"},
		result:     types.TeamTurnResult{Turn: types.TeamTurn{StopReason: types.StopEndTurn}},
	}), "a successful Team has no failure record")

	entry := failed
	entry.activation.activator = ""
	require.Nil(t, teamFailureRecord(flowTurn, entry), "an entry Team failure is returned directly, not recorded")
}

func TestRecallHelpers(t *testing.T) {
	ctx := context.Background()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, writer, storage.NewJSONLEvidenceStore(files))
	session := seedMailboxSession(t, rt, "fs_recall_helpers", types.SessionIdle)

	store := &memoryTaskStore{tasks: []types.ToolTask{
		{ID: "task-1", FlowSessionID: session.ID, CallTurnID: "ct-1", Status: types.ToolTaskRunning},
		{ID: "task-2", FlowSessionID: session.ID, CallTurnID: "ct-1", Status: types.ToolTaskCompleted},
		{ID: "task-3", FlowSessionID: session.ID, CallTurnID: "ct-2", Status: types.ToolTaskQueued},
		{ID: "task-4", FlowSessionID: "fs-other", CallTurnID: "ct-1", Status: types.ToolTaskQueued},
	}}
	rt.SetTaskStore(store)
	pending := rt.pendingRecallTasks(ctx, session.ID, []string{"ct-1"})
	require.Len(t, pending, 1)
	require.Equal(t, "task-1", pending[0].ID)
	require.Equal(t, []string{"task-1"}, rt.pendingRecallTaskIDs(ctx, session.ID, []string{"ct-1"}))
	require.Nil(t, rt.pendingRecallTasks(ctx, session.ID, nil))

	require.NoError(t, rt.ackRecalledTasks(ctx, session.ID, []string{"ct-1"}))
	acked := map[string]bool{}
	for _, task := range store.tasks {
		acked[task.ID] = acked[task.ID] || task.Acknowledged
	}
	require.True(t, acked["task-1"])
	require.False(t, acked["task-3"], "a task owned by another call turn is not acknowledged")
	require.False(t, acked["task-4"], "a task in another session is not acknowledged")

	msg, err := rt.enqueueMessage(ctx, session, types.FlowTurn{ID: "ft-recalled"},
		types.MailboxAddress{TeamID: "default"}, "user", map[string]any{"input": "queued"})
	require.NoError(t, err)
	ids := rt.pendingRecallMailboxIDs(ctx, session.ID, map[string]bool{"ft-recalled": true})
	require.Equal(t, []string{msg.MessageID}, ids)
	require.Empty(t, rt.pendingRecallMailboxIDs(ctx, session.ID, map[string]bool{"ft-other": true}))

	record := types.SharedRecord{
		RecordID: "rec-recall", Name: "Report", Scope: types.RecordScopeFlow,
		Status: types.RecordActive, Revision: 1, CreatedAt: time.Now().UTC(),
		Producer: types.ProducerRef{FlowTurnID: "ft-recalled", TeamID: "default"},
	}
	require.NoError(t, rt.evidence.Publish(ctx, session.ID, record))
	require.NoError(t, rt.invalidateRecalledRecords(ctx, session.ID, map[string]bool{"ft-recalled": true}))
	records, err := rt.evidence.List(ctx, session.ID, types.RecordScopeFlow)
	require.NoError(t, err)
	require.Len(t, records, 2)
	require.Equal(t, types.RecordActive, records[0].Status)
	require.Equal(t, types.RecordInvalidated, records[1].Status)
	require.Equal(t, 2, records[1].Revision)

	pruner := &recordingTranscriptPruner{memoryTranscripts: newMemoryTranscripts()}
	rt.SetTranscriptStore(pruner)
	require.NoError(t, rt.pruneRecalledTranscripts(ctx, session.ID, []transcriptIdentity{
		{teamSessionID: "fs:desk", callID: "c1"},
		{teamID: "verify", callID: "c2"},
		{callID: ""},
	}))
	require.Equal(t, []string{"fs:desk:c1", session.ID + ":verify:c2"}, pruner.ids)
	require.Equal(t, "", transcriptIDFor(session.ID, transcriptIdentity{callID: ""}))
	require.Equal(t, session.ID+":flow:c1", transcriptIDFor(session.ID, transcriptIdentity{callID: "c1"}))
}

type recordingTranscriptPruner struct {
	*memoryTranscripts
	ids []string
}

func (p *recordingTranscriptPruner) Prune(_ context.Context, ids []string) (int, error) {
	p.ids = append(p.ids, ids...)
	return len(ids), nil
}

func TestHasPendingTeamWorkAndMediaStore(t *testing.T) {
	rt := newTestRuntime(testDefinitions(), &inputRecordingTeamRuntime{}, storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir())), nil)
	store := &memoryTaskStore{tasks: []types.ToolTask{
		{ID: "t-running", FlowSessionID: "fs-busy", ToolName: types.ToolNameTeamRun, Status: types.ToolTaskRunning},
	}}
	rt.SetTaskStore(store)
	rt.SetMediaStore(nil)
	require.True(t, rt.HasPendingTeamWork(context.Background(), "fs-busy"))
	require.False(t, rt.HasPendingTeamWork(context.Background(), "fs-idle"))
}
