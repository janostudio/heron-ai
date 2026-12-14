package view

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// sessionEvent builds a team_session event for one instance.
func sessionEvent(seq int64, eventType, teamSessionID string, at time.Time, payload map[string]any) storage.SessionEvent {
	return storage.SessionEvent{
		EventHeader: types.EventHeader{
			Seq:           seq,
			Type:          eventType,
			FlowSessionID: "fs_test_session",
			TeamSessionID: teamSessionID,
			TeamID:        "worker",
			CreatedAt:     at,
		},
		Payload: payload,
	}
}

func teamSessionPayload(id string, fields map[string]any) map[string]any {
	session := map[string]any{"id": id, "team_id": "worker"}
	for key, value := range fields {
		session[key] = value
	}
	return map[string]any{"team_session": session}
}

func TestTeamSessionIndexKeepsTheFirstDispatchEdgeAndTheHighestCount(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		sessionEvent(1, types.EventTeamSessionCreated, "fs_test_session:worker:1", at, teamSessionPayload("fs_test_session:worker:1", map[string]any{
			"session_seq":    1,
			"task_key":       "task-a",
			"lifecycle":      "isolated",
			"dispatch_count": 1,
			"status":         "running",
			"dispatched_by":  map[string]any{"team_session_id": "fs_test_session:lead", "call_id": "lead"},
		})),
		// A second dispatch of the same instance reports no edge (it is not the
		// creation) and a higher count.
		sessionEvent(2, types.EventTeamSessionCreated, "fs_test_session:worker:1", at.Add(time.Minute), teamSessionPayload("fs_test_session:worker:1", map[string]any{
			"session_seq":    1,
			"task_key":       "task-a",
			"lifecycle":      "isolated",
			"dispatch_count": 3,
			"status":         "running",
		})),
		sessionEvent(3, types.EventTeamSessionUpdated, "fs_test_session:worker:1", at.Add(2*time.Minute), teamSessionPayload("fs_test_session:worker:1", map[string]any{
			"status": "failed",
		})),
	}

	index := indexTeamSessions(events)
	info := index["fs_test_session:worker:1"]
	require.NotNil(t, info)
	assert.Equal(t, "worker", info.TeamID)
	assert.Equal(t, 1, info.Instance)
	assert.Equal(t, "task-a", info.TaskKey)
	assert.Equal(t, 3, info.DispatchCount, "the count is the retry count, so the highest one wins")
	assert.Equal(t, "fs_test_session:lead", info.DispatchedBy, "an empty later dispatch must not erase the edge")
	assert.Equal(t, "lead", info.DispatchedByCall)
	assert.Equal(t, "failed", info.Status, "status follows the last update")
}

func TestCollectTurnSessionsReportsWhatEachSessionDid(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	index := indexTeamSessions([]storage.SessionEvent{
		sessionEvent(1, types.EventTeamSessionCreated, "fs_test_session:worker:2", at, teamSessionPayload("fs_test_session:worker:2", map[string]any{
			"session_seq":    2,
			"task_key":       "task-b",
			"lifecycle":      "isolated",
			"dispatch_count": 2,
		})),
	})

	header := func(seq int64, eventType string, offset time.Duration) types.EventHeader {
		return types.EventHeader{
			Seq:           seq,
			Type:          eventType,
			TeamSessionID: "fs_test_session:worker:2",
			CreatedAt:     at.Add(offset),
		}
	}
	group := []storage.SessionEvent{
		{EventHeader: header(10, types.EventTeamTurnStarted, 0)},
		{EventHeader: header(11, types.EventToolCallStarted, time.Second)},
		{EventHeader: header(12, types.EventToolCallFailed, 2*time.Second)},
		sessionEvent(13, types.EventSharedRecordPublished, "fs_test_session:worker:2", at.Add(3*time.Second), map[string]any{
			"record": map[string]any{"name": "WorkerReport"},
		}),
		sessionEvent(14, types.EventTeamSessionUpdated, "fs_test_session:worker:2", at.Add(4*time.Second), teamSessionPayload("fs_test_session:worker:2", map[string]any{"status": "failed"})),
	}

	sessions := collectTurnSessions(group, index)
	require.Len(t, sessions, 1)
	worker := sessions[0]
	assert.Equal(t, "worker", worker.Team)
	assert.Equal(t, 2, worker.Instance, "two dispatches of the same Team are two sessions")
	assert.Equal(t, "task-b", worker.TaskKey)
	assert.Equal(t, 1, worker.ToolCalls)
	assert.Equal(t, 1, worker.ToolFailures)
	assert.Equal(t, []string{"WorkerReport"}, worker.Products)
	assert.True(t, worker.Failed)
	assert.Equal(t, int64(4000), worker.DurationMS)
}

// The page needs the instance on the event itself: a turn envelope carries the
// Team, and two sessions of the same Team are otherwise indistinguishable.
func TestProjectEventCarriesTheTeamSession(t *testing.T) {
	event := storage.SessionEvent{
		EventHeader: types.EventHeader{
			Seq:           7,
			Type:          types.EventAgentModelResponse,
			FlowTurnID:    "ft_x",
			TeamSessionID: "fs_test_session:worker:1",
			TeamTurnID:    "tt_x",
			CallTurnID:    "tt_x:writer",
			TeamID:        "worker",
			CallID:        "writer",
			CallType:      types.CallAgent,
			CreatedAt:     time.Now().UTC(),
		},
	}
	view := projectEvent(event)
	assert.Equal(t, "fs_test_session:worker:1", view.TeamSessionID)
	assert.Equal(t, "writer", view.CallID)
	assert.Equal(t, types.CallAgent, view.CallType)
}

func TestSessionScopedViewCarriesTheTeamSessionLevel(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	header := func(seq int64, eventType, callID string) types.EventHeader {
		return types.EventHeader{
			Seq:           seq,
			Type:          eventType,
			FlowSessionID: "fs_test_session",
			FlowTurnID:    "ft_user",
			TeamSessionID: "fs_test_session:worker:1",
			TeamTurnID:    "tt_1",
			TeamID:        "worker",
			CallID:        callID,
			CreatedAt:     at,
		}
	}
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{
			Seq: 1, Type: types.EventFlowTurnStarted, FlowSessionID: "fs_test_session", FlowTurnID: "ft_user", CreatedAt: at,
		}},
		sessionEvent(2, types.EventTeamSessionCreated, "fs_test_session:worker:1", at, teamSessionPayload("fs_test_session:worker:1", map[string]any{
			"session_seq":    1,
			"lifecycle":      "isolated",
			"dispatch_count": 1,
			"dispatched_by":  map[string]any{"team_session_id": "fs_test_session:lead", "call_id": "lead"},
		})),
		{EventHeader: header(3, types.EventTeamTurnStarted, "")},
		{EventHeader: header(4, types.EventAgentSessionCreated, "writer"), Payload: map[string]any{
			"agent_session": map[string]any{
				"id":              "fs_test_session:worker:1:writer",
				"team_session_id": "fs_test_session:worker:1",
				"call_id":         "writer",
				"agent_id":        "writer",
				"status":          "running",
			},
		}},
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		Graph:         eval.NewGraph(events),
		FlowTurns:     []eval.FlowTurnFact{{FlowTurnID: "ft_user", Origin: "user", Input: "do the task"}},
	}

	response := sessionScopedView(facts, nil)
	nodes := response["nodes"].([]nodeView)

	byID := make(map[string]nodeView, len(nodes))
	for _, node := range nodes {
		byID[node.ID] = node
	}

	session, ok := byID["fs_test_session:worker:1"]
	require.True(t, ok, "the Team session is a level of the tree")
	assert.Equal(t, "team_session", session.Kind)
	assert.Equal(t, 1, session.Instance)
	assert.Equal(t, 1, session.DispatchCount)
	assert.Equal(t, "fs_test_session:lead", session.DispatchedBy)

	agent, ok := byID["fs_test_session:worker:1:writer"]
	require.True(t, ok)
	assert.Equal(t, "fs_test_session:worker:1", agent.Parent, "an agent session hangs off its Team session")
	_, parentExists := byID[agent.Parent]
	assert.True(t, parentExists, "the parent the agent session names must be on the page")
}

// A folded turn sends only its question and its answer, so the tree has to ride
// along with the page.
func TestFoldedTurnStillCarriesItsTeamSessions(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{
			Seq: 1, Type: types.EventFlowTurnStarted, FlowSessionID: "fs_test_session", FlowTurnID: "ft_user", CreatedAt: at,
		}},
		sessionEvent(2, types.EventTeamSessionCreated, "fs_test_session:worker:1", at, teamSessionPayload("fs_test_session:worker:1", map[string]any{
			"session_seq": 1,
			"lifecycle":   "isolated",
		})),
	}
	// Process inside the turn: enough of it that the page has to fold.
	for seq := int64(3); seq <= 6; seq++ {
		events = append(events, storage.SessionEvent{EventHeader: types.EventHeader{
			Seq:           seq,
			Type:          types.EventToolCallStarted,
			FlowSessionID: "fs_test_session",
			FlowTurnID:    "ft_user",
			TeamSessionID: "fs_test_session:worker:1",
			CreatedAt:     at,
		}})
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		Graph:         eval.NewGraph(events),
		FlowTurns:     []eval.FlowTurnFact{{FlowTurnID: "ft_user", Origin: "user", Input: "do the task"}},
	}

	response := buildRecordPageResponse(facts, recordPageOptions{
		TurnsLimit: 1, MaxEvents: 1, MaxBytes: 1,
	})
	turns := response["turns"].([]turnPageView)
	require.Len(t, turns, 1)
	require.True(t, turns[0].Folded, "the budget forces the turn to fold")
	require.Len(t, turns[0].Sessions, 1, "the tree travels with the page, not with the events")
	assert.Equal(t, "worker", turns[0].Sessions[0].Team)
	assert.Equal(t, 4, turns[0].Sessions[0].ToolCalls)
}

// A record written before the instance id existed still names the Team. The
// tree degrades to a team-level row instead of vanishing.
func TestCollectTurnSessionsFallsBackToTheTeam(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	group := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Seq: 1, Type: types.EventToolCallStarted, TeamID: "worker", CreatedAt: at}},
		{EventHeader: types.EventHeader{Seq: 2, Type: types.EventToolCallFailed, TeamID: "worker", CreatedAt: at.Add(time.Second)}},
	}

	sessions := collectTurnSessions(group, nil)
	require.Len(t, sessions, 1)
	assert.Equal(t, "team:worker", sessions[0].ID)
	assert.Equal(t, "worker", sessions[0].Team)
	assert.Equal(t, 1, sessions[0].ToolCalls)
	assert.Equal(t, 1, sessions[0].ToolFailures)
}

// The agent layer names the Team turn and leaves the session id out. An event
// that arrives that way belongs to the session the turn belongs to — filing it
// under the Team instead is what drew one session as two rows.
func TestCollectTurnSessionsResolvesTheSessionFromTheTeamTurn(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	group := []storage.SessionEvent{
		{EventHeader: types.EventHeader{
			Seq: 1, Type: types.EventTeamTurnStarted, TeamSessionID: "fs_test_session:worker:1",
			TeamTurnID: "tt_1", TeamID: "worker", CreatedAt: at,
		}},
		{EventHeader: types.EventHeader{
			Seq: 2, Type: types.EventToolCallStarted, TeamTurnID: "tt_1", TeamID: "worker", CreatedAt: at.Add(time.Second),
		}},
		{EventHeader: types.EventHeader{
			Seq: 3, Type: types.EventAgentModelResponse, CallTurnID: "tt_1:writer", TeamID: "worker", CreatedAt: at.Add(2 * time.Second),
		}},
	}

	sessions := collectTurnSessions(group, nil)
	require.Len(t, sessions, 1, "the tool call is the same session, not a second row")
	assert.Equal(t, "fs_test_session:worker:1", sessions[0].ID)
	assert.Equal(t, 1, sessions[0].ToolCalls)
}
