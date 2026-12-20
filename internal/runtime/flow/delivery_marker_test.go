package flow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// 路由唤醒把 callee 的结论交给目标 Team 时写显式投递标记：只含 flow scope 的
// 结论记录，TaskSummary/TaskBrief 元记录和 team scope 记录不算。
func TestMarkRecordDeliveredWritesExplicitMarker(t *testing.T) {
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{},
		storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir())), nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-mark-delivered", types.SessionIdle)

	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventSharedRecordPublished, FlowSessionID: session.ID,
			FlowTurnID: "ft-route", TeamID: "owner",
		},
		Payload: map[string]any{"record": types.SharedRecord{
			RecordID: "rec-owner", Kind: "agent_result", Name: "OwnerReply",
			Scope:    types.RecordScopeFlow,
			Producer: types.ProducerRef{TeamID: "owner"},
		}},
	}))

	execution := teamExecution{
		activation: activation{teamID: "owner"},
		result: types.TeamTurnResult{
			Turn: types.TeamTurn{ID: "tt-owner"},
			Records: []types.SharedRecord{
				{RecordID: "rec-owner", Kind: "agent_result", Scope: types.RecordScopeFlow},
				{RecordID: "sum-1", Kind: "task_summary", Scope: types.RecordScopeFlow},
				{RecordID: "team-only", Kind: "agent_result", Scope: types.RecordScopeTeam},
			},
		},
	}
	require.NoError(t, rt.markRecordDelivered(ctx, session, types.FlowTurn{ID: "ft-route"}, execution, "default"))

	events, err := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, err)
	var delivered []string
	for _, event := range events {
		if event.Type != types.EventSharedRecordDelivered {
			continue
		}
		require.Equal(t, "default", event.Payload["team"])
		require.Equal(t, "owner", event.Payload["from_team"])
		delivered = payloadStrings(event.Payload, "record_ids")
	}
	require.Equal(t, []string{"rec-owner"}, delivered)
	require.True(t, rt.conclusionAlreadyDelivered(ctx, session.ID, "owner", "default"))
}

// mailbox 派发路径的 postResult 同样写投递标记，两条路由路径语义一致。
func TestPostResultWritesDeliveryMarker(t *testing.T) {
	rt := newTestRuntime(testDefinitions(), &fakeTeamRuntime{},
		storage.NewJSONLSessionWriter(storage.NewFileStore(t.TempDir())), nil)
	ctx := context.Background()
	session := seedMailboxSession(t, rt, "fs-postresult-marker", types.SessionIdle)
	require.NoError(t, rt.appendSessionEvent(ctx, session.ID, storage.SessionEvent{
		EventHeader: types.EventHeader{
			Type: types.EventSharedRecordPublished, FlowSessionID: session.ID,
			FlowTurnID: "ft-post", TeamID: "owner",
		},
		Payload: map[string]any{"record": types.SharedRecord{
			RecordID: "rec-owner-post", Kind: "agent_result", Name: "OwnerReply",
			Scope: types.RecordScopeFlow, Producer: types.ProducerRef{TeamID: "owner"},
		}},
	}))
	execution := teamExecution{
		activation: activation{teamID: "owner"},
		result: types.TeamTurnResult{
			Turn: types.TeamTurn{ID: "tt-owner-post"},
			Records: []types.SharedRecord{
				{RecordID: "rec-owner-post", Kind: "agent_result", Scope: types.RecordScopeFlow},
			},
		},
	}
	require.NoError(t, rt.postResult(ctx, session, types.FlowTurn{ID: "ft-post"}, "default", execution))

	events, err := rt.replayFlowEvents(ctx, session.ID)
	require.NoError(t, err)
	var delivered []string
	for _, event := range events {
		if event.Type != types.EventSharedRecordDelivered {
			continue
		}
		require.Equal(t, "default", event.Payload["team"])
		delivered = payloadStrings(event.Payload, "record_ids")
	}
	require.Equal(t, []string{"rec-owner-post"}, delivered)
}
