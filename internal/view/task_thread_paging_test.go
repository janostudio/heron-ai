package view

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/heron-ai/heron-engine/internal/eval"
	"github.com/heron-ai/heron-engine/internal/storage"
	"github.com/heron-ai/heron-engine/pkg/types"
)

func getTaskRecordBody(t *testing.T, handler *Handler, sessionID, query string) map[string]any {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/record"+query, nil)
	request.SetPathValue("id", sessionID)
	recorder := httptest.NewRecorder()
	handler.HandleRecord(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	return body
}

func eventsFlowTurns(body map[string]any, eventType string) []string {
	var out []string
	events, _ := body["events"].([]any)
	for _, raw := range events {
		event, _ := raw.(map[string]any)
		if event["type"] != eventType {
			continue
		}
		if turn, _ := event["flow_turn_id"].(string); turn != "" {
			out = append(out, turn)
		}
	}
	return out
}

// The front end reads a session on demand, so a task page must filter before
// paging: a task whose turns sit behind newer session turns still answers with
// its own newest page, and walking back pages within the task's own questions.
func TestTaskRecordPagesWithinTheTaskThread(t *testing.T) {
	handler, sessionID := newLongTaskFixture(t)

	first := getTaskRecordBody(t, handler, sessionID, "?limit_turns=1&task_key=task-a")
	roots := eventsFlowTurns(first, "session.turn.started")
	require.NotEmpty(t, roots)
	assert.Contains(t, roots, "ft_u2", "the newest page is the task's newest question, not the session's")
	assert.NotContains(t, roots, "ft_filler_6", "other turns of the session stay out of the task page")

	page, _ := first["page"].(map[string]any)
	require.NotNil(t, page)
	assert.Equal(t, true, page["has_more_before"], "the task has an older question to load")
	oldest := int64(page["oldest_first_seq"].(float64))

	older := getTaskRecordBody(t, handler, sessionID, fmt.Sprintf("?limit_turns=1&before=%d&task_key=task-a", oldest))
	olderTurns := eventsFlowTurns(older, "session.turn.started")
	assert.Contains(t, olderTurns, "ft_u1", "the walk back lands on the task's older question")
	assert.NotContains(t, olderTurns, "ft_u2", "an older page does not repeat the newer one")
	olderPage, _ := older["page"].(map[string]any)
	require.NotNil(t, olderPage)
	assert.Equal(t, false, olderPage["has_more_before"], "the task has no question before this one")
	task, _ := older["task"].(map[string]any)
	require.NotNil(t, task)
	assert.Equal(t, "task-a", task["task_key"])

	// A session with a long tail after the task's latest turn still answers the
	// first page with that latest task turn, not an empty page.
	latest := getTaskRecordBody(t, handler, sessionID, "?limit_turns=1&task_key=task-b")
	require.NotEmpty(t, eventsFlowTurns(latest, "session.turn.started"))
}

// Expanding a folded turn has to keep the task filter as well: the whole turn
// also carries the shared entry's process and other tasks' events.
func TestFoldedTurnEventsKeepTheTaskFilter(t *testing.T) {
	handler, sessionID := newLongTaskFixture(t)

	get := func(query string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/turns/ft_u1/events?"+query, nil)
		request.SetPathValue("id", sessionID)
		request.SetPathValue("turn_id", "ft_u1")
		recorder := httptest.NewRecorder()
		handler.HandleTurnEvents(recorder, request)
		return recorder
	}

	whole := get("limit=200")
	require.Equal(t, http.StatusOK, whole.Code)
	assert.Contains(t, whole.Body.String(), "entry note", "the unfiltered turn still carries the shared entry")

	filtered := get("limit=200&task_key=task-a")
	require.Equal(t, http.StatusOK, filtered.Code)
	assert.Contains(t, filtered.Body.String(), "task-a first step")
	assert.NotContains(t, filtered.Body.String(), "entry note", "the shared entry's process is not this task's")
	assert.NotContains(t, filtered.Body.String(), "task-b step", "another task's events are not this task's")

	missing := get("limit=200&task_key=task-zzz")
	assert.Equal(t, http.StatusNotFound, missing.Code)
}

// newLongTaskFixture builds a session where task-a spans two questions early
// and midway through a conversation that keeps going afterwards; task-b runs
// once at the end. The task pages must find their own turns without the front
// end downloading the rest of the session.
func newLongTaskFixture(t *testing.T) (*Handler, string) {
	t.Helper()
	files := storage.NewFileStore(t.TempDir())
	writer := storage.NewJSONLSessionWriter(files)
	const sessionID = "fs_long_tasks"
	ctx := context.Background()
	at := time.Date(2026, 1, 3, 4, 5, 6, 0, time.UTC)

	appendEvent := func(event storage.SessionEvent) {
		event.FlowSessionID = sessionID
		_, err := writer.Append(ctx, sessionID, storage.LayerFlow, event)
		require.NoError(t, err)
	}
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowSessionCreated},
		Payload:     map[string]any{"session": types.FlowSession{ID: sessionID, FlowID: "demo", Status: types.SessionIdle}},
	})
	userTurn := func(id, input string) {
		turn := types.FlowTurn{ID: id, FlowSessionID: sessionID, Origin: "user", Input: input}
		appendEvent(storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: id, CreatedAt: at},
			Payload:     map[string]any{"input": input, "turn": turn},
		})
		appendEvent(storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: id, CreatedAt: at},
			Payload:     map[string]any{"turn": turn, "origin": "user", "reply": "答：" + input},
		})
	}
	taskTurn := func(flowTurn, teamSession, teamTurnID, input, reply, model string, taskSessionCreated bool) {
		if taskSessionCreated {
			appendEvent(taskSession(0, teamSession, "worker", "task-a", "completed", 1, at))
		}
		turn := types.FlowTurn{ID: flowTurn, FlowSessionID: sessionID, Origin: "tool"}
		appendEvent(storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: flowTurn, CreatedAt: at},
			Payload:     map[string]any{"input": input, "turn": turn},
		})
		appendEvent(teamEvent(0, types.EventTeamTurnStarted, teamSession, flowTurn, teamTurnID, "worker", at, map[string]any{"input": input}))
		appendEvent(storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventAgentModelResponse, FlowTurnID: flowTurn, TeamSessionID: teamSession, TeamTurnID: teamTurnID, TeamID: "worker", CreatedAt: at},
			Payload:     map[string]any{"model": model, "text": reply, "round": 0},
		})
		appendEvent(teamEvent(0, types.EventTeamTurnEnded, teamSession, flowTurn, teamTurnID, "worker", at, map[string]any{
			"stop_reason": "end_turn",
			"team_result": map[string]any{"reply": reply},
		}))
		appendEvent(storage.SessionEvent{
			EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: flowTurn, CreatedAt: at},
			Payload:     map[string]any{"turn": turn, "origin": "tool"},
		})
	}

	// Question 1: the shared entry answers and task-a runs inside it.
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_u1", CreatedAt: at},
		Payload:     map[string]any{"input": "第一次问任务A", "turn": types.FlowTurn{ID: "ft_u1", FlowSessionID: sessionID, Origin: "user", Input: "第一次问任务A"}},
	})
	appendEvent(teamEvent(0, types.EventTeamSessionCreated, "fs_long_tasks:entry", "ft_u1", "", "entry", at, map[string]any{
		"team_session": map[string]any{"id": "fs_long_tasks:entry", "team_id": "entry", "lifecycle": "shared", "status": "running"},
	}))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentModelResponse, FlowTurnID: "ft_u1", TeamSessionID: "fs_long_tasks:entry", TeamID: "entry", CreatedAt: at},
		Payload:     map[string]any{"model": "demo-model", "text": "entry note", "round": 0},
	})
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_u1", CreatedAt: at},
		Payload: map[string]any{"turn": types.FlowTurn{ID: "ft_u1", FlowSessionID: sessionID, Origin: "user", Input: "第一次问任务A"},
			"origin": "user", "reply": "已安排任务 A"},
	})
	taskTurn("ft_a1", "fs_long_tasks:worker:1", "tt_a1", "任务 A 的第一步", "task-a first step", "demo-task", true)

	// Six unrelated questions push task-a's first turn into history.
	for i := 1; i <= 6; i++ {
		userTurn(fmt.Sprintf("ft_filler_%d", i), fmt.Sprintf("闲话 %d", i))
	}

	// Question 2 continues task-a, then more unrelated questions follow.
	userTurn("ft_u2", "任务A再问一次")
	taskTurn("ft_a2", "fs_long_tasks:worker:1", "tt_a2", "任务 A 的第二步", "task-a second step", "demo-task", false)
	for i := 7; i <= 8; i++ {
		userTurn(fmt.Sprintf("ft_filler_%d", i), fmt.Sprintf("闲话 %d", i))
	}

	// task-b runs at the end, in its own question with its own instance.
	userTurn("ft_u3", "问任务B")
	appendEvent(taskSession(0, "fs_long_tasks:other:1", "other", "task-b", "completed", 1, at))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnStarted, FlowTurnID: "ft_b", CreatedAt: at},
		Payload:     map[string]any{"input": "任务 B", "turn": types.FlowTurn{ID: "ft_b", FlowSessionID: sessionID, Origin: "tool"}},
	})
	appendEvent(teamEvent(0, types.EventTeamTurnStarted, "fs_long_tasks:other:1", "ft_b", "tt_b", "other", at, map[string]any{"input": "任务 B"}))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventAgentModelResponse, FlowTurnID: "ft_b", TeamSessionID: "fs_long_tasks:other:1", TeamTurnID: "tt_b", TeamID: "other", CreatedAt: at},
		Payload:     map[string]any{"model": "demo-model", "text": "task-b step", "round": 0},
	})
	appendEvent(teamEvent(0, types.EventTeamTurnEnded, "fs_long_tasks:other:1", "ft_b", "tt_b", "other", at, map[string]any{
		"stop_reason": "end_turn",
		"team_result": map[string]any{"reply": "task-b done"},
	}))
	appendEvent(storage.SessionEvent{
		EventHeader: types.EventHeader{Type: types.EventFlowTurnEnded, FlowTurnID: "ft_b", CreatedAt: at},
		Payload:     map[string]any{"origin": "tool"},
	})

	handler := NewRuntimeHandlerWithSessionsAndTasks(nil, writer, nil, nil)
	handler.SetFileStore(files)
	return handler, sessionID
}

// The question turn belongs to the shared entry that routed it: its usage must
// not be reported as the task's cost on either the turn row or the turn_usage
// map.
func TestTaskRecordScopesTurnUsage(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	events := []storage.SessionEvent{
		{EventHeader: types.EventHeader{Seq: 1, Type: types.EventFlowTurnStarted, FlowSessionID: "fs_test_session", FlowTurnID: "ft_u"},
			Payload: map[string]any{"input": "帮我查一下"}},
		teamEvent(2, types.EventTeamSessionCreated, "fs_test_session:worker:1", "ft_a", "", "worker", at, map[string]any{
			"team_session": map[string]any{"id": "fs_test_session:worker:1", "team_id": "worker", "lifecycle": "isolated", "task_key": "task-a", "status": "running"},
		}),
		teamEvent(3, types.EventTeamTurnStarted, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{"input": "做点事"}),
		teamEvent(4, types.EventTeamTurnEnded, "fs_test_session:worker:1", "ft_a", "tt_1", "worker", at, map[string]any{"stop_reason": "end_turn"}),
		teamEvent(5, types.EventFlowTurnEnded, "", "ft_a", "", "", at, map[string]any{"origin": "tool"}),
		{EventHeader: types.EventHeader{Seq: 6, Type: types.EventFlowTurnEnded, FlowSessionID: "fs_test_session", FlowTurnID: "ft_u"},
			Payload: map[string]any{"origin": "user", "reply": "已安排"}},
	}
	facts := &eval.SessionFacts{
		FlowSessionID: "fs_test_session",
		Events:        events,
		FlowTurns: []eval.FlowTurnFact{
			{FlowTurnID: "ft_u", Origin: "user", Input: "帮我查一下", Usage: types.TokenUsage{PromptTokens: 900, CompletionTokens: 90}},
			{FlowTurnID: "ft_a", Origin: "tool", CausedBy: "ft_u", Usage: types.TokenUsage{PromptTokens: 7, CompletionTokens: 2}},
		},
	}
	threads := buildTaskThreads(facts)
	thread := threads["task-a"]
	require.NotNil(t, thread)
	view := buildTurnPageView(facts, recordPageOptions{
		TurnsLimit: 5, MaxEvents: defaultTurnEvents, MaxBytes: defaultTurnBytes,
		TaskKey: "task-a", taskThread: thread,
	}, nil)

	turnUsage, _ := view["turn_usage"].(map[string]any)
	require.NotNil(t, turnUsage)
	assert.Contains(t, turnUsage, "ft_a")
	assert.NotContains(t, turnUsage, "ft_u", "the entry turn's usage is not the task's")

	turns, _ := view["turns"].([]turnPageView)
	require.Len(t, turns, 1)
	assert.Nil(t, turns[0].Usage, "the question row does not carry the entry's usage in a task page")
}
